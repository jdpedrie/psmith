// Package conversations implements the ConversationsService Connect handler.
// It owns CRUD and the read surface for conversations, contexts, and messages,
// plus the SendMessage / Compact integrations that wire history-builder +
// stream supervisor + provider drivers.
package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/devicetools"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/history"
	"github.com/jdpedrie/psmith/server/langfuse"
	"github.com/jdpedrie/psmith/server/mcpreg"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/pagetoken"
	"github.com/jdpedrie/psmith/server/profiles"
	"github.com/jdpedrie/psmith/server/protoconv"
	"github.com/jdpedrie/psmith/server/providerauth"
	"github.com/jdpedrie/psmith/server/providerkit"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/storage"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
)

// MaxListPageSize caps page_size in ListConversations regardless of what the
// client requests.
const MaxListPageSize = 100

// Service implements psmithv1connect.ConversationsServiceHandler.
//
// catalog, supervisor, logger may be nil when only CRUD is exercised
// (e.g., older tests). SendMessage / Compact require all three plus pool
// (for the per-context-row lock that serializes concurrent sends).
type Service struct {
	psmithv1connect.UnimplementedConversationsServiceHandler
	queries    *store.Queries
	pool       *pgxpool.Pool
	catalog    modelmeta.Catalog
	supervisor *stream.Supervisor
	cipher     crypto.Cipher
	storage    storage.Storage
	logger     *slog.Logger
	// langfuse, when non-nil, receives a Trace + Generation pair
	// for every assistant turn the supervisor materialises.
	// Wired by cmd/psmithd at startup; nil in tests that don't
	// care about observability. The Emitter itself is per-user-
	// gated — emit is a silent no-op when the calling user
	// hasn't configured Langfuse.
	langfuse *langfuse.Emitter
	// elicit routes MCP elicitation requests from in-process tool
	// calls to the user's UI and back. Process-wide, in-memory; per-
	// service-instance so test fixtures don't leak elicitations
	// across runs.
	elicit *elicitBroker
	// searcher, when non-nil, is attached to every ExecuteTool ctx
	// so the memory plugin's search_history tool can run. nil when
	// PSMITH_EMBEDDER isn't configured — memory plugin then surfaces
	// a clean "search not configured" error. Set via SetSearcher
	// after construction so existing test fixtures stay one-line.
	searcher host.Searcher
	// deviceTools brokers calls between the server-side `app_tools`
	// plugin and the connected client that actually runs each tool
	// (Calendar / Obsidian / etc. via native APIs). Process-wide and
	// in-memory; per-service-instance so test fixtures stay isolated.
	deviceToolBroker   *devicetools.Broker
	deviceToolRegistry *devicetools.Registry
	// bus may be nil — when set, conversation mutations publish
	// ConversationChanged events for subscribed clients (cross-client
	// live sync). Same optional-wiring pattern as profiles.WithBus.
	bus *events.Bus
	// providerAuth may be nil; see WithProviderAuth.
	providerAuth *providerauth.Manager
}

// WithBus returns the service with the event bus wired in. Optional —
// existing callers (tests, fixtures) keep working with no bus.
func (s *Service) WithBus(bus *events.Bus) *Service {
	s.bus = bus
	return s
}

// WithProviderAuth wires in token refresh for signed-in providers, so a send
// through one doesn't open with an expired token.
func (s *Service) WithProviderAuth(a *providerauth.Manager) *Service {
	s.providerAuth = a
	return s
}

// publishConversationEvent is the single point that fires conversation
// events onto the bus. Centralised so call sites stay one-liners and
// adding new mutation paths doesn't risk forgetting the shape. Fires
// for the ORIGINATING client too — events carry no origin identity, so
// receivers keep their reaction cheap (staleness check) instead of
// relying on echo suppression.
func (s *Service) publishConversationEvent(ctx context.Context, userID, conversationID uuid.UUID, kind events.ConversationChangeKind) {
	if s.bus == nil {
		return
	}
	s.bus.Publish(events.Event{
		Type: events.ConversationChanged,
		// Attribute the mutation so the client that made it can skip its own
		// echo. Empty when nothing originated the change (a supervisor hook, a
		// background worker), which correctly reaches every client.
		OriginClientID: auth.ClientIDFrom(ctx),
		UserID:         userID,
		Conversation: events.ConversationPayload{
			ConversationID: conversationID,
			Kind:           kind,
		},
	})
}

// OnRunMaterialized is installed as the supervisor's run-materialized
// hook: every stream terminal that persists a message (assistant turn,
// compression summary, errored row) is a conversation mutation the
// other clients should hear about.
func (s *Service) OnRunMaterialized(params stream.StartParams) {
	// A supervisor callback, not a request: there is no caller context to
	// inherit, so this is a legitimate place to start one. The empty origin is
	// also correct rather than incidental. A materialized run must reach every
	// client including whoever started it, because finishing is news even to
	// the sender.
	s.publishConversationEvent(context.Background(), params.UserID, params.ConversationID, events.ConversationChangeUpdated)
}

// NewService builds a Service. catalog/supervisor/logger/pool may be nil for
// tests that only exercise CRUD; SendMessage and Compact require all four.
// pool is used to begin transactions for the SendMessage critical section
// (resolve-parent → insert-user-message → advance-cursor) so concurrent
// sends on the same context serialize correctly via SELECT FOR UPDATE on
// the contexts row.
//
// cipher decrypts provider config blobs (api_key, base_url, etc.) and
// per-profile / per-user plugin config blobs at the moments those
// bytes are handed to driver / plugin constructors. Pass crypto.Nop{}
// to opt out of encryption.
func NewService(queries *store.Queries, pool *pgxpool.Pool, catalog modelmeta.Catalog, supervisor *stream.Supervisor, cipher crypto.Cipher, st storage.Storage, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	if cipher == nil {
		cipher = crypto.Nop{}
	}
	s := &Service{
		queries:            queries,
		pool:               pool,
		catalog:            catalog,
		supervisor:         supervisor,
		cipher:             cipher,
		storage:            st,
		logger:             logger,
		elicit:             newElicitBroker(),
		deviceToolBroker:   devicetools.NewBroker(),
		deviceToolRegistry: devicetools.NewRegistry(),
	}
	// Install the audit-log hook so every completed device-tool
	// call lands in device_tool_calls. The hook lives on the
	// service (not the broker) because writing the row needs the
	// queries handle + the user id, which we resolve by joining
	// the conversation row. Best-effort: hook failures are logged
	// + dropped — never block the tool dispatch.
	s.deviceToolBroker.SetCompletionHook(s.recordDeviceToolCompletion)
	return s
}

// ElicitBroker exposes the in-memory elicitation router so the HTTP
// handler (mounted from cmd/psmithd) can deliver user responses back
// to in-flight tool calls. Returns nil only in degenerate test
// fixtures that bypass NewService — production callers always get a
// live broker.
func (s *Service) ElicitBroker() *elicitBroker {
	return s.elicit
}

// SetSearcher wires the daemon-level Searcher into the tool dispatch
// path so the memory plugin's search_history tool can run. Pass nil
// (or skip the call entirely) to leave search disabled — memory
// plugin then surfaces a clean "search not configured" error to the
// model instead of crashing. Idempotent; safe to call multiple times.
func (s *Service) SetSearcher(searcher host.Searcher) {
	s.searcher = searcher
}

// DeviceToolBroker returns the in-memory router for device-tool
// calls. Exposed so cmd/psmithd can mount the matching HTTP
// `respond` endpoint and the DeviceToolsService Connect handler
// without each one wiring its own broker. Always non-nil after
// NewService.
func (s *Service) DeviceToolBroker() *devicetools.Broker {
	return s.deviceToolBroker
}

// DeviceToolRegistry returns the in-memory (user, conversation) →
// supported-tool-set router. Same exposure rationale as
// DeviceToolBroker — cmd/psmithd mounts the DeviceToolsService
// Connect handler that calls Register on it.
func (s *Service) DeviceToolRegistry() *devicetools.Registry {
	return s.deviceToolRegistry
}

// SetLangfuseEmitter installs the per-user Langfuse emitter the
// service uses to fire Trace + Generation events on every assistant
// materialisation. Pass nil to disable (tests, deployments without
// the integration). Called by cmd/psmithd at startup so tests can
// construct the service without an emitter dependency.
func (s *Service) SetLangfuseEmitter(e *langfuse.Emitter) {
	s.langfuse = e
}

// resolveProviderConfig decrypts provRow.ConfigEncrypted (or falls back
// to plaintext provRow.Config for legacy rows). Mirrors the helper in
// internal/modelproviders so the conversation send path does the same
// thing the model-providers admin path does.
// opener turns a stored provider row into a driver. See server/providerkit:
// the load / ownership-check / decrypt / build / assert sequence was written
// out by hand in six places before this existed.
func (s *Service) opener() providerkit.Opener {
	return providerkit.Opener{
		Queries: s.queries,
		Cipher:  s.cipher,
		Deps:    providers.Deps{Catalog: s.catalog, Logger: s.logger},
		Auth:    s.providerAuth,
	}
}

func (s *Service) resolveProviderConfig(row store.UserModelProvider) ([]byte, error) {
	return s.opener().Config(row)
}

// --- CreateConversation ---

