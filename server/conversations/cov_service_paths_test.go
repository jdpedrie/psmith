package conversations

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

// --- CreateConversation ---

func TestCreateConversation_SeedsSystemContextAndWelcome(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	user := mustCreateUser(t, q, "cov-welcome")
	sys, def, welcome := "Be brief.", "Background: the user sails.", "Ahoy! Where to?"
	pid, _ := uuid.NewV7()
	profile, err := q.CreateProfile(context.Background(), store.CreateProfileParams{
		ID: pid, UserID: user.ID, Name: "Sailor",
		SystemMessage: &sys, DefaultUserMessage: &def, WelcomeMessage: &welcome,
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}

	resp, err := svc.CreateConversation(ctxAs(user), connect.NewRequest(&psmithv1.CreateConversationRequest{ProfileId: profile.ID.String()}))
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	seeds := resp.Msg.SeedMessages
	if len(seeds) != 3 {
		t.Fatalf("seed messages = %d, want system, context, welcome", len(seeds))
	}
	wantRoles := []psmithv1.MessageRole{
		psmithv1.MessageRole_MESSAGE_ROLE_SYSTEM, psmithv1.MessageRole_MESSAGE_ROLE_CONTEXT, psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
	}
	wantContent := []string{sys, def, welcome}
	for i, m := range seeds {
		if m.Role != wantRoles[i] || m.Content != wantContent[i] || m.DisplayContent != wantContent[i] {
			t.Errorf("seed %d = role %v content %q display %q", i, m.Role, m.Content, m.DisplayContent)
		}
	}
	// A chain: system ← context ← welcome.
	if seeds[0].ParentId != nil || seeds[1].GetParentId() != seeds[0].Id || seeds[2].GetParentId() != seeds[1].Id {
		t.Errorf("seed parents: %v, %q, %q", seeds[0].ParentId, seeds[1].GetParentId(), seeds[2].GetParentId())
	}
	if !seeds[2].IsWelcome || seeds[0].IsWelcome || seeds[1].IsWelcome {
		t.Errorf("only the welcome row is flagged: %v %v %v", seeds[0].IsWelcome, seeds[1].IsWelcome, seeds[2].IsWelcome)
	}
	// The next send must chain off the welcome, so the cursor points at it.
	cxID, _ := uuid.Parse(resp.Msg.InitialContext.Id)
	cx, err := q.GetContextByID(context.Background(), cxID)
	if err != nil {
		t.Fatalf("GetContextByID: %v", err)
	}
	if cx.CurrentLeafMessageID == nil || cx.CurrentLeafMessageID.String() != seeds[2].Id {
		t.Errorf("current leaf = %v, want the welcome message %s", cx.CurrentLeafMessageID, seeds[2].Id)
	}
	if got := resp.Msg.Conversation.GetTitle(); got != derivedTitle("Sailor", time.Now().UTC()) {
		t.Errorf("pre-seeded title = %q", got)
	}

	// A profile that belongs to someone else, or to nobody, is NotFound.
	other := mustCreateUser(t, q, "cov-welcome-other")
	_, err = svc.CreateConversation(ctxAs(other), connect.NewRequest(&psmithv1.CreateConversationRequest{ProfileId: profile.ID.String()}))
	assertCode(t, err, connect.CodeNotFound)
	_, err = svc.CreateConversation(ctxAs(user), connect.NewRequest(&psmithv1.CreateConversationRequest{ProfileId: uuid.NewString()}))
	assertCode(t, err, connect.CodeNotFound)
}

func TestListConversations_ProfileFilter(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	user := mustCreateUser(t, q, "cov-filter")
	a := makeProfile(t, q, user.ID, nil, nil, nil)
	bID, _ := uuid.NewV7()
	b, err := q.CreateProfile(context.Background(), store.CreateProfileParams{ID: bID, UserID: user.ID, Name: "second"})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	ctx := ctxAs(user)
	var inB string
	for i, p := range []store.Profile{a, b, a} {
		resp, err := svc.CreateConversation(ctx, connect.NewRequest(&psmithv1.CreateConversationRequest{ProfileId: p.ID.String()}))
		if err != nil {
			t.Fatalf("CreateConversation %d: %v", i, err)
		}
		if p.ID == b.ID {
			inB = resp.Msg.Conversation.Id
		}
	}
	bStr := b.ID.String()
	resp, err := svc.ListConversations(ctx, connect.NewRequest(&psmithv1.ListConversationsRequest{ProfileId: &bStr}))
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(resp.Msg.Conversations) != 1 || resp.Msg.Conversations[0].Id != inB {
		t.Errorf("filtered list = %+v, want only %s", resp.Msg.Conversations, inB)
	}
	all, err := svc.ListConversations(ctx, connect.NewRequest(&psmithv1.ListConversationsRequest{}))
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(all.Msg.Conversations) != 3 {
		t.Errorf("unfiltered list has %d conversations, want 3", len(all.Msg.Conversations))
	}
}

// --- SendMessage: paths the existing suites do not reach ---

func TestSendMessage_RegenerateParentValidation(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	regen := func(parent string) error {
		pid, mid := w.f.provider.ID.String(), w.f.modelID
		_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{
			ConversationId: w.f.conv.ID.String(), Regenerate: true, ParentMessageId: &parent, ProviderId: &pid, ModelId: &mid,
		}))
		return err
	}
	before := w.snapshot(t)
	assertCode(t, regen(uuid.NewString()), connect.CodeNotFound)
	// A message in a different context of the same conversation.
	assertCode(t, regen(w.summary.ID.String()), connect.CodeInvalidArgument)
	// Seed rows have no "regenerate from here".
	assertCode(t, regen(w.f.systemMsgID.String()), connect.CodeInvalidArgument)
	if after := w.snapshot(t); after != before {
		t.Errorf("refused regenerates changed state:\nbefore %s\nafter  %s", before, after)
	}
}

