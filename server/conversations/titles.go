package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jdpedrie/psmith/pluginapi"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/profiles"
	"github.com/jdpedrie/psmith/server/providerkit"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
)

// defaultTitleGuide is used when the resolved profile has title fields
// configured (provider + model) but no explicit guide. Tuned to encourage
// short, plain titles suitable for sidebar display.
const defaultTitleGuide = "Generate a 2-5 word title for this conversation. " +
	"Reply with only the title — no quotes, no punctuation, no preamble."

// maxTitleLen caps the auto-generated title length so a misbehaving model
// can't blow out the UI. Editing later (UpdateConversation / UpdateContext)
// can override.
const maxTitleLen = 80

// MaybeGenerateTitle is the supervisor's onAssistantMaterialized hook. It
// runs in a detached goroutine after each assistant turn lands; failures
// are logged but never propagate. Decides whether to generate:
//   - a conversation title (when conversation.title is currently NULL)
//   - a context title (when context.title is currently NULL AND this is the
//     first assistant turn in the context — covers initial context AND
//     post-compaction contexts)
//
// Both checks are skipped silently when the resolved profile lacks the
// title_provider_id / title_model_id fields, so this feature is opt-in.
func (s *Service) MaybeGenerateTitle(ctx context.Context, params stream.StartParams, assistantMsgID uuid.UUID) {
	conv, err := s.queries.GetConversationByID(ctx, params.ConversationID)
	if err != nil {
		s.logger.Warn("title: load conversation failed", "err", err, "conversation_id", params.ConversationID)
		return
	}
	cx, err := s.queries.GetContextByID(ctx, params.ContextID)
	if err != nil {
		s.logger.Warn("title: load context failed", "err", err, "context_id", params.ContextID)
		return
	}
	// CreateConversation pre-seeds the title with the derived
	// "ProfileName (YYYY-MM-DD)" fallback so the sidebar never shows
	// "Untitled". That pre-seed must still count as "needs a title" here
	// — treating any non-empty title as final is how conversation
	// auto-titling silently stopped working while context titles (never
	// pre-seeded) kept generating.
	convTitleEmpty := conv.Title == nil || *conv.Title == ""
	convTitleFallback := !convTitleEmpty && looksDateSuffixed(*conv.Title)
	needConvTitle := convTitleEmpty || convTitleFallback
	needCtxTitle := cx.Title == nil || *cx.Title == ""
	if !needConvTitle && !needCtxTitle {
		return
	}
	// Only generate on the FIRST assistant turn of the context. Otherwise
	// we'd regenerate (and pay) on every turn until the title sticks,
	// which is the wrong cost shape. The same gate covers replacing the
	// pre-seeded conversation fallback: a failed generation writes the
	// fallback back, and without the gate every later turn would retry.
	if needCtxTitle || convTitleFallback {
		first, err := s.isFirstAssistantInContext(ctx, params.ContextID, assistantMsgID)
		if err != nil {
			s.logger.Warn("title: first-assistant check failed", "err", err)
			return
		}
		if !first {
			needCtxTitle = false
			needConvTitle = convTitleEmpty
		}
	}
	if !needConvTitle && !needCtxTitle {
		return
	}

	// Resolve profile chain to find title_* settings.
	prof, err := s.queries.GetProfileByID(ctx, conv.ProfileID)
	if err != nil {
		s.logger.Warn("title: load profile failed", "err", err)
		return
	}
	// With the profile name in hand, tighten the fallback match: only
	// OUR pre-seed ("<profile name> (date)") is replaceable. A
	// user-authored title that merely ends in a parenthesized date is
	// theirs to keep.
	if convTitleFallback && !titleIsDerivedFallback(*conv.Title, prof.Name) {
		needConvTitle = convTitleEmpty
		if !needConvTitle && !needCtxTitle {
			return
		}
	}
	resolved, err := profiles.Resolve(ctx, s.queries, prof)
	if err != nil {
		s.logger.Warn("title: resolve profile failed", "err", err)
		return
	}
	// Sentinel: a non-server title generator owns this profile. v1 case is
	// "apple_foundation" — the Mac client runs Apple's on-device
	// FoundationModels framework and persists the title via the existing
	// UpdateConversation RPC. Server skips its cloud roundtrip entirely
	// AND skips the fallback write — the client is responsible for both
	// the generated title and the fallback on its own failure.
	if resolved.TitleProviderKind != nil && *resolved.TitleProviderKind != "" {
		s.logger.Debug("title: client-side generator configured; skipping server-side generation",
			"kind", *resolved.TitleProviderKind,
			"conversation_id", params.ConversationID)
		return
	}

	// Derived fallback used whenever generation isn't configured, fails,
	// or returns empty. Format: "ProfileName (YYYY-MM-DD)" — gives the
	// user something to navigate by even when no model titled the row.
	// Computed up-front so every early-return branch below can persist
	// it without re-resolving the profile.
	derivedConvTitle := derivedTitle(prof.Name, conv.CreatedAt)
	derivedCtxTitle := derivedTitle(prof.Name, cx.CreatedAt)

	if resolved.TitleProviderID == nil || resolved.TitleModelID == nil || *resolved.TitleModelID == "" {
		// Opt-in feature; profile didn't configure it. Write the
		// derived fallback so untitled rows surface with persona +
		// date instead of "Untitled".
		s.persistFallbacks(ctx, params, conv, cx, derivedConvTitle, derivedCtxTitle, needConvTitle, needCtxTitle)
		return
	}
	guide := defaultTitleGuide
	if resolved.TitleGuide != nil && *resolved.TitleGuide != "" {
		guide = *resolved.TitleGuide
	}

	// Build a short transcript: the most-recent user message + this
	// just-materialized assistant message. Two turns is plenty of signal
	// for a 2-5 word title.
	asst, err := s.queries.GetMessageByID(ctx, assistantMsgID)
	if err != nil {
		s.logger.Warn("title: load assistant msg failed", "err", err)
		s.persistFallbacks(ctx, params, conv, cx, derivedConvTitle, derivedCtxTitle, needConvTitle, needCtxTitle)
		return
	}
	var userMsg store.Message
	if asst.ParentID != nil {
		userMsg, _ = s.queries.GetMessageByID(ctx, *asst.ParentID)
	}
	transcript := s.renderTitleTranscript(userMsg, asst, s.expiringRulesFor(ctx, conv))
	if transcript == "" {
		s.persistFallbacks(ctx, params, conv, cx, derivedConvTitle, derivedCtxTitle, needConvTitle, needCtxTitle)
		return
	}

	// Generate.
	startedAt := time.Now()
	title, err := s.callTitleModel(ctx, *resolved.TitleProviderID, *resolved.TitleModelID, guide, transcript)
	endedAt := time.Now()
	if err != nil {
		s.logger.Warn("title: generation failed", "err", err)
		s.persistFallbacks(ctx, params, conv, cx, derivedConvTitle, derivedCtxTitle, needConvTitle, needCtxTitle)
		return
	}
	title = sanitizeTitle(title)
	if title == "" {
		s.logger.Warn("title: model returned empty/unusable title")
		s.persistFallbacks(ctx, params, conv, cx, derivedConvTitle, derivedCtxTitle, needConvTitle, needCtxTitle)
		return
	}

	// Mirror the title call into Langfuse as its own trace so the
	// per-conversation observability includes secondary LLM
	// activity (not just the user-facing assistant turn). Best-
	// effort: silent no-op when the user hasn't configured
	// Langfuse; never blocks title persistence below.
	s.emitLangfuseTitleCall(
		conv.UserID,
		conv.ID,
		assistantMsgID,
		*resolved.TitleProviderID,
		*resolved.TitleModelID,
		transcript,
		title,
		startedAt,
		endedAt,
	)

	if needConvTitle {
		if err := s.queries.UpdateConversationTitle(ctx, store.UpdateConversationTitleParams{
			ID: conv.ID, Title: &title,
		}); err != nil {
			s.logger.Warn("title: persist conversation title failed", "err", err)
		}
	}
	if needCtxTitle {
		if err := s.queries.UpdateContextTitle(ctx, store.UpdateContextTitleParams{
			ID: cx.ID, Title: &title,
		}); err != nil {
			s.logger.Warn("title: persist context title failed", "err", err)
		}
	}
	if needConvTitle || needCtxTitle {
		s.publishConversationEvent(ctx, conv.UserID, conv.ID, events.ConversationChangeUpdated)
	}
}