func (s *Service) CreateConversation(ctx context.Context, req *connect.Request[psmithv1.CreateConversationRequest]) (*connect.Response[psmithv1.CreateConversationResponse], error) {
	caller := auth.MustFromContext(ctx)

	profileID, err := uuid.Parse(req.Msg.ProfileId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid profile_id: %w", err))
	}

	// Profile must exist and belong to the caller. Use NotFound for cross-user
	// access to avoid leaking existence; InvalidArgument for the not-exists
	// case so it's distinguishable from a "you don't own this" path that
	// looked the same to begin with — actually, treat both as InvalidArgument
	// here to keep symmetry with profiles.fetchOwned-style cross-user denial.
	// Per the task brief: nonexistent profile = InvalidArgument or NotFound;
	// cross-user must look like NotFound. We collapse both into NotFound on
	// the profile lookup to maintain consistency with the rest of the
	// service.
	profile, err := s.loadProfile(ctx, profileID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("profile not found"))
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	// Ownership before resolution, so a caller who does not own this profile
	// never triggers a walk up its inheritance chain.
	if profile.UserID != caller.ID {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("profile not found"))
	}

	// Resolve via the parent chain so we snapshot inherited fields.
	resolved, err := s.resolveProfile(ctx, profileID)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("resolve profile: %w", err))
	}

	settingsJSON, err := settingsToJSON(req.Msg.Settings)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	// Resolve the plugin pipeline so seed messages can populate display_content.
	pipeline, err := s.resolvePluginPipeline(ctx, profileID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	convoID, err := uuid.NewV7()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	// Pre-seed the title with the derived "ProfileName (YYYY-MM-DD)"
	// fallback when the caller didn't supply one. Without this, fresh
	// conversations appear as "Untitled" in the sidebar until the
	// first assistant turn materializes and MaybeGenerateTitle either
	// generates a real title or writes the same fallback. Setting it
	// now keeps the sidebar coherent from the moment the row exists;
	// any successful later generation overwrites this.
	initialTitle := req.Msg.Title
	if initialTitle == nil || *initialTitle == "" {
		fallback := derivedTitle(profile.Name, time.Now().UTC())
		initialTitle = &fallback
	}
	convoRow, err := s.queries.CreateConversation(ctx, store.CreateConversationParams{
		ID:        convoID,
		UserID:    caller.ID,
		ProfileID: profileID,
		Title:     initialTitle,
		Settings:  settingsJSON,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	contextID, err := uuid.NewV7()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	now := time.Now().UTC()
	contextRow, err := s.queries.CreateContext(ctx, store.CreateContextParams{
		ID:                    contextID,
		ConversationID:        convoID,
		ParentContextID:       nil,
		ContextActivationTime: now,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	// Snapshot seed messages from the resolved profile.
	seeds := make([]*psmithv1.Message, 0, 2)
	var systemMsgID *uuid.UUID
	if resolved.SystemMessage != nil && *resolved.SystemMessage != "" {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		row, err := s.queries.CreateMessage(ctx, store.CreateMessageParams{
			ID:        id,
			ContextID: contextID,
			ParentID:  nil,
			Role:      roleSystem,
			Content:   *resolved.SystemMessage,
		})
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		systemMsgID = &row.ID
		seedProto := messageToProto(row)
		applyDisplay(seedProto, pipeline)
		seeds = append(seeds, seedProto)
	}
	var lastSeedID *uuid.UUID = systemMsgID
	if resolved.DefaultUserMessage != nil && *resolved.DefaultUserMessage != "" {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		row, err := s.queries.CreateMessage(ctx, store.CreateMessageParams{
			ID:        id,
			ContextID: contextID,
			ParentID:  lastSeedID, // null when there's no system message
			Role:      roleContext,
			Content:   *resolved.DefaultUserMessage,
		})
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		seedProto := messageToProto(row)
		applyDisplay(seedProto, pipeline)
		seeds = append(seeds, seedProto)
		lastSeedID = &row.ID
	}

	// Welcome message — assistant turn snapshotted at create time so the
	// LLM sees its own greeting in history. is_welcome marks the row so
	// clients can play a fake-stream reveal on first open. Position in
	// the seed chain matters for parenting: this lands after the system
	// message (and after the default user/context message when present)
	// so subsequent user turns chain off the welcome the way a normal
	// assistant→user→assistant sequence would.
	if resolved.WelcomeMessage != nil && *resolved.WelcomeMessage != "" {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		row, err := s.queries.CreateWelcomeMessage(ctx, store.CreateWelcomeMessageParams{
			ID:        id,
			ContextID: contextID,
			ParentID:  lastSeedID,
			Content:   *resolved.WelcomeMessage,
		})
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		// Bump the context's current_leaf_message_id so the next SendMessage
		// chains off the welcome, not the system/context seed below it.
		if _, err := s.queries.UpdateContextCurrentLeaf(ctx, store.UpdateContextCurrentLeafParams{
			ID:                   contextID,
			CurrentLeafMessageID: &row.ID,
		}); err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		seedProto := messageToProto(row)
		applyDisplay(seedProto, pipeline)
		seeds = append(seeds, seedProto)
	}

	convoProto, err := conversationToProto(convoRow, contextRow.ID.String())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.attachStreamingComponents(ctx, convoRow, convoProto)
	s.attachHarnessBinding(ctx, convoRow, convoProto)
	s.publishConversationEvent(ctx, caller.ID, convoRow.ID, events.ConversationChangeCreated)
	return connect.NewResponse(&psmithv1.CreateConversationResponse{
		Conversation:   convoProto,
		InitialContext: contextToProto(contextRow),
		SeedMessages:   seeds,
	}), nil
}

// --- ListConversations ---

func (s *Service) ListConversations(ctx context.Context, req *connect.Request[psmithv1.ListConversationsRequest]) (*connect.Response[psmithv1.ListConversationsResponse], error) {
	caller := auth.MustFromContext(ctx)

	var titleQuery *string
	if q := strings.TrimSpace(req.Msg.GetTitleQuery()); q != "" {
		titleQuery = &q
	}
	var profileFilter *uuid.UUID
	if pid := req.Msg.GetProfileId(); pid != "" {
		parsed, err := uuid.Parse(pid)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid profile_id: %w", err))
		}
		profileFilter = &parsed
	}

	limit := int(req.Msg.PageSize)
	if limit <= 0 || limit > MaxListPageSize {
		limit = MaxListPageSize
	}
	var cursorKey *time.Time
	var cursorID *uuid.UUID
	if key, id, ok, err := pagetoken.Decode(req.Msg.PageToken); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid page_token: %w", err))
	} else if ok {
		cursorKey, cursorID = &key, &id
	}

	// Two SQL queries (one ordered by created_at, one by computed
	// last_activity_at) — sqlc doesn't support dynamic ORDER BY. Both share
	// the same filter + keyset shape, so we just pick which to call. Fetch
	// limit+1 to learn whether another page exists without a COUNT.
	type row struct {
		Conversation   store.Conversation
		LastActivityAt time.Time
	}
	var rows []row

	// The pinned block rides ahead of page one, wholesale (pins are few);
	// the keyset stream below pages the unpinned rows only, so cursors
	// never cross a pinned row and later pages can't duplicate one. Every
	// pinned row is active by invariant, so the archived listing has none.
	var pinned []row
	if cursorKey == nil && !req.Msg.GetArchived() {
		praw, err := s.queries.ListPinnedConversationsByUser(ctx, store.ListPinnedConversationsByUserParams{
			UserID:     caller.ID,
			TitleQuery: titleQuery,
			ProfileID:  profileFilter,
		})
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		pinned = make([]row, len(praw))
		for i, r := range praw {
			pinned[i] = row{
				Conversation: store.Conversation{
					ID: r.ID, UserID: r.UserID, ProfileID: r.ProfileID,
					Title: r.Title, Settings: r.Settings,
					CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
					ArchivedAt: r.ArchivedAt, PinnedAt: r.PinnedAt,
				},
				LastActivityAt: r.LastActivityAt,
			}
		}
	}
	// sortKey selects the keyset column matching the query's ORDER BY —
	// the cursor must be built from the same key the ordering uses.
	sortKey := func(r row) time.Time { return r.LastActivityAt }
	switch req.Msg.GetOrder() {
	case psmithv1.ConversationOrder_CONVERSATION_ORDER_RECENTLY_CREATED:
		sortKey = func(r row) time.Time { return r.Conversation.CreatedAt }
		raw, err := s.queries.ListConversationsByUserRecentlyCreated(ctx, store.ListConversationsByUserRecentlyCreatedParams{
			UserID:     caller.ID,
			TitleQuery: titleQuery,
			ProfileID:  profileFilter,
			Archived:   req.Msg.GetArchived(),
			CursorKey:  cursorKey,
			CursorID:   cursorID,
			PageLimit:  int32(limit + 1),
		})
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		rows = make([]row, len(raw))
		for i, r := range raw {
			rows[i] = row{
				Conversation: store.Conversation{
					ID: r.ID, UserID: r.UserID, ProfileID: r.ProfileID,
					Title: r.Title, Settings: r.Settings,
					CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
					ArchivedAt: r.ArchivedAt, PinnedAt: r.PinnedAt,
				},
				LastActivityAt: r.LastActivityAt,
			}
		}
	default: // UNSPECIFIED or RECENTLY_USED
		raw, err := s.queries.ListConversationsByUserRecentlyUsed(ctx, store.ListConversationsByUserRecentlyUsedParams{
			UserID:     caller.ID,
			TitleQuery: titleQuery,
			ProfileID:  profileFilter,
			Archived:   req.Msg.GetArchived(),
			CursorKey:  cursorKey,
			CursorID:   cursorID,
			PageLimit:  int32(limit + 1),
		})
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		rows = make([]row, len(raw))
		for i, r := range raw {
			rows[i] = row{
				Conversation: store.Conversation{
					ID: r.ID, UserID: r.UserID, ProfileID: r.ProfileID,
					Title: r.Title, Settings: r.Settings,
					CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
					ArchivedAt: r.ArchivedAt, PinnedAt: r.PinnedAt,
				},
				LastActivityAt: r.LastActivityAt,
			}
		}
	}

	nextPageToken := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		nextPageToken = pagetoken.Encode(sortKey(last), last.Conversation.ID)
	}
	rows = append(pinned, rows...)

	out := make([]*psmithv1.Conversation, 0, len(rows))
	for _, r := range rows {
		// active_context_id is left empty in list responses — clients can
		// fetch the full conversation via GetConversation when they need it.
		// Avoids N+1 round trips on the list path.
		p, err := conversationToProtoWithActivity(r.Conversation, "", r.LastActivityAt)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		s.attachStreamingComponents(ctx, r.Conversation, p)
		out = append(out, p)
	}
	return connect.NewResponse(&psmithv1.ListConversationsResponse{
		Conversations: out,
		NextPageToken: nextPageToken,
	}), nil
}

// --- GetConversation ---

func (s *Service) GetConversation(ctx context.Context, req *connect.Request[psmithv1.GetConversationRequest]) (*connect.Response[psmithv1.GetConversationResponse], error) {
	caller := auth.MustFromContext(ctx)

	id, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	row, err := s.fetchOwnedConversation(ctx, id, caller.ID)
	if err != nil {
		return nil, err
	}

	active, err := s.queries.GetActiveContextByConversation(ctx, row.ID)
	if err != nil {
		// A conversation should always have at least one context (created in
		// CreateConversation). A missing one indicates schema corruption or a
		// failed create — surface as Internal.
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, connect.NewError(connect.CodeInternal, errors.New("conversation has no contexts"))
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	convoProto, err := conversationToProto(row, active.ID.String())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.attachStreamingComponents(ctx, row, convoProto)
	s.attachHarnessBinding(ctx, row, convoProto)
	return connect.NewResponse(&psmithv1.GetConversationResponse{
		Conversation:  convoProto,
		ActiveContext: contextToProto(active),
	}), nil
}

// --- UpdateConversation ---

func (s *Service) UpdateConversation(ctx context.Context, req *connect.Request[psmithv1.UpdateConversationRequest]) (*connect.Response[psmithv1.UpdateConversationResponse], error) {
	caller := auth.MustFromContext(ctx)

	id, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	conv, err := s.fetchOwnedConversation(ctx, id, caller.ID)
	if err != nil {
		return nil, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, id); err != nil {
		return nil, err
	}

	// Replace semantics: nil = leave alone, non-nil = replace. Empty string
	// title is treated as "set to empty" (which is allowed because title is
	// nullable; an empty string passes through to the column).
	if req.Msg.Title != nil {
		if err := s.queries.UpdateConversationTitle(ctx, store.UpdateConversationTitleParams{
			ID:    id,
			Title: req.Msg.Title,
		}); err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
	}
	if req.Msg.Settings != nil {
		blob, err := settingsToJSON(req.Msg.Settings)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		if err := s.queries.UpdateConversationSettings(ctx, store.UpdateConversationSettingsParams{
			ID:       id,
			Settings: blob,
		}); err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
	}

	updated, err := s.queries.GetConversationByID(ctx, id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	active, err := s.queries.GetActiveContextByConversation(ctx, id)
	activeID := ""
	if err == nil {
		activeID = active.ID.String()
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	proto, err := conversationToProto(updated, activeID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.attachStreamingComponents(ctx, updated, proto)
	s.attachHarnessBinding(ctx, updated, proto)
	s.publishConversationEvent(ctx, updated.UserID, updated.ID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.UpdateConversationResponse{Conversation: proto}), nil
}

// --- DeleteConversation ---

func (s *Service) DeleteConversation(ctx context.Context, req *connect.Request[psmithv1.DeleteConversationRequest]) (*connect.Response[psmithv1.DeleteConversationResponse], error) {
	caller := auth.MustFromContext(ctx)

	id, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	if _, err := s.fetchOwnedConversation(ctx, id, caller.ID); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, id); err != nil {
		return nil, err
	}
	if err := s.queries.DeleteConversation(ctx, id); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.publishConversationEvent(ctx, caller.ID, id, events.ConversationChangeDeleted)
	return connect.NewResponse(&psmithv1.DeleteConversationResponse{}), nil
}

// --- Conversation-scoped plugin overrides ---

// GetConversationPlugins returns the LITERAL stored override rows for
// one conversation. Empty list means "no overrides — falls back to
// the profile-chain pipeline." For the merged view (what's actually
// running), call ResolveConversationPipeline.
func (s *Service) GetConversationPlugins(ctx context.Context, req *connect.Request[psmithv1.GetConversationPluginsRequest]) (*connect.Response[psmithv1.GetConversationPluginsResponse], error) {
	caller := auth.MustFromContext(ctx)
	convID, err := uuid.Parse(req.Msg.ConversationId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid conversation_id: %w", err))
	}
	if _, err := s.fetchOwnedConversation(ctx, convID, caller.ID); err != nil {
		return nil, err
	}
	rows, err := s.queries.ListConversationPlugins(ctx, convID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*psmithv1.ConversationPlugin, 0, len(rows))
	for i, r := range rows {
		cfg, dErr := crypto.ResolveSecret(s.cipher, r.ConfigEncrypted, r.Config)
		if dErr != nil {
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("decrypt plugins[%d]: %w", i, dErr))
		}
		out = append(out, &psmithv1.ConversationPlugin{
			PluginName: r.PluginName,
			Ordinal:    r.Ordinal,
			Config:     cfg,
			Disabled:   r.Disabled,
		})
	}
	return connect.NewResponse(&psmithv1.GetConversationPluginsResponse{Plugins: out}), nil
}

// SetConversationPlugins atomically replaces this conversation's
// override list. Pre-validates every entry by building the plugin
// against its config so unknown-name / bad-config errors surface as
// InvalidArgument (matches SetProfilePlugins). Disabled rows are
// still validated against the registry (the name must exist) so a
// typo can't silently disable nothing.
func (s *Service) SetConversationPlugins(ctx context.Context, req *connect.Request[psmithv1.SetConversationPluginsRequest]) (*connect.Response[psmithv1.SetConversationPluginsResponse], error) {
	if s.pool == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("SetConversationPlugins requires pool dependency"))
	}
	caller := auth.MustFromContext(ctx)
	convID, err := uuid.Parse(req.Msg.ConversationId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid conversation_id: %w", err))
	}
	conv, err := s.fetchOwnedConversation(ctx, convID, caller.ID)
	if err != nil {
		return nil, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return nil, err
	}

	for i, p := range req.Msg.Plugins {
		if p.PluginName == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("plugins[%d]: empty plugin_name", i))
		}
		// Disabled entries get a name-shape check; enabled entries get
		// a full build against the config so a malformed blob fails at
		// the API boundary rather than at send time. MCP registry
		// references ("mcp:<id>") resolve strictly here — dangling ids
		// are attach-time mistakes; only later deletion of the registry
		// row degrades to the build-time no-op.
		if p.Disabled {
			if _, ok := mcpreg.RefID(p.PluginName); ok {
				continue
			}
			if !pluginapi.IsRegistered(p.PluginName) {
				return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("plugins[%d] (%s): unknown plugin name", i, p.PluginName))
			}
			continue
		}
		name, cfg, err := mcpreg.Resolve(ctx, s.queries, s.cipher, caller.ID, p.PluginName, p.Config, true)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("plugins[%d] (%s): %w", i, p.PluginName, err))
		}
		if _, err := pluginapi.Build(name, cfg); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("plugins[%d] (%s): %w", i, p.PluginName, err))
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("begin tx: %w", err))
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	qtx := s.queries.WithTx(tx)

	if err := qtx.ReplaceConversationPlugins(ctx, convID); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("clear existing: %w", err))
	}
	out := make([]*psmithv1.ConversationPlugin, 0, len(req.Msg.Plugins))
	for i, p := range req.Msg.Plugins {
		var encrypted []byte
		if p.Config != nil {
			encrypted, err = s.cipher.Encrypt(p.Config)
			if err != nil {
				return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("encrypt plugins[%d]: %w", i, err))
			}
		}
		row, err := qtx.InsertConversationPlugin(ctx, store.InsertConversationPluginParams{
			ConversationID:  convID,
			Ordinal:         int32(i),
			PluginName:      p.PluginName,
			ConfigEncrypted: encrypted,
			Disabled:        p.Disabled,
		})
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("insert plugins[%d]: %w", i, err))
		}
		out = append(out, &psmithv1.ConversationPlugin{
			PluginName: row.PluginName,
			Ordinal:    row.Ordinal,
			Config:     p.Config,
			Disabled:   row.Disabled,
		})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("commit: %w", err))
	}
	s.publishConversationEvent(ctx, caller.ID, convID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.SetConversationPluginsResponse{Plugins: out}), nil
}

// ResolveConversationPipeline returns the merged view (profile chain
// + conversation overrides + disabled subtracts applied), tagged with
// the source layer for each entry. Drives the conversation-settings
// UI's "what's actually running" rendering.
func (s *Service) ResolveConversationPipeline(ctx context.Context, req *connect.Request[psmithv1.ResolveConversationPipelineRequest]) (*connect.Response[psmithv1.ResolveConversationPipelineResponse], error) {
	caller := auth.MustFromContext(ctx)
	convID, err := uuid.Parse(req.Msg.ConversationId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid conversation_id: %w", err))
	}
	conv, err := s.fetchOwnedConversation(ctx, convID, caller.ID)
	if err != nil {
		return nil, err
	}

	// Resolve via the layered path so the bytes the UI sees match what
	// SendMessage hands to the constructor — including any
	// MergeAppendString concatenations from the profile chain plus
	// conversation override layer.
	final, _, err := s.mergedProfileChainRowsForConversation(ctx, conv)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	convRows, err := s.queries.ListConversationPlugins(ctx, convID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	convNames := make(map[string]bool, len(convRows))
	for _, c := range convRows {
		if !c.Disabled {
			convNames[c.PluginName] = true
		}
	}

	entries := make([]*psmithv1.ResolvedPipelineEntry, 0, len(final))
	for _, r := range final {
		source := psmithv1.ResolvedPipelineSource_RESOLVED_PIPELINE_SOURCE_PROFILE
		if convNames[r.Name] {
			source = psmithv1.ResolvedPipelineSource_RESOLVED_PIPELINE_SOURCE_CONVERSATION
		}
		entries = append(entries, &psmithv1.ResolvedPipelineEntry{
			PluginName: r.Name,
			Ordinal:    r.Ordinal,
			Config:     r.Config,
			Source:     source,
		})
	}
	return connect.NewResponse(&psmithv1.ResolveConversationPipelineResponse{Entries: entries}), nil
}

// --- ListContexts ---

func (s *Service) ListContexts(ctx context.Context, req *connect.Request[psmithv1.ListContextsRequest]) (*connect.Response[psmithv1.ListContextsResponse], error) {
	caller := auth.MustFromContext(ctx)

	convoID, err := uuid.Parse(req.Msg.ConversationId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid conversation_id: %w", err))
	}
	if _, err := s.fetchOwnedConversation(ctx, convoID, caller.ID); err != nil {
		return nil, err
	}

	rows, err := s.queries.ListContextsByConversation(ctx, convoID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*psmithv1.Context, 0, len(rows))
	for _, r := range rows {
		out = append(out, listContextRowToProto(r))
	}
	return connect.NewResponse(&psmithv1.ListContextsResponse{Contexts: out}), nil
}

// --- ActivateContext ---

func (s *Service) ActivateContext(ctx context.Context, req *connect.Request[psmithv1.ActivateContextRequest]) (*connect.Response[psmithv1.ActivateContextResponse], error) {
	caller := auth.MustFromContext(ctx)

	id, err := uuid.Parse(req.Msg.ContextId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid context_id: %w", err))
	}
	_, conv, err := s.fetchOwnedContext(ctx, id, caller.ID)
	if err != nil {
		return nil, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, conv.ID); err != nil {
		return nil, err
	}

	updated, err := s.queries.UpdateContextActivationTime(ctx, store.UpdateContextActivationTimeParams{
		ID:                    id,
		ContextActivationTime: time.Now().UTC(),
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.publishConversationEvent(ctx, caller.ID, updated.ConversationID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.ActivateContextResponse{Context: contextToProto(updated)}), nil
}

// --- SetCurrentLeaf ---

// SetCurrentLeaf moves the per-context "currently viewing" cursor to the
// specified message. Used by the branch-navigation flow: after a user picks an
// alternate child fork in the UI, the client calls this so the next
// SendMessage parents off the chosen branch (multi-device clients converge on
// the same view).
//
// Pass message_id == "" to clear the cursor (next SendMessage falls back to
// latest by created_at).
func (s *Service) SetCurrentLeaf(ctx context.Context, req *connect.Request[psmithv1.SetCurrentLeafRequest]) (*connect.Response[psmithv1.SetCurrentLeafResponse], error) {
	caller := auth.MustFromContext(ctx)

	cxID, err := uuid.Parse(req.Msg.ContextId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid context_id: %w", err))
	}
	cxRow, conv, err := s.fetchOwnedContext(ctx, cxID, caller.ID)
	if err != nil {
		return nil, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, conv.ID); err != nil {
		return nil, err
	}

	var leafPtr *uuid.UUID
	if req.Msg.MessageId != "" {
		mid, err := uuid.Parse(req.Msg.MessageId)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid message_id: %w", err))
		}
		msg, err := s.queries.GetMessageByID(ctx, mid)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, connect.NewError(connect.CodeNotFound, errors.New("message not found"))
			}
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		// Validate the message belongs to this context — prevents cross-context
		// cursor pointers that would confuse parent resolution and ListMessages.
		if msg.ContextID != cxRow.ID {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("message_id is in a different context"))
		}
		leafPtr = &mid
	}

	updated, err := s.queries.UpdateContextCurrentLeaf(ctx, store.UpdateContextCurrentLeafParams{
		ID:                   cxRow.ID,
		CurrentLeafMessageID: leafPtr,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.publishConversationEvent(ctx, caller.ID, updated.ConversationID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.SetCurrentLeafResponse{Context: contextToProto(updated)}), nil
}

// --- UpdateContext ---

// UpdateContext edits a context's mutable metadata. Currently just `title`.
// Replace semantics: nil leaves alone, non-nil sets (empty string clears).
// Conversation-lock applies (no in-flight stream).
func (s *Service) UpdateContext(ctx context.Context, req *connect.Request[psmithv1.UpdateContextRequest]) (*connect.Response[psmithv1.UpdateContextResponse], error) {
	caller := auth.MustFromContext(ctx)

	cxID, err := uuid.Parse(req.Msg.ContextId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid context_id: %w", err))
	}
	cxRow, conv, err := s.fetchOwnedContext(ctx, cxID, caller.ID)
	if err != nil {
		return nil, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, conv.ID); err != nil {
		return nil, err
	}

	if req.Msg.Title != nil {
		title := req.Msg.Title
		if *title == "" {
			title = nil // clear
		}
		if err := s.queries.UpdateContextTitle(ctx, store.UpdateContextTitleParams{
			ID: cxID, Title: title,
		}); err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		// Refresh local copy so the response reflects the new title.
		cxRow.Title = title
	}

	s.publishConversationEvent(ctx, caller.ID, cxRow.ConversationID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.UpdateContextResponse{Context: contextToProto(cxRow)}), nil
}

func (s *Service) DeleteContext(ctx context.Context, req *connect.Request[psmithv1.DeleteContextRequest]) (*connect.Response[psmithv1.DeleteContextResponse], error) {
	caller := auth.MustFromContext(ctx)

	cxID, err := uuid.Parse(req.Msg.ContextId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid context_id: %w", err))
	}
	cxRow, conv, err := s.fetchOwnedContext(ctx, cxID, caller.ID)
	if err != nil {
		return nil, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, conv.ID); err != nil {
		return nil, err
	}
	// The active context is the conversation's live surface — deleting
	// it would strand the chat (and "active" always exists, so this
	// also guarantees a conversation keeps at least one context).
	active, err := s.queries.GetActiveContextByConversation(ctx, conv.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if active.ID == cxID {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("cannot delete the active context; activate another context first"))
	}

	// Messages cascade off the context row, but two stream_runs FKs and
	// the child-context lineage have no ON DELETE action — clear them
	// in the same transaction so the delete can't half-apply.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	qtx := s.queries.WithTx(tx)

	if err := qtx.ReparentChildContexts(ctx, store.ReparentChildContextsParams{
		ParentContextID:   &cxID,
		ParentContextID_2: cxRow.ParentContextID,
	}); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("reparent children: %w", err))
	}
	if err := qtx.ClearStreamRunResultContext(ctx, &cxID); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("clear result refs: %w", err))
	}
	if err := qtx.DeleteStreamRunsByContext(ctx, cxID); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("delete stream runs: %w", err))
	}
	if err := qtx.DeleteContext(ctx, cxID); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("delete context: %w", err))
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.publishConversationEvent(ctx, caller.ID, cxRow.ConversationID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.DeleteContextResponse{}), nil
}