func TestSendMessage_AttachmentIDValidation(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	send := func(fileID string) error {
		pid, mid := w.f.provider.ID.String(), w.f.modelID
		_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{
			ConversationId: w.f.conv.ID.String(), Content: "see attached", ProviderId: &pid, ModelId: &mid,
			AttachmentFileIds: []string{fileID},
		}))
		return err
	}
	before := w.snapshot(t)
	assertCode(t, send("not-a-uuid"), connect.CodeInvalidArgument)
	assertCode(t, send(uuid.NewString()), connect.CodeInvalidArgument)
	// The user row is written inside the same transaction as the binding, so
	// a refused attachment leaves no orphaned message behind.
	if after := w.snapshot(t); after != before {
		t.Errorf("refused sends changed state:\nbefore %s\nafter  %s", before, after)
	}
}

// covBareProvider satisfies providers.Provider and nothing else.
type covBareProvider struct{}

func (covBareProvider) Type() string   { return "cov-bare" }
func (covBareProvider) Stateful() bool { return false }
func (covBareProvider) DiscoverModels(context.Context) ([]providers.Model, error) {
	return nil, nil
}
func (covBareProvider) RenderThinkingToText(json.RawMessage) string { return "" }

func init() {
	providers.Register("cov-bare", func(providers.Deps, json.RawMessage) (providers.Provider, error) {
		return covBareProvider{}, nil
	})
}

func (w covWorld) addProvider(t *testing.T, driverType, modelID string) store.UserModelProvider {
	t.Helper()
	prid, _ := uuid.NewV7()
	prov, err := w.q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID: prid, UserID: w.f.user.ID, Type: driverType, Label: driverType, ConfigEncrypted: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	if _, err := w.q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID: prov.ID, ModelID: modelID, DisplayName: modelID,
		MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
	return prov
}

func TestSendMessage_UnusableDriverRefusedBeforeAnythingIsWritten(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	bare := w.addProvider(t, "cov-bare", "bare-model")
	// The scripted driver type refuses to build without a registered script.
	unbuildable := w.addProvider(t, covDriverType, "ghost-model")
	before := w.snapshot(t)

	for name, tc := range map[string]struct {
		prov  store.UserModelProvider
		model string
	}{
		"driver that can neither send nor hold a session": {bare, "bare-model"},
		"driver that fails to build":                      {unbuildable, "ghost-model"},
	} {
		pid, mid := tc.prov.ID.String(), tc.model
		_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{
			ConversationId: w.f.conv.ID.String(), Content: "hi", ProviderId: &pid, ModelId: &mid,
		}))
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Errorf("%s: err = %v, want FailedPrecondition", name, err)
		}
		_, err = w.svc.Compact(w.ctx, connect.NewRequest(&psmithv1.CompactRequest{
			ConversationId: w.f.conv.ID.String(), CompressionProviderId: &pid, CompressionModelId: &mid,
		}))
		if c := connect.CodeOf(err); c != connect.CodeFailedPrecondition && c != connect.CodeUnimplemented {
			t.Errorf("%s (compact): err = %v, want a refusal", name, err)
		}
	}
	if after := w.snapshot(t); after != before {
		t.Errorf("refused sends changed state:\nbefore %s\nafter  %s", before, after)
	}
}