// GenerateConversationTitle is the client-invoked cloud title path.
// It exists for profiles whose title_provider_kind delegates titling
// to the CLIENT (apple_foundation): when the on-device model isn't
// available on a given device, the client calls this instead of
// leaving the conversation on the derived fallback. The kind sentinel
// is deliberately IGNORED here — the caller has already decided the
// client-side generator can't run. Everything else mirrors the auto
// path: configured title model when present, sanitization, derived
// "Profile (date)" fallback, and a context-title co-write when the
// active context is untitled.
func (s *Service) GenerateConversationTitle(ctx context.Context, req *connect.Request[psmithv1.GenerateConversationTitleRequest]) (*connect.Response[psmithv1.GenerateConversationTitleResponse], error) {
	caller := auth.MustFromContext(ctx)
	convID, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	conv, err := s.fetchOwnedConversation(ctx, convID, caller.ID)
	if err != nil {
		return nil, err
	}
	cx, err := s.queries.GetActiveContextByConversation(ctx, conv.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	prof, err := s.queries.GetProfileByID(ctx, conv.ProfileID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	resolved, err := profiles.Resolve(ctx, s.queries, prof)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	needCtxTitle := cx.Title == nil || *cx.Title == ""
	derivedConvTitle := derivedTitle(prof.Name, conv.CreatedAt)

	persist := func(title string) error {
		if err := s.queries.UpdateConversationTitle(ctx, store.UpdateConversationTitleParams{
			ID: conv.ID, Title: &title,
		}); err != nil {
			return connect.NewError(connect.CodeInternal, err)
		}
		if needCtxTitle {
			if err := s.queries.UpdateContextTitle(ctx, store.UpdateContextTitleParams{
				ID: cx.ID, Title: &title,
			}); err != nil {
				s.logger.Warn("title(rpc): persist context title failed", "err", err)
			}
		}
		s.publishConversationEvent(ctx, conv.UserID, conv.ID, events.ConversationChangeUpdated)
		return nil
	}

	// No title model configured → derived fallback, same as the auto
	// path's opt-out branch.
	if resolved.TitleProviderID == nil || resolved.TitleModelID == nil || *resolved.TitleModelID == "" {
		if err := persist(derivedConvTitle); err != nil {
			return nil, err
		}
		return connect.NewResponse(&psmithv1.GenerateConversationTitleResponse{Title: derivedConvTitle}), nil
	}

	guide := defaultTitleGuide
	if resolved.TitleGuide != nil && *resolved.TitleGuide != "" {
		guide = *resolved.TitleGuide
	}

	asst, err := s.queries.GetLatestAssistantMessage(ctx, cx.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Nothing to title from yet; derived fallback keeps the
			// sidebar readable and the client can retry after a turn.
			if perr := persist(derivedConvTitle); perr != nil {
				return nil, perr
			}
			return connect.NewResponse(&psmithv1.GenerateConversationTitleResponse{Title: derivedConvTitle}), nil
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	var userMsg store.Message
	if asst.ParentID != nil {
		userMsg, _ = s.queries.GetMessageByID(ctx, *asst.ParentID)
	}
	transcript := s.renderTitleTranscript(userMsg, asst, s.expiringRulesFor(ctx, conv))
	if transcript == "" {
		if perr := persist(derivedConvTitle); perr != nil {
			return nil, perr
		}
		return connect.NewResponse(&psmithv1.GenerateConversationTitleResponse{Title: derivedConvTitle}), nil
	}

	startedAt := time.Now()
	title, err := s.callTitleModel(ctx, *resolved.TitleProviderID, *resolved.TitleModelID, guide, transcript)
	endedAt := time.Now()
	if err == nil {
		title = sanitizeTitle(title)
	}
	if err != nil || title == "" {
		if err != nil {
			s.logger.Warn("title(rpc): generation failed", "err", err)
		}
		if perr := persist(derivedConvTitle); perr != nil {
			return nil, perr
		}
		return connect.NewResponse(&psmithv1.GenerateConversationTitleResponse{Title: derivedConvTitle}), nil
	}
	s.emitLangfuseTitleCall(conv.UserID, conv.ID, asst.ID, *resolved.TitleProviderID, *resolved.TitleModelID, transcript, title, startedAt, endedAt)
	if err := persist(title); err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.GenerateConversationTitleResponse{Title: title}), nil
}

// isFirstAssistantInContext reports whether assistantMsgID is the only
// assistant message in its context. We approximate "first by created_at"
// with "only one exists" — at the moment this hook fires, the row was just
// inserted, so if there's more than one assistant the new one is NOT the
// first.
func (s *Service) isFirstAssistantInContext(ctx context.Context, contextID uuid.UUID, assistantMsgID uuid.UUID) (bool, error) {
	// Capped count (LIMIT 2 under the hood): this hook fires on every
	// assistant materialization, and listing the whole context —
	// embeddings included — per turn just to count was the cost.
	count, err := s.queries.CountAssistantMessagesCapped(ctx, contextID)
	if err != nil {
		return false, err
	}
	return count == 1, nil
}

// renderTitleTranscript stitches the user → assistant pair into a tiny
// prompt body. Falls back to assistant-only when there's no parent (rare).
func (s *Service) renderTitleTranscript(user, asst store.Message, rules []pluginapi.ExpiringRule) string {
	var b strings.Builder
	if user.ID != uuid.Nil && user.Content != "" {
		fmt.Fprintf(&b, "[user]: %s\n\n", user.Content)
	}
	// A hidden block is the model's own scratch text; a title built from it
	// would show the user something the chat never did.
	if reply := pluginapi.UnwrapExpiringBlocks(asst.Content, rules); reply != "" {
		fmt.Fprintf(&b, "[assistant]: %s", reply)
	}
	return strings.TrimSpace(b.String())
}

// callTitleModel performs a synchronous, non-streaming-style call to the
// configured title provider + model. We still get a chunk channel back from
// the driver (the SDK is streaming-only), but we drain it into a string and
// return rather than involving the supervisor.
func (s *Service) callTitleModel(ctx context.Context, providerID uuid.UUID, modelID, guide, transcript string) (string, error) {
	if s.catalog == nil {
		return "", errors.New("title: catalog dep is nil")
	}
	// Ownership is established by the caller (the conversation is already
	// known to belong to this user), so uuid.Nil here rather than a redundant
	// second check against a user id this function does not carry.
	stateless, _, err := s.opener().OpenStateless(ctx, providerID, uuid.Nil)
	if err != nil {
		if errors.Is(err, providerkit.ErrNotFound) {
			return "", fmt.Errorf("title provider %s not found", providerID)
		}
		return "", fmt.Errorf("open title provider: %w", err)
	}

	srcCh, err := stateless.Send(ctx, providers.SendRequest{
		ModelID: modelID,
		Messages: []providers.WireMessage{
			{Role: "system", Content: guide},
			{Role: "user", Content: transcript},
		},
	})
	if err != nil {
		return "", fmt.Errorf("title driver send: %w", err)
	}

	var out strings.Builder
	var sawError bool
	for ch := range srcCh {
		switch ch.Type {
		case providers.ChunkText:
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(ch.Payload, &p)
			out.WriteString(p.Text)
		case providers.ChunkError:
			sawError = true
		}
	}
	if sawError {
		return "", fmt.Errorf("title model returned error chunk")
	}
	return out.String(), nil
}

// derivedTitle returns the fallback we persist when title generation
// is disabled or fails. Format: "ProfileName (YYYY-MM-DD)" using the
// supplied profile display name and timestamp (conv.CreatedAt for the
// conversation title, ctx.CreatedAt for the context title — each row
// reflects when its own surface came into existence). Locale-
// independent date so titles are consistent across users / installs.
func derivedTitle(profileName string, t time.Time) string {
	return fmt.Sprintf("%s (%s)", profileName, t.Format("2006-01-02"))
}

// looksDateSuffixed reports whether a title ends in " (YYYY-MM-DD)" —
// the shape of derivedTitle's output. A cheap pre-check usable before
// the profile row (and so the profile name) has been loaded.
func looksDateSuffixed(title string) bool {
	if !strings.HasSuffix(title, ")") {
		return false
	}
	open := strings.LastIndex(title, " (")
	if open < 0 {
		return false
	}
	_, err := time.Parse("2006-01-02", title[open+2:len(title)-1])
	return err == nil
}

// titleIsDerivedFallback reports whether title is exactly the derived
// fallback for the given profile name (any date). Date-agnostic on
// purpose: the pre-seed stamps creation day, and matching it later must
// not depend on which side of midnight either write landed.
func titleIsDerivedFallback(title, profileName string) bool {
	rest, ok := strings.CutPrefix(title, profileName+" (")
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, ")")
	if !ok {
		return false
	}
	_, err := time.Parse("2006-01-02", rest)
	return err == nil
}

// persistFallbacks writes the derived fallback titles for whichever
// of (conversation, context) still needs one. Each write is best-
// effort and logs on failure — the caller has already decided to
// give up on generation, so a write failure shouldn't cascade. Both
// writes are independent: a conversation that can't be titled doesn't
// stop the context title from landing.
func (s *Service) persistFallbacks(
	ctx context.Context,
	params stream.StartParams,
	conv store.Conversation,
	cx store.Context,
	convTitle, ctxTitle string,
	needConv, needCtx bool,
) {
	if needConv {
		if err := s.queries.UpdateConversationTitle(ctx, store.UpdateConversationTitleParams{
			ID: conv.ID, Title: &convTitle,
		}); err != nil {
			s.logger.Warn("title: persist conversation fallback failed", "err", err,
				"conversation_id", params.ConversationID)
		}
	}
	if needCtx {
		if err := s.queries.UpdateContextTitle(ctx, store.UpdateContextTitleParams{
			ID: cx.ID, Title: &ctxTitle,
		}); err != nil {
			s.logger.Warn("title: persist context fallback failed", "err", err,
				"context_id", params.ContextID)
		}
	}
	if needConv || needCtx {
		s.publishConversationEvent(ctx, conv.UserID, conv.ID, events.ConversationChangeUpdated)
	}
}

// sanitizeTitle trims whitespace, strips wrapping quotes a model may add,
// collapses internal whitespace, and caps length at maxTitleLen. Returns
// "" when the model produced nothing usable.
func sanitizeTitle(s string) string {
	s = strings.TrimSpace(s)
	// Strip a single layer of wrapping double or single quotes.
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	// Collapse runs of whitespace to single spaces.
	fields := strings.Fields(s)
	s = strings.Join(fields, " ")
	if len(s) > maxTitleLen {
		s = s[:maxTitleLen]
		// Trim back to the last word boundary if a cut landed mid-word.
		if i := strings.LastIndex(s, " "); i > maxTitleLen/2 {
			s = s[:i]
		}
	}
	return s
}