// --- ListMessages ---

func (s *Service) ListMessages(ctx context.Context, req *connect.Request[psmithv1.ListMessagesRequest]) (*connect.Response[psmithv1.ListMessagesResponse], error) {
	caller := auth.MustFromContext(ctx)

	contextID, err := uuid.Parse(req.Msg.ContextId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid context_id: %w", err))
	}
	activeCtx, conv, err := s.fetchOwnedContext(ctx, contextID, caller.ID)
	if err != nil {
		return nil, err
	}
	pipeline, err := s.resolvePipelineForConversation(ctx, conv)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	// Full-tree mode short-circuits the leaf-resolution path entirely:
	// caller wants every message in the context (every branch), not the
	// linear ancestor chain. Used by the client's branch switcher to
	// discover sibling IDs and walk down to the deepest descendant of a
	// chosen fork. The recursive CTE used in chain mode doesn't apply
	// here — we just dump all rows for the context.
	if req.Msg.FullTree && req.Msg.StructureOnly {
		// Skeleton rows: the tree SHAPE only. No content columns are
		// read from disk, no attachments are joined, and the display
		// pipeline never runs — this path exists because the branch
		// switcher was paying a full-history transfer on every load.
		// One over the cap, so a full page is distinguishable from a
		// truncated one without a second count query.
		rows, err := s.queryTreeStructure(ctx, contextID)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		truncated := len(rows) > maxTreeRows
		if truncated {
			rows = rows[:maxTreeRows]
			s.logger.Warn("full-tree read truncated",
				"context_id", contextID, "cap", maxTreeRows)
		}
		out := make([]*psmithv1.Message, 0, len(rows))
		for _, r := range rows {
			m := &psmithv1.Message{
				Id:        r.ID.String(),
				ContextId: r.ContextID.String(),
				Role:      roleStringToEnum(r.Role),
				CreatedAt: timestamppb.New(r.CreatedAt),
			}
			if r.ParentID != nil {
				pid := r.ParentID.String()
				m.ParentId = &pid
			}
			out = append(out, m)
		}
		return connect.NewResponse(&psmithv1.ListMessagesResponse{
			Messages:  out,
			Truncated: truncated,
		}), nil
	}
	if req.Msg.FullTree {
		all, err := s.queryFullTree(ctx, contextID)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		truncated := len(all) > maxTreeRows
		if truncated {
			all = all[:maxTreeRows]
			s.logger.Warn("full-tree read truncated",
				"context_id", contextID, "cap", maxTreeRows)
		}
		ids := make([]uuid.UUID, 0, len(all))
		for _, m := range all {
			ids = append(ids, m.ID)
		}
		attBy, err := loadAttachmentsByMessage(ctx, s.queries, ids)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		out := make([]*psmithv1.Message, 0, len(all))
		for _, m := range all {
			proto := messageToProto(m)
			proto.Attachments = attBy[proto.Id]
			applyDisplay(proto, pipeline)
			out = append(out, proto)
		}
		return connect.NewResponse(&psmithv1.ListMessagesResponse{
			Messages:  out,
			Truncated: truncated,
		}), nil
	}

	// Resolve the leaf to walk the ancestor chain from. Priority:
	//   1. caller-supplied leaf_message_id (validated below)
	//   2. context.current_leaf_message_id (the active tip after each send)
	//   3. GetContextLeafMessage — for contexts whose leaf hasn't been set yet
	//      (e.g. freshly promoted compaction contexts that only have seed rows)
	// Messages are always returned via the recursive ancestor-chain CTE so the
	// order reflects the parent→child relationship, not insertion timestamps.
	var leafID uuid.UUID
	if req.Msg.LeafMessageId != nil {
		leafID, err = uuid.Parse(*req.Msg.LeafMessageId)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid leaf_message_id: %w", err))
		}
		// Validate the leaf belongs to this context before walking the chain.
		leaf, err := s.queries.GetMessageByID(ctx, leafID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, connect.NewError(connect.CodeNotFound, errors.New("leaf_message_id not found"))
			}
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		if leaf.ContextID != contextID {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("leaf_message_id does not belong to context_id"))
		}
	} else if activeCtx.CurrentLeafMessageID != nil {
		leafID = *activeCtx.CurrentLeafMessageID
	} else {
		// No explicit leaf and no tracked tip — find the natural leaf of the
		// context's message tree (the message that nothing else points at as a
		// parent). Returns no rows for a truly empty context.
		leaf, err := s.queries.GetContextLeafMessage(ctx, contextID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return connect.NewResponse(&psmithv1.ListMessagesResponse{}), nil
			}
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		leafID = leaf.ID
	}

	rows, err := s.queries.ListMessageAncestorChain(ctx, leafID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	attBy, err := loadAttachmentsByMessage(ctx, s.queries, ids)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*psmithv1.Message, 0, len(rows))
	for _, r := range rows {
		proto := chainRowToProto(r)
		proto.Attachments = attBy[proto.Id]
		applyDisplay(proto, pipeline)
		out = append(out, proto)
	}
	return connect.NewResponse(&psmithv1.ListMessagesResponse{Messages: out}), nil
}

// --- GetMessage ---

func (s *Service) GetMessage(ctx context.Context, req *connect.Request[psmithv1.GetMessageRequest]) (*connect.Response[psmithv1.GetMessageResponse], error) {
	caller := auth.MustFromContext(ctx)

	id, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	msg, err := s.queries.GetMessageByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("message not found"))
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	// Walk message → context → conversation to verify ownership.
	_, conv, err := s.fetchOwnedContext(ctx, msg.ContextID, caller.ID)
	if err != nil {
		// Map underlying NotFound (cross-user/missing context) to a message-shaped error.
		var ce *connect.Error
		if errors.As(err, &ce) && ce.Code() == connect.CodeNotFound {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("message not found"))
		}
		return nil, err
	}
	pipeline, err := s.resolvePipelineForConversation(ctx, conv)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	proto := messageToProto(msg)
	applyDisplay(proto, pipeline)
	return connect.NewResponse(&psmithv1.GetMessageResponse{Message: proto}), nil
}

// --- helpers ---

// fetchOwnedConversation loads a conversation and asserts ownership by the
// caller. Returns NotFound for missing or cross-user rows; existence is not
// leaked.
func (s *Service) fetchOwnedConversation(ctx context.Context, id, userID uuid.UUID) (store.Conversation, error) {
	row, err := s.queries.GetConversationByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.Conversation{}, connect.NewError(connect.CodeNotFound, errors.New("conversation not found"))
		}
		return store.Conversation{}, connect.NewError(connect.CodeInternal, err)
	}
	if row.UserID != userID {
		return store.Conversation{}, connect.NewError(connect.CodeNotFound, errors.New("conversation not found"))
	}
	return row, nil
}

// requireNotArchived rejects mutations against archived conversations —
// "archived" means read-only until unarchived, enforced here rather than
// left to client courtesy. Reads, DeleteConversation, and
// UnarchiveConversation stay open.
func (s *Service) requireNotArchived(conv store.Conversation) error {
	if conv.ArchivedAt != nil {
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("conversation is archived"))
	}
	return nil
}

// ArchiveConversation hides the conversation from the default list and
// freezes it read-only. Refused mid-stream: the active run finishes (or
// is cancelled) first, so archive can't orphan a streaming turn.
func (s *Service) ArchiveConversation(ctx context.Context, req *connect.Request[psmithv1.ArchiveConversationRequest]) (*connect.Response[psmithv1.ArchiveConversationResponse], error) {
	caller := auth.MustFromContext(ctx)
	id, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	if _, err := s.fetchOwnedConversation(ctx, id, caller.ID); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, id); err != nil {
		return nil, err
	}
	if err := s.queries.SetConversationArchived(ctx, store.SetConversationArchivedParams{
		ID: id, Archived: true,
	}); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.publishConversationEvent(ctx, caller.ID, id, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.ArchiveConversationResponse{}), nil
}

// UnarchiveConversation restores an archived conversation to the active
// list. Idempotent on an already-active conversation.
func (s *Service) UnarchiveConversation(ctx context.Context, req *connect.Request[psmithv1.UnarchiveConversationRequest]) (*connect.Response[psmithv1.UnarchiveConversationResponse], error) {
	caller := auth.MustFromContext(ctx)
	id, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	if _, err := s.fetchOwnedConversation(ctx, id, caller.ID); err != nil {
		return nil, err
	}
	if err := s.queries.SetConversationArchived(ctx, store.SetConversationArchivedParams{
		ID: id, Archived: false,
	}); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	s.publishConversationEvent(ctx, caller.ID, id, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.UnarchiveConversationResponse{}), nil
}

// PinConversation surfaces the conversation above the paged list.
// Refused on archived conversations (a pin is a mutation, and pinned is
// an active-list concept — archive clears any existing pin).
func (s *Service) PinConversation(ctx context.Context, req *connect.Request[psmithv1.PinConversationRequest]) (*connect.Response[psmithv1.PinConversationResponse], error) {
	if err := s.setPinned(ctx, req.Msg.Id, true); err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.PinConversationResponse{}), nil
}

// UnpinConversation returns the conversation to the regular ordering.
func (s *Service) UnpinConversation(ctx context.Context, req *connect.Request[psmithv1.UnpinConversationRequest]) (*connect.Response[psmithv1.UnpinConversationResponse], error) {
	if err := s.setPinned(ctx, req.Msg.Id, false); err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.UnpinConversationResponse{}), nil
}

func (s *Service) setPinned(ctx context.Context, rawID string, pinned bool) error {
	caller := auth.MustFromContext(ctx)
	id, err := uuid.Parse(rawID)
	if err != nil {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	conv, err := s.fetchOwnedConversation(ctx, id, caller.ID)
	if err != nil {
		return err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return err
	}
	if err := s.queries.SetConversationPinned(ctx, store.SetConversationPinnedParams{
		ID: id, Pinned: pinned,
	}); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}
	s.publishConversationEvent(ctx, conv.UserID, id, events.ConversationChangeUpdated)
	return nil
}

// fetchOwnedContext loads a context and the conversation it belongs to,
// asserting that the caller owns the conversation. Returns NotFound on
// missing-or-cross-user with a "context not found" message — same don't-leak
// posture as fetchOwnedConversation.
func (s *Service) fetchOwnedContext(ctx context.Context, id, userID uuid.UUID) (store.Context, store.Conversation, error) {
	row, err := s.queries.GetContextByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.Context{}, store.Conversation{}, connect.NewError(connect.CodeNotFound, errors.New("context not found"))
		}
		return store.Context{}, store.Conversation{}, connect.NewError(connect.CodeInternal, err)
	}
	convo, err := s.queries.GetConversationByID(ctx, row.ConversationID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Orphaned context — schema invariant violated; treat as not found.
			return store.Context{}, store.Conversation{}, connect.NewError(connect.CodeNotFound, errors.New("context not found"))
		}
		return store.Context{}, store.Conversation{}, connect.NewError(connect.CodeInternal, err)
	}
	if convo.UserID != userID {
		return store.Context{}, store.Conversation{}, connect.NewError(connect.CodeNotFound, errors.New("context not found"))
	}
	return row, convo, nil
}

// ---------------------------------------------------------------------------
// SendMessage / Compact / CountContextTokens (Round 3 integration)
// ---------------------------------------------------------------------------