func TestSendMessage_ProviderAndModelFallBackToProfileDefaults(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	sendBare := func() (*psmithv1.SendMessageResponse, error) {
		resp, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{
			ConversationId: w.f.conv.ID.String(), Content: "who answers?",
		}))
		if err != nil {
			return nil, err
		}
		return resp.Msg, nil
	}

	// Nothing names a provider anywhere.
	_, err := sendBare()
	assertCode(t, err, connect.CodeInvalidArgument)

	only := "x"
	_, err = w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{
		ConversationId: w.f.conv.ID.String(), Content: "half", ModelId: &only,
	}))
	assertCode(t, err, connect.CodeInvalidArgument)

	defaults := fmt.Sprintf(`{"default_provider_id":%q,"default_model_id":%q}`, w.f.provider.ID, w.f.modelID)
	if err := w.q.UpdateProfileDefaultSettings(context.Background(), store.UpdateProfileDefaultSettingsParams{
		ID: w.f.profile.ID, DefaultSettings: []byte(defaults),
	}); err != nil {
		t.Fatalf("UpdateProfileDefaultSettings: %v", err)
	}
	resp, err := sendBare()
	if err != nil {
		t.Fatalf("send with profile defaults: %v", err)
	}
	if resp.StreamRun.ProviderId != w.f.provider.ID.String() || resp.StreamRun.ModelId != w.f.modelID {
		t.Errorf("run used provider %s model %s, want the profile's defaults", resp.StreamRun.ProviderId, resp.StreamRun.ModelId)
	}
	runID, _ := uuid.Parse(resp.StreamRun.Id)
	if final := waitForTerminal(t, w.sup, runID); final.Status != "completed" {
		t.Errorf("status = %s", final.Status)
	}
}