// SendMessage initiates a turn. Synchronously creates the user message and the
// stream_run, then returns. Client subscribes to the stream via StreamsService.
func (s *Service) SendMessage(ctx context.Context, req *connect.Request[psmithv1.SendMessageRequest]) (*connect.Response[psmithv1.SendMessageResponse], error) {
	if s.supervisor == nil || s.catalog == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("SendMessage requires supervisor + catalog dependencies"))
	}
	// Everything below the line is resolved and validated; nothing has been
	// written yet. prepareTurn returns a context because it installs the
	// request-scoped profile cache.
	ctx, t, err := s.prepareTurn(ctx, req)
	if err != nil {
		return nil, err
	}
	// Unpacked into locals rather than threaded as t.field throughout: the
	// body below is dense enough without an extra indirection on every
	// reference, and these are exactly the names it already used.
	conv, activeCtx := t.conv, t.activeCtx
	pipeline, route := t.pipeline, t.route
	providerID, modelID := t.providerID, t.modelID
	provRow := t.provRow

	// Built before the user row is written, not after: which interfaces the
	// driver satisfies decides whether this turn is possible at all, and a
	// refusal has to land before anything is persisted.
	driver, err := s.opener().Build(ctx, provRow)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("build driver: %w", err))
	}
	// Stateful wins when a driver is both. Nothing is today, and if something
	// ever were, holding the harness session is the reason it exists.
	stateful, isStateful := driver.(providers.StatefulProvider)
	stateless, isStateless := driver.(providers.StatelessProvider)
	if !isStateful && !isStateless {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("driver %q supports neither stateless nor stateful sends", provRow.Type))
	}

	// A conversation commits to one provider the moment a harness answers in
	// it. Checked before the user row is written.
	if err := s.checkHarnessBinding(ctx, conv, providerID, isStateful); err != nil {
		return nil, err
	}

	// Attachments have nowhere to go on a harness: neither driver reads
	// WireMessage.Attachments, so the bytes would be loaded out of storage and
	// dropped on the floor. Refused here, above the user-row INSERT, so the
	// message isn't persisted into a turn that cannot happen — a dropped image
	// reads as the model ignoring it, which is worse than a refusal.
	if isStateful && len(req.Msg.AttachmentFileIds) > 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("driver %q cannot receive attachments; harness sessions take text only", provRow.Type))
	}

	// Critical section: resolve parent → insert user message → advance cursor,
	// all serialized via SELECT FOR UPDATE on the contexts row. Without this,
	// concurrent SendMessages on the same context race: the second's
	// resolveParent fallback can read the first's just-inserted user row
	// before the first's cursor advances, producing a chain instead of
	// siblings. The lock is held only for these three DB operations — the
	// slow driver.Send (HTTP to upstream LLM) happens after Commit so we
	// never block other requests on network I/O.
	userMsgRow, err := s.commitUserMessage(ctx, req, t)
	if err != nil {
		return nil, err
	}

	// `pipeline` is already resolved above (before the user-row INSERT
	// so OutgoingUserTransformer plugins could rewrite the persisted
	// content). Reused here for FireMessagePersisted, history.Build,
	// and the response's display transform.

	// Fire MessageLifecycleHook plugins on the just-committed user
	// message (skipped on Regenerate where userMsgRow is the existing
	// parent assistant turn, not a freshly-persisted user message).
	// Detached goroutines, no back-pressure on this RPC.
	if !pipeline.Empty() && !t.extendsTurn {
		pipeline.FireMessagePersisted(context.Background(), pluginapi.PersistedMessage{
			ID:        userMsgRow.ID.String(),
			ContextID: userMsgRow.ContextID.String(),
			Role:      userMsgRow.Role,
			Content:   userMsgRow.Content,
		}, s.logger)
	}

	built, err := s.buildSendRequest(ctx, req, t, userMsgRow, driver, isStateful)
	if err != nil {
		return nil, err
	}
	sendReq := built.req
	explicitCacheAttached := built.cacheAttached

	// Build a SendFunc closure for the supervisor. The supervisor calls
	// it inside its run goroutine with retry + per-attempt 60s timeout
	// (see `internal/stream/send_retry.go`); on exhaustion the supervisor
	// materialises an errored assistant message inline. SendMessage
	// itself returns immediately — the user's typed message is durable
	// the moment the user-row INSERT commits, regardless of upstream
	// health.
	// Per-run collector for tool-result attachments. The
	// tool_loop's appender writes here as each plugin returns
	// attachments; the post-materialize hook below drains the
	// slice and persists each as a `files` row + a
	// message_attachments row bound to the just-inserted
	// assistant message id (role_hint=tool_result).
	var (
		toolAttachMu      sync.Mutex
		toolAttachPending []pluginapi.ToolAttachment
	)
	appendToolAttachment := func(a pluginapi.ToolAttachment) {
		toolAttachMu.Lock()
		defer toolAttachMu.Unlock()
		toolAttachPending = append(toolAttachPending, a)
	}
	// Per-run accumulator for tool-side spend. The tool_loop calls
	// this for every ToolResult.CostUSD it sees; the supervisor
	// reads the total at materialize time via the
	// ToolCostProvider closure (see StartParams below). Mutex-
	// guarded because tool dispatch could fan out across
	// goroutines in the future, even though today it's serial per
	// round.
	var (
		toolCostMu    sync.Mutex
		toolCostTotal float64
		toolCostAny   bool
	)
	appendToolCost := func(c float64) {
		if c <= 0 {
			return
		}
		toolCostMu.Lock()
		defer toolCostMu.Unlock()
		toolCostTotal += c
		toolCostAny = true
	}
	readToolCost := func() *float64 {
		toolCostMu.Lock()
		defer toolCostMu.Unlock()
		if !toolCostAny {
			return nil
		}
		v := toolCostTotal
		return &v
	}
	// Per-run buffer for tool spans. The tool_loop appends here on
	// every dispatch; the post-materialize hook drains the buffer
	// and fans out one Langfuse span event per call, all nested
	// under the parent assistant trace via the just-materialized
	// message ID. Skipped entirely when Langfuse isn't configured
	// (the appender callback is still wired so the cost is one
	// nil-check per call rather than a control-flow branch).
	var (
		toolSpanMu      sync.Mutex
		toolSpanPending []ToolSpan
	)
	appendToolSpan := func(sp ToolSpan) {
		toolSpanMu.Lock()
		defer toolSpanMu.Unlock()
		toolSpanPending = append(toolSpanPending, sp)
	}
	var sendFunc func(driverCtx context.Context) (<-chan providers.Chunk, error)
	switch {
	case isStateful:
		// Walk up from the row this turn hangs off to find the handle to
		// extend. userMsgRow is the freshly-inserted user message on a normal
		// send (no handle of its own, so the walk continues to the assistant
		// above it) and the parent row on regenerate or continue, which is
		// exactly the state each of those wants to resume from.
		//
		// One known wrong answer: "save and resend" on an EDITED assistant
		// turn. The handle names the harness state containing the original
		// text, and the harness has no way to be told it changed. The edit
		// shows in Psmith's history and not in the harness's.
		handle, herr := s.resolveHarnessHandle(ctx, userMsgRow.ID)
		if herr != nil {
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("resolve harness handle: %w", herr))
		}
		var outgoing providers.WireMessage
		if n := len(sendReq.Messages); n > 0 {
			outgoing = sendReq.Messages[n-1]
		}
		sendFunc = s.statefulSendFunc(stateful, handle, modelID,
			s.resolveHarnessSystemPrompt(ctx, activeCtx.ID, pipeline),
			sendReq.Settings, outgoing)
	case len(sendReq.Tools) > 0:
		// Tools present → wrap the driver's Send in a per-round tool loop
		// that drains tool_use, dispatches to the owning plugin, and
		// re-issues the request with tool_results. The supervisor sees a
		// single linear chunk stream.
		sendFunc = makeToolLoopSendFunc(stateless, sendReq, pipeline, s.logger, appendToolAttachment, appendToolCost, appendToolSpan, s.newProviderResolver(conv.UserID), s.elicit, conv.ID, conv.UserID, activeCtx.ID, s.searcher, s.deviceToolBroker, s.deviceToolRegistry,
			func(pluginName string) host.PluginStateStore {
				return s.newPluginStateStore(pluginName, conv.UserID, conv.ID, userMsgRow.ID)
			})
	default:
		sendFunc = func(driverCtx context.Context) (<-chan providers.Chunk, error) {
			return stateless.Send(driverCtx, sendReq)
		}
	}
	ownerUserID := conv.UserID
	postMaterialize := func(persistCtx context.Context, assistantMsgID uuid.UUID) {
		// 1. Persist any tool-result attachments collected during
		//    the run. Best-effort: a failure logs and continues so
		//    the rest of post-materialize work isn't blocked.
		toolAttachMu.Lock()
		atts := append([]pluginapi.ToolAttachment(nil), toolAttachPending...)
		toolAttachPending = nil
		toolAttachMu.Unlock()
		if len(atts) > 0 {
			if err := s.persistToolResultAttachments(persistCtx, ownerUserID, assistantMsgID, atts); err != nil {
				s.logger.Warn("persist tool-result attachments failed",
					"err", err,
					"assistant_msg_id", assistantMsgID,
					"count", len(atts))
			}
		}

		// 1b. Bind any plugin state computed during the turn to the
		//     assistant message that produced it. This is the only
		//     moment the binding can happen: a tool runs mid-generation,
		//     when no assistant row exists yet to key state to, so the
		//     plugin holds its result on the per-send instance until
		//     here. Keying to the message rather than the conversation
		//     is what makes a fork or a regenerate an independent
		//     lineage instead of an overwrite.
		//
		//     Best-effort per plugin: a failure logs and the others
		//     still bind. A missed bind leaves the turn without a
		//     snapshot, which the next turn's ancestor walk absorbs by
		//     finding the previous one — the campaign replays that turn
		//     rather than advancing on a state nobody recorded.
		for _, ps := range pipeline.PendingPluginStates() {
			gs := s.newPluginStateStore(ps.PluginName, ownerUserID, conv.ID, assistantMsgID)
			if err := gs.Save(persistCtx, assistantMsgID, ps.State, ps.Version); err != nil {
				s.logger.Warn("bind plugin state failed",
					"err", err,
					"plugin", ps.PluginName,
					"assistant_msg_id", assistantMsgID,
					"state_version", ps.Version)
			}
		}

		// 2. Drain the tool-span buffer. Spans land in Langfuse
		//    nested under the assistant trace, so we hand them to
		//    EmitLangfuseTurn which builds the parent trace + gen
		//    and the child spans together.
		toolSpanMu.Lock()
		spans := append([]ToolSpan(nil), toolSpanPending...)
		toolSpanPending = nil
		toolSpanMu.Unlock()

		// 3. Fire the Langfuse trace + generation + spans. Skipped
		//    silently when the user hasn't configured the
		//    integration. Runs in this same goroutine so the
		//    span buffer drain is causally before any
		//    process-wide hooks see the materialised message.
		s.emitLangfuseAssistantTurn(persistCtx, conv.UserID, conv.ID, activeCtx.ID, providerID, assistantMsgID, spans)
	}

	// Hand the chunk channel to the supervisor; it persists chunks, fans out to subscribers,
	// and materializes the assistant message when the stream terminates.
	// Cache observability: hash the prefix and (if there's a previous turn for
	// this context) compute the stable-prefix length + trailing-edge depth.
	// Failure here is non-fatal — diagnostics, not correctness — so we log and
	// continue rather than aborting the send.
	// The UNTRIMMED prefix on purpose. An attached explicit cache trims
	// sendReq.Messages to the uncached tail, and hashing that would read as a
	// near-total prefix change every time the cache worked.
	cacheObs, cacheErr := observePrefixCache(ctx, s.queries, activeCtx.ID, built.wirePrefix)
	if cacheErr != nil {
		s.logger.Warn("cache observation failed", "err", cacheErr, "context_id", activeCtx.ID)
	}

	runID, err := s.supervisor.Start(ctx, stream.StartParams{
		ConversationID:  conv.ID,
		UserID:          conv.UserID,
		ContextID:       activeCtx.ID,
		ParentMessageID: &userMsgRow.ID,
		ProviderID:      providerID,
		ModelID:         modelID,
		Purpose:         stream.PurposeAssistantResponse,
		Persona:         route.Persona,
		PersonaIndex:    route.PersonaIndex,
		SendFunc:        sendFunc,
		// Hand the constructed driver to the supervisor so it can populate
		// thinking_provider_type + thinking_rendered_text on the assistant
		// row. `stateless` already implements providers.Provider via the
		// embedded interface chain.
		Provider:                stateless,
		ExplicitCacheAttached:   explicitCacheAttached,
		Pipeline:                pipeline,
		OnAssistantMaterialized: postMaterialize,
		ToolCostProvider:        readToolCost,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("start stream: %w", err))
	}

	// Persist cache observability onto the freshly-created stream_run row so
	// subsequent turns can compare against it. Same non-fatal posture as the
	// observation step itself.
	if cacheErr == nil {
		if err := recordPrefixObservation(ctx, s.queries, runID, cacheObs); err != nil {
			s.logger.Warn("record prefix observation failed", "err", err, "run_id", runID)
		}
	}

	runRow, err := s.supervisor.Get(ctx, runID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	userProto := messageToProto(userMsgRow)
	// Bind attachments to the response so the client's optimistic
	// update sees the just-attached chips on the new user row.
	// `loadAttachmentsByMessage` returns nil for empty input, which
	// is fine for the regenerate path (existing parent row).
	if attBy, aerr := loadAttachmentsByMessage(ctx, s.queries, []uuid.UUID{userMsgRow.ID}); aerr == nil {
		userProto.Attachments = attBy[userProto.Id]
	}
	applyDisplay(userProto, pipeline)
	// The user row + started run are already visible to other
	// clients; the assistant terminal will publish separately via
	// the supervisor's materialization hook.
	s.publishConversationEvent(ctx, conv.UserID, conv.ID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.SendMessageResponse{
		UserMessage: userProto,
		StreamRun:   streamRunToProto(runRow),
	}), nil
}

// currentLeaf returns the branch head this send will extend, for state reads
// that have to happen before the user row exists. An explicit parent wins; a
// conversation with no messages yet returns the zero uuid, which the state
// store already treats as "nothing to anchor to".
func (s *Service) currentLeaf(ctx context.Context, activeCtx store.Context, requestedParent *string) (uuid.UUID, error) {
	if requestedParent != nil && *requestedParent != "" {
		id, err := uuid.Parse(*requestedParent)
		if err != nil {
			return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid parent_message_id: %w", err))
		}
		return id, nil
	}
	if activeCtx.CurrentLeafMessageID != nil {
		return *activeCtx.CurrentLeafMessageID, nil
	}
	// A conversation with no messages yet. Not an error: the caller only wants
	// an anchor for reading state, and resolveParent does the authoritative
	// resolution inside the critical section.
	return uuid.Nil, nil
}

// defaultsForProfile resolves a profile id to its inherited provider/model
// defaults. Returns zero values when the profile has none, which callers treat
// as "fall through" rather than as an error.
func (s *Service) defaultsForProfile(ctx context.Context, profileID string) (uuid.UUID, string, error) {
	id, err := uuid.Parse(profileID)
	if err != nil {
		return uuid.Nil, "", nil
	}
	resolved, err := s.resolveProfile(ctx, id)
	if err != nil {
		// A member profile that has been deleted should not brick the
		// conversation.
		return uuid.Nil, "", nil
	}
	if resolved.DefaultSettings == nil {
		return uuid.Nil, "", nil
	}
	defaults, err := profiles.DefaultsFromJSON(resolved.DefaultSettings)
	if err != nil || defaults == nil ||
		defaults.DefaultProviderId == nil || defaults.DefaultModelId == nil {
		return uuid.Nil, "", nil
	}
	pid, err := uuid.Parse(*defaults.DefaultProviderId)
	if err != nil {
		return uuid.Nil, "", nil
	}
	return pid, *defaults.DefaultModelId, nil
}

// preparedTurn is everything resolved before a turn touches the database.
//
// SendMessage used to compute all of this inline, which made the function's
// first two hundred lines a mix of validation, resolution and policy with no
// boundary between them. Pulling it out is not just line count: everything
// here is side-effect free, so it can be reasoned about and tested without a
// transaction, and the critical section that follows starts from a value
// rather than from thirty locals.
type preparedTurn struct {
	user      auth.User
	conv      store.Conversation
	activeCtx store.Context

	// extendsTurn covers regenerate AND continue_discussion: both parent off
	// an existing row and insert no user message.
	extendsTurn bool

	pipeline pluginapi.Pipeline
	route    pluginapi.TurnRoute
	routed   bool

	providerID   uuid.UUID
	modelID      string
	provRow      store.UserModelProvider
	enabledModel store.UserModel
}

// prepareTurn validates the request and resolves everything the send needs,
// without writing anything. Every failure here is a rejection the caller
// surfaces unchanged.
func (s *Service) prepareTurn(ctx context.Context, req *connect.Request[psmithv1.SendMessageRequest]) (context.Context, preparedTurn, error) {
	var t preparedTurn
	// Regenerate-mode skips the user-message-create step entirely; the
	// stream parents off an existing user row. Content is meaningless in
	// that mode (the user row already carries it). Non-regen requires
	// EITHER non-empty content OR ≥1 attachment — an "image-only" turn
	// ("look at this") is a valid first message.
	//
	// continue_discussion takes the same structural path: it also parents off
	// an existing row and inserts no user message. The two are kept as
	// separate flags because they mean opposite things to a reader and the
	// clients present them differently — regenerate discards an answer,
	// continue keeps it and adds another speaker — while sharing every
	// mechanic below.
	// One profile resolution for the whole send. Four helpers below each ask a
	// different question of the same profile and each was written to resolve
	// for itself; without this they walk the same inheritance chain four times.
	ctx = withProfileCache(ctx, newProfileCache(s.queries))

	extendsTurn := req.Msg.Regenerate || req.Msg.ContinueDiscussion
	if !extendsTurn && req.Msg.Content == "" && len(req.Msg.AttachmentFileIds) == 0 {
		return ctx, t, connect.NewError(connect.CodeInvalidArgument, errors.New("content or attachment is required"))
	}
	if extendsTurn && (req.Msg.ParentMessageId == nil || *req.Msg.ParentMessageId == "") {
		verb := "regenerate"
		if req.Msg.ContinueDiscussion {
			verb = "continue_discussion"
		}
		return ctx, t, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s requires parent_message_id", verb))
	}
	if req.Msg.ForkAtRoot {
		if extendsTurn {
			return ctx, t, connect.NewError(connect.CodeInvalidArgument, errors.New("fork_at_root can't be combined with regenerate or continue_discussion"))
		}
		if req.Msg.ParentMessageId != nil && *req.Msg.ParentMessageId != "" {
			return ctx, t, connect.NewError(connect.CodeInvalidArgument, errors.New("fork_at_root takes no parent_message_id"))
		}
	}
	user := auth.MustFromContext(ctx)

	convID, err := uuid.Parse(req.Msg.ConversationId)
	if err != nil {
		return ctx, t, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid conversation_id: %w", err))
	}
	conv, err := s.fetchOwnedConversation(ctx, convID, user.ID)
	if err != nil {
		return ctx, t, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return ctx, t, err
	}
	if err := s.requireNoActiveStream(ctx, conv.ID); err != nil {
		return ctx, t, err
	}

	activeCtx, err := s.queries.GetActiveContextByConversation(ctx, conv.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ctx, t, connect.NewError(connect.CodeFailedPrecondition, errors.New("conversation has no active context"))
		}
		return ctx, t, connect.NewError(connect.CodeInternal, err)
	}
	if err := s.requireNoPendingCompactionSummary(ctx, activeCtx.ID); err != nil {
		return ctx, t, err
	}

	// A continue extends whatever the client was looking at, so it is only
	// valid against the branch head the client saw. Two clients tapping
	// continue at the same moment would otherwise each add a speaker to the
	// same turn, and the second would read as a duplicate rather than as a
	// reply to the first.
	//
	// Regenerate deliberately skips this: forking off a non-leaf message is
	// the whole point of it.
	if req.Msg.ContinueDiscussion && activeCtx.CurrentLeafMessageID != nil {
		if *req.Msg.ParentMessageId != activeCtx.CurrentLeafMessageID.String() {
			return ctx, t, connect.NewError(connect.CodeAborted,
				errors.New("the discussion has already moved on"))
		}
	}

	// Resolve the chat-plugin pipeline before the model, not after.
	//
	// A TurnRouter gets to choose who answers, and that has to happen ahead of
	// provider/model resolution because it changes the answer. Pipeline
	// resolution depends only on the conversation, so hoisting it above the
	// provider lookup is safe; everything between here and the user-row INSERT
	// still sees it. It is reused for history.Build (SystemPrompter +
	// HistoryTransformer), for the OutgoingEnvelope that rewrites what gets
	// persisted, and for the response's display transform.
	pipeline, err := s.resolvePipelineForConversation(ctx, conv)
	if err != nil {
		return ctx, t, connect.NewError(connect.CodeInternal, fmt.Errorf("resolve plugin pipeline: %w", err))
	}

	// Ask the pipeline who speaks this turn, anchored at the branch as it
	// stands before this send. A router that declines leaves resolution to the
	// ordinary chain.
	routeLeaf, err := s.currentLeaf(ctx, activeCtx, req.Msg.ParentMessageId)
	if err != nil {
		return ctx, t, err
	}
	if req.Msg.ForkAtRoot {
		// A new root has no branch behind it yet.
		routeLeaf = uuid.Nil
	}
	route, routed := pipeline.RouteTurn(ctx, func(c context.Context, pluginName string) context.Context {
		c = host.WithPluginStateStore(c, s.newPluginStateStore(pluginName, conv.UserID, conv.ID, routeLeaf))
		// A router may want to ask a cheap model who should speak. Scoped to
		// the conversation's owner, so it can only spend their credentials.
		return host.WithCompleter(c, s.newPluginCompleter(conv.UserID))
	})

	// Resolve provider/model from route → request → conversation settings →
	// profile defaults.
	providerID, modelID, err := s.resolveProviderModel(ctx, conv, req.Msg, route, routed)
	if err != nil {
		return ctx, t, err
	}

	// Validate the provider belongs to the caller and the model is enabled on it.
	provRow, err := s.queries.GetUserModelProvider(ctx, providerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ctx, t, connect.NewError(connect.CodeInvalidArgument, errors.New("provider not found"))
		}
		return ctx, t, connect.NewError(connect.CodeInternal, err)
	}
	if provRow.UserID != user.ID {
		return ctx, t, connect.NewError(connect.CodeInvalidArgument, errors.New("provider not found"))
	}
	enabledModel, err := s.queries.GetEnabledUserModel(ctx, store.GetEnabledUserModelParams{
		UserModelProviderID: providerID,
		ModelID:             modelID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ctx, t, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("model %q is not enabled on this provider", modelID))
		}
		return ctx, t, connect.NewError(connect.CodeInternal, err)
	}

	// Capability gate: reject the send before doing any expensive work
	// when the resolved model can't drive the turn's plugin pipeline
	// (e.g. an `mcp` plugin, on the profile or on this conversation, with
	// a model that can't call tools). The error is FailedPrecondition so
	// clients can surface the mismatch and prompt the user to either
	// change models or drop the offending plugin.
	if err := validateModelCapabilities(pipeline, modelID, enabledModel.Capabilities); err != nil {
		return ctx, t, err
	}
	t.user = user
	t.conv = conv
	t.activeCtx = activeCtx
	t.extendsTurn = extendsTurn
	t.pipeline = pipeline
	t.route = route
	t.routed = routed
	t.providerID = providerID
	t.modelID = modelID
	t.provRow = provRow
	t.enabledModel = enabledModel
	return ctx, t, nil
}

// commitUserMessage runs the write half of a send: resolve the parent, insert
// the user row, advance the context cursor.
//
// Split from SendMessage because it is the only part that writes, and keeping
// it whole makes the transaction's boundaries something you can see rather
// than something you have to trace through two hundred lines. Everything
// before it is resolution; everything after it is network I/O.
//
// All three operations are serialized via SELECT FOR UPDATE on the contexts
// row. Without that, concurrent sends on one context race: the second's
// resolveParent fallback reads the first's just-inserted row before the
// first's cursor advances, producing a chain where there should be siblings.
// The lock covers only these three operations; the slow upstream call happens
// after Commit so no request ever blocks another on network I/O.
//
// On an extending turn (regenerate or continue) nothing is inserted and the
// returned row is the existing message being extended from.
func (s *Service) commitUserMessage(
	ctx context.Context,
	req *connect.Request[psmithv1.SendMessageRequest],
	t preparedTurn,
) (store.Message, error) {
	user, conv, activeCtx := t.user, t.conv, t.activeCtx
	extendsTurn := t.extendsTurn
	pipeline := t.pipeline
	if s.pool == nil {
		return store.Message{}, connect.NewError(connect.CodeUnimplemented, errors.New("SendMessage requires pool dependency"))
	}
	userMsgID, err := uuid.NewV7()
	if err != nil {
		return store.Message{}, connect.NewError(connect.CodeInternal, err)
	}
	var userMsgRow store.Message
	if extendsTurn {
		// Regenerate: parent_message_id references an existing row in the
		// active context. Don't insert a new user row; just load the
		// parent and let the rest of the handler use it as the stream's
		// parent. Two valid shapes:
		//
		//   - parent.role == "user": new assistant becomes a sibling of
		//     any previous assistant under this user message. Standard
		//     "Reload" affordance on an assistant turn.
		//   - parent.role == "assistant": new assistant chains AFTER the
		//     parent assistant — produces two assistants in a row. Powers
		//     "Save and Resend" on an edited assistant: the edit stays
		//     in place and the model continues from there. The wire
		//     prefix sent to the LLM ends with the parent assistant; not
		//     all providers support that gracefully (Anthropic does via
		//     prefill, OpenAI Chat may error). We surface upstream
		//     errors verbatim rather than refusing the request.
		//
		// Other roles (system, summary, context) remain rejected — they
		// have no defined "regenerate from here" semantics.
		pid, perr := uuid.Parse(*req.Msg.ParentMessageId)
		if perr != nil {
			return store.Message{}, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid parent_message_id: %w", perr))
		}
		row, gerr := s.queries.GetMessageByID(ctx, pid)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return store.Message{}, connect.NewError(connect.CodeNotFound, errors.New("parent_message_id not found"))
			}
			return store.Message{}, connect.NewError(connect.CodeInternal, gerr)
		}
		if row.ContextID != activeCtx.ID {
			return store.Message{}, connect.NewError(connect.CodeInvalidArgument, errors.New("parent_message_id does not belong to active context"))
		}
		if row.Role != "user" && row.Role != "assistant" {
			return store.Message{}, connect.NewError(connect.CodeInvalidArgument, errors.New("regenerate requires parent_message_id to reference a user or assistant message"))
		}
		userMsgRow = row
		// Repoint the context's current leaf to this user. Without it,
		// subsequent non-explicit-parent sends would parent off whatever
		// leaf the cursor still pointed at, not this regenerated branch.
		if _, err := s.queries.UpdateContextCurrentLeaf(ctx, store.UpdateContextCurrentLeafParams{
			ID:                   activeCtx.ID,
			CurrentLeafMessageID: &row.ID,
		}); err != nil {
			return store.Message{}, connect.NewError(connect.CodeInternal, fmt.Errorf("advance cursor: %w", err))
		}
	} else {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return store.Message{}, connect.NewError(connect.CodeInternal, fmt.Errorf("begin tx: %w", err))
		}
		// Defer rollback; commit-success is a no-op rollback by pgx.
		defer func() { _ = tx.Rollback(context.Background()) }()
		qtx := s.queries.WithTx(tx)

		// Lock the contexts row. Re-read activeCtx through the TX so we see
		// any concurrent UpdateContextCurrentLeaf committed before we got the lock.
		lockedCtx, err := qtx.GetContextByIDForUpdate(ctx, activeCtx.ID)
		if err != nil {
			return store.Message{}, connect.NewError(connect.CodeInternal, fmt.Errorf("lock context: %w", err))
		}

		// Resolve the parent message id. Chain (under the row lock):
		//   1. caller-specified parent_message_id (explicit fork or continue)
		//   2. context.current_leaf_message_id (server-tracked cursor)
		//   3. latest message in the active context (fallback for fresh contexts)
		var parentMessageID *uuid.UUID
		if !req.Msg.ForkAtRoot {
			parentMessageID, err = s.resolveParent(ctx, qtx, lockedCtx, req.Msg.ParentMessageId)
			if err != nil {
				return store.Message{}, err
			}
		}

		// Collect MessageEnvelope plugin contributions (basic_grounding,
		// future siblings). They persist in the dedicated header/trailer
		// columns — content stays exactly what the user typed, so edits,
		// display, TTS, and embeddings never see the envelope. The
		// history builder composes headers + content + trailers for the
		// wire. Device-fact envelope from the request is translated from
		// the proto enum to the plugin-side string keys; plugins ignore
		// keys they don't recognize.
		// Anchor the envelope's state reads at the branch leaf as it stands
		// BEFORE this turn: the user row does not exist yet, and what a
		// plugin needs to know here is what the branch already carries.
		var envelopeLeaf uuid.UUID
		if parentMessageID != nil {
			envelopeLeaf = *parentMessageID
		}
		headers, trailers := pipeline.OutgoingEnvelope(
			ctx,
			deviceFactsFromProto(req.Msg.DeviceFacts),
			func(c context.Context, pluginName string) context.Context {
				return host.WithPluginStateStore(c, s.newPluginStateStore(pluginName, conv.UserID, conv.ID, envelopeLeaf))
			},
		)
		var headersPtr, trailersPtr *string
		if headers != "" {
			headersPtr = &headers
		}
		if trailers != "" {
			trailersPtr = &trailers
		}

		row, err := qtx.CreateMessage(ctx, store.CreateMessageParams{
			ID:              userMsgID,
			ContextID:       lockedCtx.ID,
			ParentID:        parentMessageID,
			Role:            "user",
			Content:         req.Msg.Content,
			MessageHeaders:  headersPtr,
			MessageTrailers: trailersPtr,
		})
		if err != nil {
			return store.Message{}, connect.NewError(connect.CodeInternal, err)
		}
		userMsgRow = row

		// Advance the per-context cursor to the just-inserted user message.
		// Inside the TX so the next concurrent SendMessage observing this
		// row will see the advanced cursor.
		if _, err := qtx.UpdateContextCurrentLeaf(ctx, store.UpdateContextCurrentLeafParams{
			ID:                   lockedCtx.ID,
			CurrentLeafMessageID: &row.ID,
		}); err != nil {
			return store.Message{}, connect.NewError(connect.CodeInternal, fmt.Errorf("advance cursor: %w", err))
		}

		// Bind attachments before commit. Each attachment_file_id must
		// reference a files row owned by the same user — anything else
		// is a permissions violation we surface as InvalidArgument so a
		// misbehaving client gets a clean error rather than a silently-
		// dropped attachment.
		for i, idStr := range req.Msg.AttachmentFileIds {
			fileID, perr := uuid.Parse(idStr)
			if perr != nil {
				return store.Message{}, connect.NewError(connect.CodeInvalidArgument,
					fmt.Errorf("invalid attachment_file_id[%d]: %w", i, perr))
			}
			fileRow, ferr := qtx.GetFile(ctx, fileID)
			if ferr != nil {
				return store.Message{}, connect.NewError(connect.CodeInvalidArgument,
					fmt.Errorf("attachment_file_id[%d] not found", i))
			}
			if fileRow.UserID != user.ID {
				return store.Message{}, connect.NewError(connect.CodeInvalidArgument,
					fmt.Errorf("attachment_file_id[%d] not owned by caller", i))
			}
			if _, aerr := qtx.AttachFileToMessage(ctx, store.AttachFileToMessageParams{
				MessageID: userMsgRow.ID,
				Ordinal:   int32(i),
				FileID:    fileID,
				Kind:      attachmentKindFromMime(fileRow.MimeType),
				RoleHint:  "user_supplied",
			}); aerr != nil {
				return store.Message{}, connect.NewError(connect.CodeInternal,
					fmt.Errorf("bind attachment: %w", aerr))
			}
		}

		if err := tx.Commit(ctx); err != nil {
			return store.Message{}, connect.NewError(connect.CodeInternal, fmt.Errorf("commit: %w", err))
		}
	}
	return userMsgRow, nil
}

// builtRequest is what a turn sends, plus the two things the caller still
// needs afterwards.
type builtRequest struct {
	req providers.SendRequest
	// wirePrefix is the prefix BEFORE any explicit-cache trim, for cache
	// observability: hashing the trimmed request would report a near-total
	// prefix change on exactly the turns where caching worked.
	wirePrefix []providers.WireMessage
	// cacheAttached is nil when explicit caching does not apply, and a
	// non-nil false when the toggle was on but nothing was attached.
	cacheAttached *bool
}