func TestSendMessage_IncludeThinkingResolution(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name            string
		conversation    *bool
		profileDefaults string
		want            bool
	}{
		{name: "off by default"},
		{name: "profile default on", profileDefaults: `{"include_thinking_in_history":true}`, want: true},
		{name: "conversation on", conversation: boolPtr(true), want: true},
		{name: "conversation off beats profile on", conversation: boolPtr(false), profileDefaults: `{"include_thinking_in_history":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, q, sup := newFullSvc(t)
			driver := registerFakeDriver(t, "cov-think", []providers.Chunk{textChunk("ok"), doneChunk()}, nil)
			f := seedSendable(t, q, driver)
			bg := context.Background()

			uid, _ := uuid.NewV7()
			if _, err := q.CreateMessage(bg, store.CreateMessageParams{
				ID: uid, ContextID: f.contextID, ParentID: &f.systemMsgID, Role: "user", Content: "think about it",
			}); err != nil {
				t.Fatalf("CreateMessage: %v", err)
			}
			aid, _ := uuid.NewV7()
			if _, err := q.CreateMessage(bg, store.CreateMessageParams{
				ID: aid, ContextID: f.contextID, ParentID: &uid, Role: "assistant", Content: "done thinking",
				Thinking: []byte(`[{"type":"thinking","thinking":"hmm","signature":"s"}]`), ThinkingProviderType: &driver,
			}); err != nil {
				t.Fatalf("CreateMessage: %v", err)
			}
			if _, err := q.UpdateContextCurrentLeaf(bg, store.UpdateContextCurrentLeafParams{ID: f.contextID, CurrentLeafMessageID: &aid}); err != nil {
				t.Fatalf("UpdateContextCurrentLeaf: %v", err)
			}
			if tc.profileDefaults != "" {
				if err := q.UpdateProfileDefaultSettings(bg, store.UpdateProfileDefaultSettingsParams{
					ID: f.profile.ID, DefaultSettings: []byte(tc.profileDefaults),
				}); err != nil {
					t.Fatalf("UpdateProfileDefaultSettings: %v", err)
				}
			}
			if tc.conversation != nil {
				if _, err := svc.UpdateConversation(ctxAsUser(f.user), connect.NewRequest(&psmithv1.UpdateConversationRequest{
					Id: f.conv.ID.String(), Settings: &psmithv1.ConversationSettings{IncludeThinkingInHistory: tc.conversation},
				})); err != nil {
					t.Fatalf("UpdateConversation: %v", err)
				}
			}

			runOneTurn(t, svc, sup, q, f, "and then?")
			req := fetchDriver(t, driver).lastRequest
			var prior *providers.WireMessage
			for i := range req.Messages {
				if req.Messages[i].Role == "assistant" {
					prior = &req.Messages[i]
				}
			}
			if prior == nil {
				t.Fatalf("no assistant message on the wire: %+v", req.Messages)
			}
			if got := len(prior.Thinking) > 0; got != tc.want {
				t.Errorf("thinking replayed = %v, want %v (thinking=%s)", got, tc.want, prior.Thinking)
			}
		})
	}
}

func boolPtr(b bool) *bool { return &b }

// --- Compact ---

func TestCompact_Preconditions(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	other := mustCreateUser(t, w.q, "cov-compact-other")
	foreignID, _ := uuid.NewV7()
	foreign, err := w.q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID: foreignID, UserID: other.ID, Type: w.f.provider.Type, Label: "theirs", ConfigEncrypted: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}

	compact := func(mutate func(*psmithv1.CompactRequest)) error {
		pid, mid := w.f.provider.ID.String(), w.f.modelID
		req := &psmithv1.CompactRequest{ConversationId: w.f.conv.ID.String(), CompressionProviderId: &pid, CompressionModelId: &mid}
		mutate(req)
		_, err := w.svc.Compact(w.ctx, connect.NewRequest(req))
		return err
	}
	empty := ""
	foreignStr := foreign.ID.String()
	for name, mutate := range map[string]func(*psmithv1.CompactRequest){
		"no provider anywhere":    func(r *psmithv1.CompactRequest) { r.CompressionProviderId = nil },
		"no model anywhere":       func(r *psmithv1.CompactRequest) { r.CompressionModelId = nil },
		"empty model override":    func(r *psmithv1.CompactRequest) { r.CompressionModelId = &empty },
		"empty guide override":    func(r *psmithv1.CompactRequest) { r.CompressionGuide = &empty },
		"someone else's provider": func(r *psmithv1.CompactRequest) { r.CompressionProviderId = &foreignStr },
	} {
		if err := compact(mutate); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Errorf("%s: err = %v, want FailedPrecondition", name, err)
		}
	}
	if runs, _ := w.q.HasRunningStreamForConversation(context.Background(), w.f.conv.ID); runs {
		t.Error("a refused compact must not start a run")
	}

	bare := NewService(w.q, w.pool, nil, nil, nil, nil, nil)
	_, err = bare.Compact(w.ctx, connect.NewRequest(&psmithv1.CompactRequest{ConversationId: w.f.conv.ID.String()}))
	assertCode(t, err, connect.CodeUnimplemented)
	_, err = bare.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{ConversationId: w.f.conv.ID.String(), Content: "x"}))
	assertCode(t, err, connect.CodeUnimplemented)
}

func TestCompact_EmptyContextHasNothingToCompact(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	// A newer, empty context becomes the active one.
	cxID, _ := uuid.NewV7()
	if _, err := w.q.CreateContext(context.Background(), store.CreateContextParams{
		ID: cxID, ConversationID: w.f.conv.ID, ContextActivationTime: time.Now().UTC().Add(time.Minute),
	}); err != nil {
		t.Fatalf("CreateContext: %v", err)
	}
	err := w.compact()
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "nothing to compact") {
		t.Errorf("err = %v, want FailedPrecondition naming the empty context", err)
	}
}

func TestRenderTranscript_SkipsSummariesAndWalksOneBranch(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	bg := context.Background()

	if got, err := w.svc.renderTranscript(bg, nil, nil); err != nil || got != "" {
		t.Errorf("nil leaf = %q, %v", got, err)
	}
	// A sibling reply the active branch never saw, and a summary appended to
	// the branch that is being rendered.
	sib, _ := uuid.NewV7()
	if _, err := w.q.CreateMessage(bg, store.CreateMessageParams{
		ID: sib, ContextID: w.f.contextID, ParentID: &w.userMsg.ID, Role: "assistant", Content: "abandoned reply",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	sum, _ := uuid.NewV7()
	if _, err := w.q.CreateMessage(bg, store.CreateMessageParams{
		ID: sum, ContextID: w.f.contextID, ParentID: &w.asstMsg.ID, Role: roleCompressionSummary, Content: "audit record",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	got, err := w.svc.renderTranscript(bg, &sum, nil)
	if err != nil {
		t.Fatalf("renderTranscript: %v", err)
	}
	want := "[system]: You are concise.\n\n[user]: hello\n\n[assistant]: hi there"
	if got != want {
		t.Errorf("transcript =\n%q\nwant\n%q", got, want)
	}
}

// --- ListMessages ---

func TestListMessages_FullTreeIsCappedAndSaysSo(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	// Far more siblings than the cap, in one statement.
	if _, err := w.pool.Exec(context.Background(), `
		INSERT INTO messages (id, context_id, parent_id, role, content)
		SELECT gen_random_uuid(), $1, $2, 'assistant', 'filler ' || g
		FROM generate_series(1, $3) AS g`, w.f.contextID, w.userMsg.ID, maxTreeRows+10); err != nil {
		t.Fatalf("bulk insert: %v", err)
	}
	for name, structureOnly := range map[string]bool{"full rows": false, "structure only": true} {
		resp, err := w.svc.ListMessages(w.ctx, connect.NewRequest(&psmithv1.ListMessagesRequest{
			ContextId: w.f.contextID.String(), FullTree: true, StructureOnly: structureOnly,
		}))
		if err != nil {
			t.Fatalf("%s: ListMessages: %v", name, err)
		}
		if !resp.Msg.Truncated || len(resp.Msg.Messages) != maxTreeRows {
			t.Errorf("%s: truncated=%v with %d rows, want true with exactly %d", name, resp.Msg.Truncated, len(resp.Msg.Messages), maxTreeRows)
		}
		if structureOnly {
			for _, m := range resp.Msg.Messages[:5] {
				if m.Content != "" || m.DisplayContent != "" {
					t.Errorf("structure-only rows must carry no content, got %q", m.Content)
				}
			}
		}
	}
	// Under the cap the flag stays off.
	resp, err := w.svc.ListMessages(w.ctx, connect.NewRequest(&psmithv1.ListMessagesRequest{ContextId: w.oldCtx.ID.String(), FullTree: true}))
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if resp.Msg.Truncated || len(resp.Msg.Messages) != 2 {
		t.Errorf("small tree: truncated=%v rows=%d", resp.Msg.Truncated, len(resp.Msg.Messages))
	}
}

func TestListMessages_LeafResolution(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	list := func(ctxID uuid.UUID, leaf *string) ([]*psmithv1.Message, error) {
		resp, err := w.svc.ListMessages(w.ctx, connect.NewRequest(&psmithv1.ListMessagesRequest{ContextId: ctxID.String(), LeafMessageId: leaf}))
		if err != nil {
			return nil, err
		}
		return resp.Msg.Messages, nil
	}

	// Explicit leaf: the chain ends there, not at the context's cursor.
	leaf := w.userMsg.ID.String()
	msgs, err := list(w.f.contextID, &leaf)
	if err != nil || len(msgs) != 2 || msgs[1].Id != leaf {
		t.Errorf("explicit leaf: %d messages, err %v", len(msgs), err)
	}
	// No cursor on the old context: the natural leaf is found.
	msgs, err = list(w.oldCtx.ID, nil)
	if err != nil || len(msgs) != 2 || msgs[1].Id != w.summary.ID.String() {
		t.Errorf("untracked leaf: %d messages, err %v", len(msgs), err)
	}
	// A leaf from another context, and one that does not exist.
	foreign := w.summary.ID.String()
	_, err = list(w.f.contextID, &foreign)
	assertCode(t, err, connect.CodeInvalidArgument)
	missing := uuid.NewString()
	_, err = list(w.f.contextID, &missing)
	assertCode(t, err, connect.CodeNotFound)

	// A context with no messages at all lists as empty rather than failing.
	emptyID, _ := uuid.NewV7()
	if _, err := w.q.CreateContext(context.Background(), store.CreateContextParams{
		ID: emptyID, ConversationID: w.f.conv.ID, ContextActivationTime: time.Now().UTC().Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("CreateContext: %v", err)
	}
	msgs, err = list(emptyID, nil)
	if err != nil || len(msgs) != 0 {
		t.Errorf("empty context: %d messages, err %v", len(msgs), err)
	}
}

// --- plugin pipeline resolution ---

func TestResolvePluginPipeline_ParentCycleIsReported(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	childID, _ := uuid.NewV7()
	if _, err := w.q.CreateProfile(context.Background(), store.CreateProfileParams{
		ID: childID, UserID: w.f.user.ID, Name: "child", ParentProfileID: &w.f.profile.ID,
	}); err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if _, err := w.pool.Exec(context.Background(), `UPDATE profiles SET parent_profile_id = $1 WHERE id = $2`, childID, w.f.profile.ID); err != nil {
		t.Fatalf("create cycle: %v", err)
	}
	_, err := w.svc.resolvePluginPipeline(context.Background(), w.f.profile.ID)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("err = %v, want a parent-profile cycle error rather than an endless walk", err)
	}
}