// buildSendRequest assembles what goes upstream: the wire prefix from history,
// the per-turn direction, the merged call settings, and any explicit-cache
// reference the driver wants attached.
//
// Split out because this is where a turn's SHAPE is decided, and it was
// previously interleaved with the transaction above it and the closure
// plumbing below. It reads and computes; the only state it touches is the
// provider-side cache reference, which the driver owns.
//
// Returns the request plus the explicit-cache outcome, which the supervisor
// stamps onto the assistant row for forensics: nil means not applicable, and
// a non-nil false means the toggle was on but nothing was attached.
func (s *Service) buildSendRequest(
	ctx context.Context,
	req *connect.Request[psmithv1.SendMessageRequest],
	t preparedTurn,
	userMsgRow store.Message,
	driver providers.Provider,
	stateful bool,
) (builtRequest, error) {
	user, conv, activeCtx := t.user, t.conv, t.activeCtx
	extendsTurn := t.extendsTurn
	pipeline, route, routed := t.pipeline, t.route, t.routed
	modelID := t.modelID
	provRow, enabledModel := t.provRow, t.enabledModel
	// A harness holds its own transcript, so there is nothing to strip.
	if !stateful {
		s.stripExpiredBlocks(ctx, t, userMsgRow.ID)
	}
	// Build the wire prefix from history, ending at the just-inserted user message.
	includeThinking := s.resolveIncludeThinking(ctx, conv)
	wireMessages, err := history.Build(ctx, s.queries, history.Params{
		Conversation:     conv,
		LeafMessageID:    &userMsgRow.ID,
		DestProviderType: provRow.Type,
		IncludeThinking:  includeThinking,
		LatestOnly:       stateful,
		Plugins:          pipeline,
		UserID:           user.ID,
		Attachments:      s.storage,
		Logger:           s.logger,
		// Stateful plugins need their branch-scoped store to build a
		// turn-context block, the same way tool dispatch gives them one.
		PluginContext: func(c context.Context, pluginName string) context.Context {
			return host.WithPluginStateStore(c, s.newPluginStateStore(pluginName, conv.UserID, conv.ID, userMsgRow.ID))
		},
	})
	if err != nil {
		return builtRequest{}, connect.NewError(connect.CodeInternal, fmt.Errorf("build history: %w", err))
	}

	// When regenerating with an assistant parent, the wire prefix
	// naturally ends in "assistant" (no new user row was inserted). Most
	// providers — OpenAI Chat, Google Gemini — reject a contents array
	// that doesn't end with a user turn (Gemini returns 400, OpenAI
	// errors with "messages with role 'assistant' must be followed by a
	// user message"). Inject a synthetic single-space user message for
	// the wire ONLY; nothing is persisted to the messages table. The
	// new assistant's parent_id remains the parent assistant, so the
	// stored chain still reads user → assistant → assistant. The space
	// is a minimal-content nudge — using " " over "Continue." avoids
	// putting words in the user's mouth that they didn't type.
	if extendsTurn && userMsgRow.Role == "assistant" {
		wireMessages = append(wireMessages, providers.WireMessage{
			Role:    "user",
			Content: " ",
		})
	}

	// A routed turn ends with the direction naming who speaks and how long to
	// take. Wire only: it is never persisted, and the user never sees it.
	//
	// It goes at the tail rather than in the system slot on purpose. The
	// system slot is shared and cached; this changes every hop, so putting it
	// here leaves the whole prefix in front of it byte-identical and lets one
	// cache lineage serve every member.
	//
	// The normalize pass then folds it into the preceding user turn when there
	// is one, which is what puts the opening direction inside the user's own
	// message. Two consecutive user turns would be combined by the provider
	// anyway; doing it ourselves keeps the bytes deterministic.
	if routed {
		wireMessages = history.AppendDirection(wireMessages, route.Direction)
	}

	// Swap inline attachment bytes for provider-side references where the
	// driver supports it. Before the request is built, so both the cache
	// observation and the driver see the same prefix.
	s.attachProviderFiles(ctx, driver, provRow, user.ID, wireMessages)

	// Resolve effective call settings via the 4-layer chain (high precedence
	// → low): conversation > resolved profile > model > provider. The
	// per-turn `req.Msg.CallSettings` proto field exists for forward-compat
	// but is intentionally NOT merged in v1 — conversation-level granularity
	// is enough; per-message overrides clutter the composer for marginal
	// benefit. See the plan's "Resolution chain" section.
	callSettings, err := s.assembleCallSettings(ctx, conv, t.providerID, modelID, enabledModel.DefaultSettings)
	if err != nil {
		return builtRequest{}, connect.NewError(connect.CodeInternal, fmt.Errorf("assemble call settings: %w", err))
	}

	// A routed turn may bound its own reply, layered above the four-layer
	// chain. This is what makes "answer in one word" a bound rather than a
	// request: a model asked to be brief will elaborate anyway, and the token
	// cap is the only thing that actually stops it.
	if routed && route.MaxOutputTokens > 0 {
		max := int(route.MaxOutputTokens)
		callSettings.MaxOutputTokens = &max
	}

	// Gemini explicit cache hook. When call_settings.google.explicit_cache
	// is true and we're sending to a google driver, look up (or create)
	// a cachedContents resource for this (context, model). On hit:
	// trim the wire prefix to the new tail and stash the cache name on
	// settings.Google.CachedContent for the driver to attach. On miss
	// or error: send normally; failures are non-fatal.
	// Build the SendRequest before the cache hook so the hook can
	// mutate Messages + Settings in place via the driver's
	// ApplyExplicitCacheRef.
	sendReq := providers.SendRequest{
		ModelID:        modelID,
		Messages:       wireMessages,
		Settings:       callSettings,
		ConversationID: conv.ID.String(),
		Tools:          collectPipelineTools(pipeline),
	}
	if enabledModel.MaxOutputTokens != nil && *enabledModel.MaxOutputTokens > 0 {
		sendReq.ModelMaxOutputTokens = int(*enabledModel.MaxOutputTokens)
	}

	// A harness runs its own tool loop inside its own sandbox, and our loop
	// wraps a StatelessProvider it cannot re-issue a request against. Drop the
	// tools rather than send a list nothing will honour, so a profile carrying
	// tool plugins still works on a harness with its non-tool capabilities.
	if stateful {
		sendReq.Tools = nil
		return builtRequest{req: sendReq, wirePrefix: wireMessages}, nil
	}

	// Provider-agnostic explicit-cache hook. The driver opts in by
	// implementing providers.ExplicitCacheProvider; the conversations
	// service owns the lifecycle (lookup → check expiry → check
	// prefix-hash match → attach OR create-and-store). Today only the
	// Google driver implements the interface; Anthropic could grow
	// one in the future without changing this code path.
	//
	// explicitCacheAttached records the outcome for forensic stamping
	// onto the assistant message. nil → not applicable (toggle off or
	// driver doesn't implement caching); &true → cache attached;
	// &false → toggle was on but no cache attached this turn.
	var explicitCacheAttached *bool
	if callSettings.ExplicitCache != nil && *callSettings.ExplicitCache {
		if cp, ok := driver.(providers.ExplicitCacheProvider); ok {
			attached := s.maybeAttachExplicitCache(ctx, cp, provRow.Type, activeCtx.ID, modelID, &sendReq)
			explicitCacheAttached = &attached
		}
	}
	return builtRequest{
		req:           sendReq,
		wirePrefix:    wireMessages,
		cacheAttached: explicitCacheAttached,
	}, nil
}

// maxTreeRows caps a full-tree read.
//
// Not a page size: the two full_tree paths need the WHOLE tree to be correct,
// since a fork whose sibling fell off the end renders as no fork at all. This
// is the point past which the server refuses to materialize a context rather
// than risk being sized by one, and the handler reports it instead of quietly
// serving a tree with the wrong shape.
//
// Compaction bounds a context long before this in normal use, so reaching it
// means something pathological.
const maxTreeRows = 5000

// queryTreeStructure reads one over the cap, so a full page is
// distinguishable from a truncated one without a second count query.
func (s *Service) queryTreeStructure(ctx context.Context, contextID uuid.UUID) ([]store.ListMessageTreeStructureRow, error) {
	return s.queries.ListMessageTreeStructure(ctx, store.ListMessageTreeStructureParams{
		ContextID: contextID,
		RowLimit:  maxTreeRows + 1,
	})
}

func (s *Service) queryFullTree(ctx context.Context, contextID uuid.UUID) ([]store.Message, error) {
	return s.queries.ListMessagesByContext(ctx, store.ListMessagesByContextParams{
		ContextID: contextID,
		RowLimit:  maxTreeRows + 1,
	})
}

// resolveProviderModel walks the route → per-turn → conversation → profile
// chain to determine which provider/model to use. Both ids must be set
// together.
//
// A TurnRoute sits below the per-turn override deliberately. When the user
// names a speaker, that beats whatever the router would have picked; when they
// don't, the router's choice beats the conversation default, which is the
// whole point of routing.
func (s *Service) resolveProviderModel(
	ctx context.Context,
	conv store.Conversation,
	msg *psmithv1.SendMessageRequest,
	route pluginapi.TurnRoute,
	routed bool,
) (uuid.UUID, string, error) {
	// Per-turn override.
	if msg.ProviderId != nil || msg.ModelId != nil {
		if msg.ProviderId == nil || msg.ModelId == nil {
			return uuid.Nil, "", connect.NewError(connect.CodeInvalidArgument, errors.New("provider_id and model_id must be set together"))
		}
		pid, err := uuid.Parse(*msg.ProviderId)
		if err != nil {
			return uuid.Nil, "", connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid provider_id: %w", err))
		}
		return pid, *msg.ModelId, nil
	}

	// Routed speaker. Resolved through the same profile inheritance a
	// conversation default uses, so a member profile inherits its model from
	// a shared base exactly like any other profile.
	if routed && route.ProfileID != "" {
		pid, mid, err := s.defaultsForProfile(ctx, route.ProfileID)
		if err != nil {
			return uuid.Nil, "", err
		}
		if pid != uuid.Nil && mid != "" {
			return pid, mid, nil
		}
		// A member with no resolvable model falls through rather than failing
		// the send. Losing the panel is better than losing the turn.
	}

	// Conversation settings.
	if conv.Settings != nil {
		var settings psmithv1.ConversationSettings
		if err := json.Unmarshal(conv.Settings, &settings); err == nil {
			if settings.DefaultProviderId != nil && settings.DefaultModelId != nil {
				pid, err := uuid.Parse(*settings.DefaultProviderId)
				if err == nil {
					return pid, *settings.DefaultModelId, nil
				}
			}
		}
	}

	// Profile defaults (resolved through inheritance).
	resolved, err := s.resolveProfile(ctx, conv.ProfileID)
	if err != nil {
		return uuid.Nil, "", connect.NewError(connect.CodeInternal, fmt.Errorf("resolve profile: %w", err))
	}
	if resolved.DefaultSettings != nil {
		defaults, err := profiles.DefaultsFromJSON(resolved.DefaultSettings)
		if err == nil && defaults != nil &&
			defaults.DefaultProviderId != nil && defaults.DefaultModelId != nil {
			pid, perr := uuid.Parse(*defaults.DefaultProviderId)
			if perr == nil {
				return pid, *defaults.DefaultModelId, nil
			}
		}
	}

	return uuid.Nil, "", connect.NewError(connect.CodeInvalidArgument,
		errors.New("no provider/model resolved (set per-turn, conversation default, or profile default)"))
}

// resolveIncludeThinking walks conversation settings → profile defaults, default false.
func (s *Service) resolveIncludeThinking(ctx context.Context, conv store.Conversation) bool {
	if conv.Settings != nil {
		var settings psmithv1.ConversationSettings
		if err := json.Unmarshal(conv.Settings, &settings); err == nil && settings.IncludeThinkingInHistory != nil {
			return *settings.IncludeThinkingInHistory
		}
	}
	resolved, err := s.resolveProfile(ctx, conv.ProfileID)
	if err != nil {
		return false
	}
	if resolved.DefaultSettings != nil {
		defaults, err := profiles.DefaultsFromJSON(resolved.DefaultSettings)
		if err == nil && defaults != nil && defaults.IncludeThinkingInHistory != nil {
			return *defaults.IncludeThinkingInHistory
		}
	}
	return false
}

// resolveParent picks the parent message id for a new user message. Resolution
// chain:
//
//  1. caller-specified parent_message_id (validated to live in this context).
//  2. activeCtx.CurrentLeafMessageID — the server-tracked cursor.
//  3. latest message in this context by created_at — fallback for fresh
//     contexts (and for cursors cleared by ON DELETE SET NULL).
//
// Returns nil when the context has no messages at all (the user message
// will be a root).
//
// q is passed explicitly so callers can run resolveParent inside a
// transaction (SendMessage uses the TX-bound queries to read the locked
// contexts row + the most-recent committed messages).
func (s *Service) resolveParent(ctx context.Context, q *store.Queries, activeCtx store.Context, requested *string) (*uuid.UUID, error) {
	if requested != nil {
		pid, err := uuid.Parse(*requested)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid parent_message_id: %w", err))
		}
		msg, err := q.GetMessageByID(ctx, pid)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, connect.NewError(connect.CodeNotFound, errors.New("parent_message_id not found"))
			}
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		if msg.ContextID != activeCtx.ID {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("parent_message_id is in a different context"))
		}
		return &pid, nil
	}
	if activeCtx.CurrentLeafMessageID != nil {
		pid := *activeCtx.CurrentLeafMessageID
		return &pid, nil
	}
	// Fallback: pick the latest message in the active context as the chronological tip.
	tipID, err := q.GetLatestMessageID(ctx, activeCtx.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return &tipID, nil
}

// ---------------------------------------------------------------------------
// settings translation
// ---------------------------------------------------------------------------

// decodeCallSettingsBytes decodes the JSONB blob persisted in
// `user_models.default_settings` (the model layer of the resolution chain)
// into a proto CallSettings. Returns nil for an empty/invalid blob — the
// model layer contributes nothing in that case.
func decodeCallSettingsBytes(b []byte) *psmithv1.CallSettings {
	if len(b) == 0 {
		return nil
	}
	cs, err := profiles.UnmarshalCallSettings(b)
	if err != nil {
		return nil
	}
	return cs
}

// loadProviderDefaultSettings loads the bottom-of-chain provider-level
// CallSettings from `user_model_providers.default_settings`. Returns
// (nil, nil) when the column is NULL — that layer contributes nothing.
func (s *Service) loadProviderDefaultSettings(ctx context.Context, providerID uuid.UUID) (*psmithv1.CallSettings, error) {
	prov, err := s.queries.GetUserModelProvider(ctx, providerID)
	if err != nil {
		return nil, fmt.Errorf("load provider %s: %w", providerID, err)
	}
	return decodeCallSettingsBytes(prov.DefaultSettings), nil
}

// assembleCallSettings sparse-merges the four layers of the resolution chain
// in highest-precedence-first order:
//
//	conversation.settings.call_settings
//	  > resolved_profile.default_settings.call_settings
//	    > user_model.default_settings
//	      > user_model_provider.default_settings
//
// Each layer's set fields override the layers below; unset fields fall
// through. Returns the driver-side struct ready to ship via SendRequest.
//
// Implementation: load every layer's proto, then nest MergeCallSettings calls
// from the bottom up so the precedence reads top-down at the call site.
func (s *Service) assembleCallSettings(
	ctx context.Context,
	conv store.Conversation,
	providerID uuid.UUID,
	modelID string,
	modelDefaultSettingsBytes []byte,
) (providers.CallSettings, error) {
	// Layer 4 (lowest precedence): provider.
	providerCS, err := s.loadProviderDefaultSettings(ctx, providerID)
	if err != nil {
		return providers.CallSettings{}, err
	}

	// Layer 3: model. Already loaded by the caller; decode its blob.
	modelCS := decodeCallSettingsBytes(modelDefaultSettingsBytes)

	// Layer 2: resolved profile (with parent-chain inheritance baked into
	// resolved.DefaultSettings.call_settings by profiles.Resolve).
	resolved, err := s.resolveProfile(ctx, conv.ProfileID)
	if err != nil {
		return providers.CallSettings{}, fmt.Errorf("resolve profile: %w", err)
	}
	profileCS := extractProfileCallSettings(resolved.DefaultSettings)

	// Layer 1 (highest precedence): conversation.
	convCS := extractConversationCallSettings(conv.Settings)

	// Merge bottom-up.
	merged := profiles.MergeCallSettings(
		convCS,
		profiles.MergeCallSettings(
			profileCS,
			profiles.MergeCallSettings(modelCS, providerCS),
		),
	)
	return protoCallSettingsToProvider(merged), nil
}

// extractProfileCallSettings pulls the call_settings sub-object out of a
// profile's default_settings JSONB blob. Returns nil for an empty blob or
// missing field — that layer contributes nothing to the merge.
func extractProfileCallSettings(blob []byte) *psmithv1.CallSettings {
	if len(blob) == 0 {
		return nil
	}
	var s struct {
		CallSettings json.RawMessage `json:"call_settings,omitempty"`
	}
	if err := json.Unmarshal(blob, &s); err != nil {
		return nil
	}
	if len(s.CallSettings) == 0 {
		return nil
	}
	cs, err := profiles.UnmarshalCallSettings(s.CallSettings)
	if err != nil {
		return nil
	}
	return cs
}

// extractConversationCallSettings pulls the call_settings sub-object out of a
// conversation's settings JSONB blob. The blob is protojson-encoded
// (see convert.go::settingsToJSON); we use the same decoder to honour
// proto's optional-field presence rules.
var conversationSettingsExtractUnmarshaller = protojson.UnmarshalOptions{DiscardUnknown: true}

func extractConversationCallSettings(blob []byte) *psmithv1.CallSettings {
	if len(blob) == 0 {
		return nil
	}
	var settings psmithv1.ConversationSettings
	if err := conversationSettingsExtractUnmarshaller.Unmarshal(blob, &settings); err != nil {
		return nil
	}
	return settings.CallSettings
}

// protoCallSettingsToProvider converts a proto CallSettings (the wire/storage
// shape) into the driver-side struct (what providers.SendRequest carries).
// Drivers pluck whatever subset they support; the rest is silently dropped.
// protoCallSettingsToProvider is a thin alias for the shared converter
// in internal/protoconv. Kept so the call sites in this file stay
// terse; remove if the package gets refactored to use the converter
// directly everywhere.
func protoCallSettingsToProvider(s *psmithv1.CallSettings) providers.CallSettings {
	return protoconv.CallSettings(s)
}

// streamRunToProto converts a store.StreamRun to its proto shape.
func streamRunToProto(r store.StreamRun) *psmithv1.StreamRun {
	out := &psmithv1.StreamRun{
		Id:             r.ID.String(),
		ConversationId: r.ConversationID.String(),
		ContextId:      r.ContextID.String(),
		ModelId:        r.ModelID,
		Status:         statusToProto(r.Status),
		Purpose:        purposeToProto(r.Purpose),
		StartedAt:      timestamppb.New(r.StartedAt),
		ErrorPayload:   r.ErrorPayload,
	}
	// NULL once the provider is deleted: the FK is ON DELETE SET NULL so
	// historical runs outlive their provider.
	if r.ProviderID != nil {
		out.ProviderId = r.ProviderID.String()
	}
	if r.ParentMessageID != nil {
		s := r.ParentMessageID.String()
		out.ParentMessageId = &s
	}
	if r.EndedAt != nil {
		out.EndedAt = timestamppb.New(*r.EndedAt)
	}
	_ = out.StartedAt // ensure timestamppb import is used in all branches
	if r.ResultMessageID != nil {
		s := r.ResultMessageID.String()
		out.ResultMessageId = &s
	}
	if r.ResultContextID != nil {
		s := r.ResultContextID.String()
		out.ResultContextId = &s
	}
	out.PrefixLength = r.PrefixLength
	out.CacheStablePrefixLength = r.CacheStablePrefixLength
	out.CacheTrailingDepth = r.CacheTrailingDepth
	return out
}

func statusToProto(s string) psmithv1.StreamRunStatus {
	switch s {
	case "running":
		return psmithv1.StreamRunStatus_STREAM_RUN_STATUS_RUNNING
	case "completed":
		return psmithv1.StreamRunStatus_STREAM_RUN_STATUS_COMPLETED
	case "errored":
		return psmithv1.StreamRunStatus_STREAM_RUN_STATUS_ERRORED
	case "cancelled":
		return psmithv1.StreamRunStatus_STREAM_RUN_STATUS_CANCELLED
	case "interrupted":
		return psmithv1.StreamRunStatus_STREAM_RUN_STATUS_INTERRUPTED
	}
	return psmithv1.StreamRunStatus_STREAM_RUN_STATUS_UNSPECIFIED
}

func purposeToProto(p string) psmithv1.StreamRunPurpose {
	switch p {
	case "assistant_response":
		return psmithv1.StreamRunPurpose_STREAM_RUN_PURPOSE_ASSISTANT_RESPONSE
	case "compression":
		return psmithv1.StreamRunPurpose_STREAM_RUN_PURPOSE_COMPRESSION
	}
	return psmithv1.StreamRunPurpose_STREAM_RUN_PURPOSE_UNSPECIFIED
}

// silence "imported and not used" for the time package if helpers above don't reference it directly.

// ---------------------------------------------------------------------------
// Plugin pipeline resolution
// ---------------------------------------------------------------------------

// resolvePluginPipeline merges profile_plugins rows across the profile parent
// chain into one pipeline, per plugin rather than per profile. Returns nil if
// no profile in the chain has any plugins. Merge rules are spelled out below.
//
// Per-plugin user-scoped global settings (`Global=true` ConfigField rows
// stored in user_plugin_settings) are merged INTO the profile-level
// config blob before the constructor runs. Profile-level config wins on
// per-key collisions; absence of a global row is treated as an empty
// object.
//
// Cycle-protected: a malformed parent_profile_id loop would otherwise hang;
// detected cycles return an error rather than infinite-looping.
//
// Merge semantics (changed in commit a285c6d9's successor):
//
//   - Walk profile parent chain leaf→root. For each plugin row found,
//     the FIRST occurrence by plugin_name wins (deepest child trumps
//     ancestors).
//   - A row with `disabled = TRUE` acts as an explicit subtract: the
//     plugin is dropped from the merged result even if an ancestor
//     defines an enabled version. Lets a child detach an inherited
//     plugin without cloning the parent's whole pipeline.
//   - Final ordering is by the winner's `ordinal`. Profile defines
//     its own slot position; collisions break alphabetically by name
//     for determinism.
//
// resolvePluginPipelineForConversation extends this with one extra
// layer on top (conversation_plugins) — see below.
func (s *Service) resolvePluginPipeline(ctx context.Context, profileID uuid.UUID) (pluginapi.Pipeline, error) {
	rows, owner, err := s.mergedProfileChainRows(ctx, profileID)
	if err != nil {
		return nil, err
	}
	return s.buildPipeline(ctx, rows, owner)
}

// resolvePluginPipelineForConversation merges conversation_plugins
// rows over the profile-chain merge. Same merge rules:
//   - conv-level row by plugin_name wins over the profile chain
//   - conv-level row with disabled=TRUE removes the plugin
//   - sort the final set by ordinal (conv-level rows may reorder)
func (s *Service) resolvePluginPipelineForConversation(ctx context.Context, conv store.Conversation) (pluginapi.Pipeline, error) {
	rows, owner, err := s.mergedProfileChainRowsForConversation(ctx, conv)
	if err != nil {
		return nil, err
	}
	return s.buildPipeline(ctx, rows, owner)
}

// mergedRow holds one resolved entry after the chain walk + dedup +
// per-field merge. `Config` carries the FINAL post-merge plaintext
// bytes ready for the plugin constructor — every contributing layer
// has already been decrypted and combined via pluginapi.MergeLayeredConfigs.
type mergedRow struct {
	Name    string
	Ordinal int32
	Config  []byte
}

// layeredPlugin tracks every contributing config layer for one plugin
// name as the resolver walks the chain. ConfigLayers are stored in
// root-to-leaf order (oldest ancestor first, conversation override
// last). Disabled rows DROP the plugin entirely — once seen anywhere
// closer to the leaf they wipe out further ancestor contributions.
type layeredPlugin struct {
	name    string
	ordinal int32 // leaf-most non-disabled layer's ordinal wins
	layers  [][]byte
}

// mergedProfileChainRows walks the profile parent chain and returns
// one row per active plugin, with every contributing layer's config
// already field-merged via `pluginapi.MergeLayeredConfigs`. Disabled
// rows subtract a plugin from the resolver chain. Plus the owner
// user_id for the global-merge step.
func (s *Service) mergedProfileChainRows(ctx context.Context, profileID uuid.UUID) ([]mergedRow, uuid.UUID, error) {
	layered, owner, err := s.layeredProfileChain(ctx, profileID)
	if err != nil {
		return nil, uuid.Nil, err
	}
	rows, err := flattenLayered(layered)
	if err != nil {
		return nil, uuid.Nil, err
	}
	return rows, owner, nil
}

// layeredProfileChain walks leaf → root, accumulating every layer of
// every plugin's config along the way. Decryption happens per-layer
// here so the caller only sees plaintext bytes. Returns one
// `layeredPlugin` per active plugin (disabled rows wipe entries).
func (s *Service) layeredProfileChain(ctx context.Context, profileID uuid.UUID) (map[string]*layeredPlugin, uuid.UUID, error) {
	cur := profileID
	seen := make(map[uuid.UUID]bool)
	byName := make(map[string]*layeredPlugin)
	dropped := make(map[string]bool)
	var owner uuid.UUID
	for {
		if seen[cur] {
			return nil, uuid.Nil, fmt.Errorf("plugin resolve: parent-profile cycle at %s", cur)
		}
		seen[cur] = true

		prof, err := s.queries.GetProfileByID(ctx, cur)
		if err != nil {
			return nil, uuid.Nil, fmt.Errorf("get profile %s: %w", cur, err)
		}
		owner = prof.UserID

		rows, err := s.queries.ListProfilePlugins(ctx, cur)
		if err != nil {
			return nil, uuid.Nil, fmt.Errorf("list profile plugins: %w", err)
		}
		for _, r := range rows {
			if dropped[r.PluginName] {
				continue
			}
			if r.Disabled {
				dropped[r.PluginName] = true
				delete(byName, r.PluginName)
				continue
			}
			cfg, err := crypto.ResolveSecret(s.cipher, r.ConfigEncrypted, r.Config)
			if err != nil {
				return nil, uuid.Nil, fmt.Errorf("decrypt plugin %s: %w", r.PluginName, err)
			}
			entry, ok := byName[r.PluginName]
			if !ok {
				// First time we see this name — walking leaf → root
				// so this is the leaf-most occurrence; its ordinal
				// wins the final pipeline sort.
				entry = &layeredPlugin{name: r.PluginName, ordinal: r.Ordinal}
				byName[r.PluginName] = entry
			}
			// Prepending keeps the slice in root-to-leaf order.
			entry.layers = append([][]byte{cfg}, entry.layers...)
		}

		if prof.ParentProfileID == nil {
			break
		}
		cur = *prof.ParentProfileID
	}
	return byName, owner, nil
}

// mergeConversationOverrides layers conversation_plugins rows over a
// resolved-and-merged profile-chain result. Same semantics as before:
// disabled removes the plugin entirely; non-disabled conv rows
// contribute a final layer (their config field-merges into the
// inherited chain via pluginapi.MergeLayeredConfigs).
//
// `profileRows` carries the already-merged config bytes for each
// inherited plugin. To layer a conv-level config on top we re-enter
// MergeLayeredConfigs with two layers: the inherited merged result
// followed by the conv-level bytes. For append-string fields that
// concatenates correctly; for replace fields the conv layer wins.
func mergeConversationOverrides(profileRows []mergedRow, convRows []store.ConversationPlugin) []mergedRow {
	byName := make(map[string]mergedRow, len(profileRows)+len(convRows))
	for _, r := range profileRows {
		byName[r.Name] = r
	}
	for _, c := range convRows {
		if c.Disabled {
			delete(byName, c.PluginName)
			continue
		}
		// Conv-level config: the encrypted column may carry the bytes,
		// but at this layer we treat whichever is non-nil as raw JSON
		// (callers that need real decryption call through the layered
		// path via mergedProfileChainRowsForConversation instead).
		convBytes := c.Config
		if convBytes == nil {
			convBytes = c.ConfigEncrypted
		}
		inherited, ok := byName[c.PluginName]
		if !ok {
			// Conv-only plugin — no inherited layer to merge against.
			byName[c.PluginName] = mergedRow{
				Name:    c.PluginName,
				Ordinal: c.Ordinal,
				Config:  convBytes,
			}
			continue
		}
		merged, err := pluginapi.MergeLayeredConfigs(c.PluginName, [][]byte{inherited.Config, convBytes})
		if err != nil {
			// Fall back to conv-wins shape; the constructor will
			// surface any structural problem.
			merged = convBytes
		}
		byName[c.PluginName] = mergedRow{
			Name:    c.PluginName,
			Ordinal: c.Ordinal,
			Config:  merged,
		}
	}
	out := make([]mergedRow, 0, len(byName))
	for _, r := range byName {
		out = append(out, r)
	}
	sortMergedRows(out)
	return out
}

// mergedProfileChainRowsForConversation walks both the profile chain
// AND the conversation_plugins override layer in one pass, decrypting
// every layer before handing them to pluginapi.MergeLayeredConfigs. This
// is the path SendMessage uses — same merge semantics as the
// profile-only path but with the conversation row treated as the
// leaf-most layer.
func (s *Service) mergedProfileChainRowsForConversation(ctx context.Context, conv store.Conversation) ([]mergedRow, uuid.UUID, error) {
	layered, owner, err := s.layeredProfileChain(ctx, conv.ProfileID)
	if err != nil {
		return nil, uuid.Nil, err
	}

	convRows, err := s.queries.ListConversationPlugins(ctx, conv.ID)
	if err != nil {
		return nil, uuid.Nil, fmt.Errorf("list conversation plugins: %w", err)
	}
	for _, c := range convRows {
		if c.Disabled {
			delete(layered, c.PluginName)
			continue
		}
		cfg, err := crypto.ResolveSecret(s.cipher, c.ConfigEncrypted, c.Config)
		if err != nil {
			return nil, uuid.Nil, fmt.Errorf("decrypt conv plugin %s: %w", c.PluginName, err)
		}
		entry, ok := layered[c.PluginName]
		if !ok {
			entry = &layeredPlugin{name: c.PluginName, ordinal: c.Ordinal}
			layered[c.PluginName] = entry
		} else {
			// Conv-level ordinal wins the final sort.
			entry.ordinal = c.Ordinal
		}
		entry.layers = append(entry.layers, cfg)
	}

	rows, err := flattenLayered(layered)
	if err != nil {
		return nil, uuid.Nil, err
	}
	return rows, owner, nil
}

// flattenLayered runs MergeLayeredConfigs per plugin and returns the
// sorted final rows.
func flattenLayered(layered map[string]*layeredPlugin) ([]mergedRow, error) {
	out := make([]mergedRow, 0, len(layered))
	for _, e := range layered {
		merged, err := pluginapi.MergeLayeredConfigs(e.name, e.layers)
		if err != nil {
			return nil, fmt.Errorf("merge layered config for %s: %w", e.name, err)
		}
		out = append(out, mergedRow{
			Name:    e.name,
			Ordinal: e.ordinal,
			Config:  merged,
		})
	}
	sortMergedRows(out)
	return out, nil
}

// sortMergedRows applies the deterministic final order: by ordinal,
// ties broken alphabetically by name.
func sortMergedRows(rows []mergedRow) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Ordinal != rows[j].Ordinal {
			return rows[i].Ordinal < rows[j].Ordinal
		}
		return rows[i].Name < rows[j].Name
	})
}

// buildPipeline runs the globals merge per row and hands the specs to
// pluginapi.Resolve. Decryption + field-merge already happened upstream
// in `mergedProfileChainRows` / `mergedProfileChainRowsForConversation`.
func (s *Service) buildPipeline(ctx context.Context, rows []mergedRow, owner uuid.UUID) (pluginapi.Pipeline, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	specs := make([]pluginapi.Spec, 0, len(rows))
	for _, r := range rows {
		merged, err := s.mergeGlobalIntoProfileConfig(ctx, owner, r.Name, r.Config)
		if err != nil {
			return nil, fmt.Errorf("merge globals for %q: %w", r.Name, err)
		}
		// MCP registry references resolve LENIENTLY at build time: a
		// row whose registry entry was deleted becomes an unconfigured
		// mcp instance (quiet no-op) instead of failing every send on
		// the profile.
		name, cfg, err := mcpreg.Resolve(ctx, s.queries, s.cipher, owner, r.Name, merged, false)
		if err != nil {
			return nil, fmt.Errorf("resolve mcp reference %q: %w", r.Name, err)
		}
		specs = append(specs, pluginapi.Spec{Name: name, Config: cfg})
	}
	return pluginapi.Resolve(specs)
}

// mergeGlobalIntoProfileConfig fetches the calling user's global config
// for one plugin and overlays the profile-level config on top (profile
// wins on per-key collisions). Empty results everywhere → returns the
// profile config unchanged. Plugins with no Global=true fields and no
// stored row simply get their original config back.
func (s *Service) mergeGlobalIntoProfileConfig(ctx context.Context, userID uuid.UUID, pluginName string, profileConfig []byte) ([]byte, error) {
	row, err := s.queries.GetUserPluginSettings(ctx, store.GetUserPluginSettingsParams{
		UserID:     userID,
		PluginName: pluginName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return profileConfig, nil
	}
	if err != nil {
		return nil, err
	}
	globalBytes, err := crypto.ResolveSecret(s.cipher, row.ConfigEncrypted, row.Config)
	if err != nil {
		return nil, fmt.Errorf("decrypt user_plugin_settings.%s: %w", pluginName, err)
	}
	if len(globalBytes) == 0 || string(globalBytes) == "{}" {
		return profileConfig, nil
	}

	// Decode both blobs, shallow-merge, re-encode. Both halves are flat
	// JSON objects (the ConfigField shape is flat — no nesting); the
	// merge is just key-by-key.
	var globalMap, profileMap map[string]any
	if err := json.Unmarshal(globalBytes, &globalMap); err != nil {
		// Malformed global blob → treat as empty rather than failing the
		// whole pipeline build. The user's profile sends should not be
		// gated by a stale-shape global row.
		return profileConfig, nil
	}
	if globalMap == nil {
		globalMap = map[string]any{}
	}
	if len(profileConfig) > 0 {
		if err := json.Unmarshal(profileConfig, &profileMap); err != nil {
			return nil, fmt.Errorf("decode profile config: %w", err)
		}
	}
	if profileMap == nil {
		profileMap = map[string]any{}
	}
	merged := make(map[string]any, len(globalMap)+len(profileMap))
	for k, v := range globalMap {
		merged[k] = v
	}
	for k, v := range profileMap {
		merged[k] = v
	}
	out, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("encode merged config: %w", err)
	}
	return out, nil
}

// resolvePipelineForConversation is a convenience wrapper. Delegates
// to resolvePluginPipelineForConversation which merges any
// conversation-level overrides over the profile-chain pipeline.
func (s *Service) resolvePipelineForConversation(ctx context.Context, conv store.Conversation) (pluginapi.Pipeline, error) {
	return s.resolvePluginPipelineForConversation(ctx, conv)
}

// ---------------------------------------------------------------------------
// Compact (user-triggered compression)
// ---------------------------------------------------------------------------

// Compact runs compression on the active context. The flow:
//
//  1. Resolve compression model + guide + mode from the profile inheritance chain.
//     The compression_provider_id, compression_model_id, and compression_guide
//     must all be set on the resolved profile; otherwise FailedPrecondition.
//  2. Render the active context's messages as a transcript and build the
//     compression prompt.
//  3. Hand to the driver and the supervisor with Purpose=Compression.
//  4. Return the stream_run_id immediately. The supervisor's terminal handler
//     dual-writes the compression_summary message in the OLD context (with
//     usage/cost) plus a new Context with the role=context message containing
//     the calculated REPLACE/APPEND content.
func (s *Service) Compact(ctx context.Context, req *connect.Request[psmithv1.CompactRequest]) (*connect.Response[psmithv1.CompactResponse], error) {
	if s.supervisor == nil || s.catalog == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("Compact requires supervisor + catalog dependencies"))
	}
	user := auth.MustFromContext(ctx)

	convID, err := uuid.Parse(req.Msg.ConversationId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid conversation_id: %w", err))
	}
	conv, err := s.fetchOwnedConversation(ctx, convID, user.ID)
	if err != nil {
		return nil, err
	}
	if err := s.requireNotArchived(conv); err != nil {
		return nil, err
	}
	if err := s.requireNoActiveStream(ctx, conv.ID); err != nil {
		return nil, err
	}

	activeCtx, err := s.queries.GetActiveContextByConversation(ctx, conv.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("conversation has no active context"))
	}
	if err := s.requireNoPendingCompactionSummary(ctx, activeCtx.ID); err != nil {
		return nil, err
	}

	// Resolve compression settings from the profile inheritance chain.
	resolved, err := s.resolveProfile(ctx, conv.ProfileID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("resolve profile: %w", err))
	}

	// Apply per-call overrides over the resolved profile values BEFORE the
	// existence checks. Each request field, when set, takes precedence over
	// the inheritance chain. The Compact page in the client uses these to
	// drive a per-invocation prompt + model picker without persisting to the
	// profile (and as a workaround when the profile resolves to a model the
	// user no longer has enabled).
	guide := resolved.CompressionGuide
	if req.Msg.CompressionGuide != nil {
		v := *req.Msg.CompressionGuide
		guide = &v
	}
	var providerID *uuid.UUID
	if resolved.CompressionProviderID != nil {
		providerID = resolved.CompressionProviderID
	}
	if req.Msg.CompressionProviderId != nil {
		pid, err := uuid.Parse(*req.Msg.CompressionProviderId)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid compression_provider_id: %w", err))
		}
		providerID = &pid
	}
	modelID := resolved.CompressionModelID
	if req.Msg.CompressionModelId != nil {
		v := *req.Msg.CompressionModelId
		modelID = &v
	}

	if guide == nil || *guide == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("compression_guide is required (set on profile or request)"))
	}
	if providerID == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("compression_provider_id is required (set on profile or request)"))
	}
	if modelID == nil || *modelID == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("compression_model_id is required (set on profile or request)"))
	}

	// Validate provider/model ownership + enablement.
	provRow, err := s.queries.GetUserModelProvider(ctx, *providerID)
	if err != nil || provRow.UserID != user.ID {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("compression provider not found"))
	}
	modelRow, err := s.queries.GetEnabledUserModel(ctx, store.GetEnabledUserModelParams{
		UserModelProviderID: provRow.ID,
		ModelID:             *modelID,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("compression model %q is not enabled", *modelID))
	}

	// Resolve compression mode (default REPLACE).
	mode := stream.CompressionModeReplace
	if resolved.CompressionMode != nil && *resolved.CompressionMode == "APPEND" {
		mode = stream.CompressionModeAppend
	}

	// Pick the parent for the compression_summary message: cursor or latest message.
	parentID, err := s.resolveParent(ctx, s.queries, activeCtx, nil)
	if err != nil {
		return nil, err
	}

	// Render the active chain — the linear walk from the current
	// leaf back to root — as a transcript for the compression
	// prompt. We use the chain (not every row in the context) so
	// forks/branches don't pollute the summary with sibling
	// turns the user can't see in the active thread.
	//
	// parentID was just resolved above; it points at the chain's
	// tip (cursor or latest). When the context is empty parentID
	// is nil and the transcript comes back empty — which the
	// "nothing to compact" check below catches the same way.
	transcript, err := s.renderTranscript(ctx, parentID, s.expiringRulesFor(ctx, conv))
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if transcript == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("nothing to compact (active context has no real turns)"))
	}

	// Build the driver and call Send.
	driver, err := s.opener().Build(ctx, provRow)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("build compression driver: %w", err))
	}
	stateless, ok := driver.(providers.StatelessProvider)
	if !ok {
		return nil, connect.NewError(connect.CodeUnimplemented, fmt.Errorf("driver %q is not a stateless provider; stateful compression not yet wired", provRow.Type))
	}

	// Compression-specific call settings. We deliberately do NOT inherit
	// the conversation's resolved CallSettings — the compressor is a
	// different job than the conversation model and the inherited
	// settings tend to make compression fail:
	//
	//   - max_tokens must budget for hidden reasoning, not just the
	//     visible summary. "Disable thinking" below is best-effort:
	//     current reasoning models think by default and spend those
	//     tokens from the SAME output budget as the summary (OpenAI
	//     MaxOutputTokens covers reasoning + text; Gemini counts
	//     thoughts toward maxOutputTokens; Anthropic adaptive models
	//     count thinking toward max_tokens). A fixed 8192 cap was
	//     routinely half-eaten by reasoning and the summary
	//     hard-truncated mid-sentence with finish_reason=max_tokens.
	//     Give the run the model's full output ceiling capped at 32k;
	//     an unknown ceiling keeps the conservative 8192 (a bigger
	//     guess would 400 on small-output models).
	//   - thinking, if enabled on the conversation's profile, would
	//     eat from the same output-token budget on Anthropic and crowd
	//     out the actual summary. Compression produces a structural
	//     document, not a reasoned answer — force-disable thinking
	//     (drivers translate the disable as faithfully as each API
	//     allows; the budget above is what actually prevents
	//     truncation where it doesn't stick).
	//   - temperature stays unset (driver default) — compression's
	//     determinism doesn't need explicit lowering and forcing 0
	//     can degrade output quality on some models.
	const (
		compressionMaxOutputTokens     = 32768
		compressionDefaultOutputTokens = 8192
	)
	maxOut := compressionDefaultOutputTokens
	if modelRow.MaxOutputTokens != nil && *modelRow.MaxOutputTokens > 0 {
		maxOut = min(int(*modelRow.MaxOutputTokens), compressionMaxOutputTokens)
	}
	compressionSettings := providers.CallSettings{
		MaxOutputTokens: &maxOut,
		Thinking:        &providers.ThinkingSettings{Effort: providers.ThinkingEffortOff},
	}
	compactSendReq := providers.SendRequest{
		ModelID: *modelID,
		Messages: []providers.WireMessage{
			{Role: "system", Content: *guide},
			// The output-discipline tail matters: thinking is only
			// best-effort disabled (see compressionSettings), and a
			// model with no thinking channel narrates its planning as
			// visible prose instead — a live compaction persisted
			// pages of "I'll set the POV as... Let me write." before
			// the document. Demand the document and nothing else.
			{Role: "user", Content: "Here is the conversation to compress.\n\n" + transcript + "\n\nProduce the summary now. Output ONLY the final summary document: no planning, no deliberation or notes to yourself, no preamble, no closing remarks. Begin directly with the summary's first line."},
		},
		Settings: compressionSettings,
	}
	// continue-on-length loop: if the model stops at the output cap
	// anyway (reasoning ate the budget, or the summary is genuinely
	// bigger than the cap), the wrapper transparently re-sends with
	// the partial summary and a continue instruction until the model
	// finishes on its own — the supervisor sees one uninterrupted
	// stream. See compact_continue.go.
	compactSendFunc := continuationSendFunc(stateless, compactSendReq, s.logger)

	// Pipeline is threaded through to the supervisor so MessageLifecycleHook
	// plugins fire when the compression_summary row is materialised. The
	// compress prompt itself doesn't run plugin transforms (that's by
	// design — see materializeCompression in internal/stream/consume.go),
	// but the post-write hook DOES fan out, so embedding / audit-style
	// plugins observe summaries the same way they observe assistant turns.
	compactPipeline, _ := s.resolvePipelineForConversation(ctx, conv)

	// Per-run hook: after the compression_summary materialises,
	// fan out a Langfuse trace tagged "compression" so the
	// observability timeline includes secondary LLM activity
	// (not just user-facing assistant turns). Skipped silently
	// when the user hasn't configured Langfuse.
	compConvID := conv.ID
	compContextID := activeCtx.ID
	compUserID := conv.UserID
	emitCompression := func(emitCtx context.Context, summaryMsgID uuid.UUID) {
		s.emitLangfuseCompressionTurn(emitCtx, compUserID, compConvID, compContextID, summaryMsgID)
	}

	runID, err := s.supervisor.Start(ctx, stream.StartParams{
		ConversationID:            conv.ID,
		UserID:                    conv.UserID,
		ContextID:                 activeCtx.ID,
		ParentMessageID:           parentID,
		ProviderID:                provRow.ID,
		ModelID:                   *modelID,
		Purpose:                   stream.PurposeCompression,
		CompressionMode:           mode,
		SendFunc:                  compactSendFunc,
		Provider:                  stateless,
		Pipeline:                  compactPipeline,
		OnCompressionMaterialized: emitCompression,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("start compression stream: %w", err))
	}
	runRow, err := s.supervisor.Get(ctx, runID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	// Other clients gate their composer on the pending compaction —
	// tell them it started; the summary terminal publishes separately
	// via the supervisor's materialization hook.
	s.publishConversationEvent(ctx, conv.UserID, conv.ID, events.ConversationChangeUpdated)
	return connect.NewResponse(&psmithv1.CompactResponse{StreamRun: streamRunToProto(runRow)}), nil
}

// renderTranscript turns the active chain — the linear walk from
// `leafID` back to root — into a plain-text transcript "[role]: content"
// suitable for embedding in a compression prompt. Skips
// role=compression_summary rows (they're audit records, not real turns).
//
// Walking the ancestor chain (rather than ListMessagesByContext) is
// load-bearing: contexts can hold multiple branches once the user
// forks via Reload, and the user only sees one branch at a time.
// Including sibling branches would feed the compressor turns the
// user-facing conversation never had — produces summaries that
// reference assistant replies the user wouldn't recognise.
//
// leafID nil = empty context: returns empty transcript.
//
// Blocks past their lifetime are left out whether or not a send has stripped
// them yet: a summary is written once, so there is no cached prefix to
// protect, and stale status text is exactly what a summary should not carry.
func (s *Service) renderTranscript(ctx context.Context, leafID *uuid.UUID, rules []pluginapi.ExpiringRule) (string, error) {
	if leafID == nil {
		return "", nil
	}
	rows, err := s.queries.ListMessageAncestorChain(ctx, *leafID)
	if err != nil {
		return "", err
	}
	ages := make([]int, len(rows))
	later := 0
	for i := len(rows) - 1; i >= 0; i-- {
		ages[i] = later
		if rows[i].Role == "assistant" {
			later++
		}
	}
	var b strings.Builder
	for i, m := range rows {
		if m.Role == roleCompressionSummary {
			continue
		}
		content := m.Content
		if m.Role == "assistant" {
			content = pluginapi.StripExpiringBlocks(content, rules, ages[i])
		}
		// system/context are framing; include them so the compressor sees the full picture.
		// user/assistant are the conversation proper.
		fmt.Fprintf(&b, "[%s]: %s\n\n", m.Role, content)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// ---------------------------------------------------------------------------
// CountContextTokens
// ---------------------------------------------------------------------------

// CountContextTokens builds the wire prefix for the active context and asks
// the destination driver how many tokens it occupies. The UI uses this
// alongside the model's context_window to advise the user when to compact.
//
// Returns Unimplemented if the destination driver doesn't satisfy
// providers.TokenCounter (OpenAI-compat doesn't, currently).
func (s *Service) CountContextTokens(ctx context.Context, req *connect.Request[psmithv1.CountContextTokensRequest]) (*connect.Response[psmithv1.CountContextTokensResponse], error) {
	if s.catalog == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("CountContextTokens requires catalog dependency"))
	}
	user := auth.MustFromContext(ctx)

	cxID, err := uuid.Parse(req.Msg.ContextId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid context_id: %w", err))
	}
	provID, err := uuid.Parse(req.Msg.ProviderId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid provider_id: %w", err))
	}
	if req.Msg.ModelId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("model_id is required"))
	}

	// Validate ownership through the context → conversation chain.
	cxRow, conv, err := s.fetchOwnedContext(ctx, cxID, user.ID)
	if err != nil {
		return nil, err
	}
	provRow, err := s.queries.GetUserModelProvider(ctx, provID)
	if err != nil || provRow.UserID != user.ID {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("provider not found"))
	}
	enabled, err := s.queries.GetEnabledUserModel(ctx, store.GetEnabledUserModelParams{
		UserModelProviderID: provRow.ID,
		ModelID:             req.Msg.ModelId,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("model %q is not enabled on this provider", req.Msg.ModelId))
	}

	// Build the wire prefix as if this context were about to be sent to the destination.
	// Use the cursor (or fallback latest) as the leaf so the full prefix is included.
	leafID, err := s.resolveParent(ctx, s.queries, cxRow, nil)
	if err != nil {
		return nil, err
	}
	includeThinking := s.resolveIncludeThinking(ctx, conv)
	wireMessages, err := history.Build(ctx, s.queries, history.Params{
		Conversation:     conv,
		LeafMessageID:    leafID,
		DestProviderType: provRow.Type,
		IncludeThinking:  includeThinking,
		UserID:           user.ID,
		Attachments:      s.storage,
		Logger:           s.logger,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("build history: %w", err))
	}

	// Build driver, type-assert to TokenCounter.
	driver, err := s.opener().Build(ctx, provRow)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("build driver: %w", err))
	}
	counter, ok := driver.(providers.TokenCounter)
	if !ok {
		return nil, connect.NewError(connect.CodeUnimplemented, fmt.Errorf("driver %q does not implement TokenCounter", provRow.Type))
	}
	count, err := counter.CountTokens(ctx, req.Msg.ModelId, wireMessages)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("count tokens: %w", err))
	}

	// Pull context_window from the user_model snapshot for convenience.
	var ctxWindow int32
	if enabled.ContextWindow != nil {
		ctxWindow = *enabled.ContextWindow
	}
	return connect.NewResponse(&psmithv1.CountContextTokensResponse{
		TokenCount:    int32(count),
		ContextWindow: ctxWindow,
	}), nil
}
