package conversations

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
)

// covWorld is one conversation with enough in it for every mutating RPC to
// have a valid target: an exchange in the active context, plus an older
// inactive context holding a compression summary awaiting promotion.
type covWorld struct {
	svc  *Service
	q    *store.Queries
	pool *pgxpool.Pool
	sup  *stream.Supervisor
	f    sendFixture
	ctx  context.Context

	userMsg store.Message
	asstMsg store.Message
	oldCtx  store.Context
	summary store.Message
}

func newCovWorld(t *testing.T) covWorld {
	t.Helper()
	svc, q, sup, pool := newFullSvcWithPool(t)
	driver := registerFakeDriver(t, "cov-world", []providers.Chunk{textChunk("ok"), doneChunk()}, nil)
	f := seedSendable(t, q, driver)
	bg := context.Background()

	guide := "Summarise."
	if err := q.UpdateProfileCompressionGuide(bg, store.UpdateProfileCompressionGuideParams{ID: f.profile.ID, CompressionGuide: &guide}); err != nil {
		t.Fatalf("UpdateProfileCompressionGuide: %v", err)
	}

	user, asst := covSeedExchange(t, q, f, "hello", "hi there")
	if _, err := q.UpdateContextCurrentLeaf(bg, store.UpdateContextCurrentLeafParams{ID: f.contextID, CurrentLeafMessageID: &asst.ID}); err != nil {
		t.Fatalf("UpdateContextCurrentLeaf: %v", err)
	}

	oldID, _ := uuid.NewV7()
	old, err := q.CreateContext(bg, store.CreateContextParams{
		ID: oldID, ConversationID: f.conv.ID, ContextActivationTime: time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateContext: %v", err)
	}
	oldUserID, _ := uuid.NewV7()
	if _, err := q.CreateMessage(bg, store.CreateMessageParams{ID: oldUserID, ContextID: old.ID, Role: "user", Content: "earlier"}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	sumID, _ := uuid.NewV7()
	summary, err := q.CreateMessage(bg, store.CreateMessageParams{
		ID: sumID, ContextID: old.ID, ParentID: &oldUserID, Role: roleCompressionSummary, Content: "They said hello.",
	})
	if err != nil {
		t.Fatalf("CreateMessage(summary): %v", err)
	}
	return covWorld{
		svc: svc, q: q, pool: pool, sup: sup, f: f, ctx: ctxAsUser(f.user),
		userMsg: user, asstMsg: asst, oldCtx: old, summary: summary,
	}
}

// covRPC is one mutating RPC aimed at the world's fixtures.
type covRPC struct {
	name string
	call func(w covWorld) error
	// refusesArchived / refusesStreaming: whether the handler is documented
	// to reject the call in that state.
	refusesArchived  bool
	refusesStreaming bool
}

func covMutations() []covRPC {
	title := "renamed"
	return []covRPC{
		{"UpdateConversation", func(w covWorld) error {
			_, err := w.svc.UpdateConversation(w.ctx, connect.NewRequest(&psmithv1.UpdateConversationRequest{Id: w.f.conv.ID.String(), Title: &title}))
			return err
		}, true, true},
		{"SetConversationPlugins", func(w covWorld) error {
			_, err := w.svc.SetConversationPlugins(w.ctx, connect.NewRequest(&psmithv1.SetConversationPluginsRequest{ConversationId: w.f.conv.ID.String()}))
			return err
		}, true, false},
		{"PinConversation", func(w covWorld) error {
			_, err := w.svc.PinConversation(w.ctx, connect.NewRequest(&psmithv1.PinConversationRequest{Id: w.f.conv.ID.String()}))
			return err
		}, true, false},
		{"UnpinConversation", func(w covWorld) error {
			_, err := w.svc.UnpinConversation(w.ctx, connect.NewRequest(&psmithv1.UnpinConversationRequest{Id: w.f.conv.ID.String()}))
			return err
		}, true, false},
		{"ArchiveConversation", func(w covWorld) error {
			_, err := w.svc.ArchiveConversation(w.ctx, connect.NewRequest(&psmithv1.ArchiveConversationRequest{Id: w.f.conv.ID.String()}))
			return err
		}, false, true},
		{"ActivateContext", func(w covWorld) error {
			_, err := w.svc.ActivateContext(w.ctx, connect.NewRequest(&psmithv1.ActivateContextRequest{ContextId: w.oldCtx.ID.String()}))
			return err
		}, true, true},
		{"SetCurrentLeaf", func(w covWorld) error {
			_, err := w.svc.SetCurrentLeaf(w.ctx, connect.NewRequest(&psmithv1.SetCurrentLeafRequest{ContextId: w.f.contextID.String(), MessageId: w.userMsg.ID.String()}))
			return err
		}, true, true},
		{"UpdateContext", func(w covWorld) error {
			_, err := w.svc.UpdateContext(w.ctx, connect.NewRequest(&psmithv1.UpdateContextRequest{ContextId: w.f.contextID.String(), Title: &title}))
			return err
		}, true, true},
		{"DeleteContext", func(w covWorld) error {
			_, err := w.svc.DeleteContext(w.ctx, connect.NewRequest(&psmithv1.DeleteContextRequest{ContextId: w.oldCtx.ID.String()}))
			return err
		}, true, true},
		{"EditMessage", func(w covWorld) error {
			_, err := w.svc.EditMessage(w.ctx, connect.NewRequest(&psmithv1.EditMessageRequest{Id: w.userMsg.ID.String(), Content: "edited"}))
			return err
		}, true, true},
		{"DeleteMessage(stitch)", func(w covWorld) error {
			_, err := w.svc.DeleteMessage(w.ctx, connect.NewRequest(&psmithv1.DeleteMessageRequest{Id: w.userMsg.ID.String()}))
			return err
		}, true, true},
		{"DeleteMessage(cascade)", func(w covWorld) error {
			_, err := w.svc.DeleteMessage(w.ctx, connect.NewRequest(&psmithv1.DeleteMessageRequest{Id: w.userMsg.ID.String(), Cascade: true}))
			return err
		}, true, true},
		{"PromoteCompactionToNewContext", func(w covWorld) error {
			_, err := w.svc.PromoteCompactionToNewContext(w.ctx, connect.NewRequest(&psmithv1.PromoteCompactionToNewContextRequest{MessageId: w.summary.ID.String()}))
			return err
		}, true, true},
		{"CreateContextManual", func(w covWorld) error {
			_, err := w.svc.CreateContextManual(w.ctx, connect.NewRequest(&psmithv1.CreateContextManualRequest{
				ConversationId: w.f.conv.ID.String(), InitialUserMessage: "fresh start", Mode: psmithv1.CompressionMode_COMPRESSION_MODE_APPEND,
			}))
			return err
		}, true, true},
		{"SendMessage", func(w covWorld) error { return w.send("another") }, true, true},
		{"Compact", func(w covWorld) error { return w.compact() }, true, true},
	}
}

func (w covWorld) send(content string) error {
	pid, mid := w.f.provider.ID.String(), w.f.modelID
	_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{
		ConversationId: w.f.conv.ID.String(), Content: content, ProviderId: &pid, ModelId: &mid,
	}))
	return err
}

func (w covWorld) compact() error {
	pid, mid := w.f.provider.ID.String(), w.f.modelID
	_, err := w.svc.Compact(w.ctx, connect.NewRequest(&psmithv1.CompactRequest{
		ConversationId: w.f.conv.ID.String(), CompressionProviderId: &pid, CompressionModelId: &mid,
	}))
	return err
}

// covSnapshot is a cheap fingerprint of everything the mutations could touch.
func (w covWorld) snapshot(t *testing.T) string {
	t.Helper()
	bg := context.Background()
	var msgs, ctxs, plugins int
	var title *string
	var pinned bool
	var leaf *uuid.UUID
	var content string
	row := w.pool.QueryRow(bg, `
		SELECT (SELECT count(*) FROM messages m JOIN contexts c ON c.id = m.context_id WHERE c.conversation_id = $1),
		       (SELECT count(*) FROM contexts WHERE conversation_id = $1),
		       (SELECT count(*) FROM conversation_plugins WHERE conversation_id = $1),
		       (SELECT title FROM conversations WHERE id = $1),
		       (SELECT pinned_at IS NOT NULL FROM conversations WHERE id = $1),
		       (SELECT current_leaf_message_id FROM contexts WHERE id = $2),
		       (SELECT content FROM messages WHERE id = $3)`,
		w.f.conv.ID, w.f.contextID, w.userMsg.ID)
	if err := row.Scan(&msgs, &ctxs, &plugins, &title, &pinned, &leaf, &content); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return fmt.Sprintf("msgs=%d ctxs=%d plugins=%d title=%s pinned=%v leaf=%v content=%q", msgs, ctxs, plugins, covStr(title), pinned, leaf, content)
}

func TestArchivedConversation_RefusesEveryMutation(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	if _, err := w.svc.ArchiveConversation(w.ctx, connect.NewRequest(&psmithv1.ArchiveConversationRequest{Id: w.f.conv.ID.String()})); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	before := w.snapshot(t)

	for _, rpc := range covMutations() {
		if !rpc.refusesArchived {
			continue
		}
		err := rpc.call(w)
		if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "archived") {
			t.Errorf("%s on an archived conversation: err = %v, want FailedPrecondition naming the archive", rpc.name, err)
		}
	}
	if after := w.snapshot(t); after != before {
		t.Errorf("refused mutations changed state:\nbefore %s\nafter  %s", before, after)
	}

	// Reads stay open, and so do the two ways out of the archive.
	if _, err := w.svc.GetConversation(w.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: w.f.conv.ID.String()})); err != nil {
		t.Errorf("GetConversation on archived: %v", err)
	}
	list, err := w.svc.ListMessages(w.ctx, connect.NewRequest(&psmithv1.ListMessagesRequest{ContextId: w.f.contextID.String()}))
	if err != nil {
		t.Errorf("ListMessages on archived: %v", err)
	} else if len(list.Msg.Messages) != 3 {
		t.Errorf("ListMessages on archived returned %d messages, want 3", len(list.Msg.Messages))
	}
	if _, err := w.svc.UnarchiveConversation(w.ctx, connect.NewRequest(&psmithv1.UnarchiveConversationRequest{Id: w.f.conv.ID.String()})); err != nil {
		t.Fatalf("UnarchiveConversation: %v", err)
	}
	if _, err := w.svc.PinConversation(w.ctx, connect.NewRequest(&psmithv1.PinConversationRequest{Id: w.f.conv.ID.String()})); err != nil {
		t.Errorf("pin after unarchive: %v", err)
	}
	if got := w.snapshot(t); !strings.Contains(got, "pinned=true") {
		t.Errorf("pin did not land after unarchive: %s", got)
	}
	if _, err := w.svc.UnpinConversation(w.ctx, connect.NewRequest(&psmithv1.UnpinConversationRequest{Id: w.f.conv.ID.String()})); err != nil {
		t.Errorf("unpin: %v", err)
	}
	if got := w.snapshot(t); !strings.Contains(got, "pinned=false") {
		t.Errorf("unpin did not land: %s", got)
	}
}

func (w covWorld) startRunningStream(t *testing.T) uuid.UUID {
	t.Helper()
	runID, _ := uuid.NewV7()
	if _, err := w.q.CreateStreamRun(context.Background(), store.CreateStreamRunParams{
		ID: runID, ConversationID: w.f.conv.ID, ContextID: w.f.contextID, ParentMessageID: &w.userMsg.ID,
		ProviderID: &w.f.provider.ID, ModelID: w.f.modelID, Status: "running", Purpose: "assistant_response",
	}); err != nil {
		t.Fatalf("CreateStreamRun: %v", err)
	}
	return runID
}

func TestRunningStream_RefusesEveryGuardedMutation(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	w.startRunningStream(t)
	before := w.snapshot(t)

	for _, rpc := range covMutations() {
		err := rpc.call(w)
		if !rpc.refusesStreaming {
			continue
		}
		if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "stream in flight") {
			t.Errorf("%s mid-stream: err = %v, want FailedPrecondition", rpc.name, err)
		}
	}
	// The unguarded ones (plugins, pin, unpin) ran; none of them touches
	// messages, contexts, the title, or the leaf.
	after := w.snapshot(t)
	if strings.Replace(after, "pinned=true", "pinned=false", 1) != before {
		t.Errorf("guarded mutations changed state:\nbefore %s\nafter  %s", before, after)
	}

	_, err := w.svc.DeleteConversation(w.ctx, connect.NewRequest(&psmithv1.DeleteConversationRequest{Id: w.f.conv.ID.String()}))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if _, err := w.q.GetConversationByID(context.Background(), w.f.conv.ID); err != nil {
		t.Errorf("conversation should survive a refused delete: %v", err)
	}
}

func TestEveryConversationRPC_HidesOtherUsersRows(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	other := mustCreateUser(t, w.q, "cov-intruder")
	intruder := w
	intruder.ctx = ctxAs(other)
	before := w.snapshot(t)

	for _, rpc := range covMutations() {
		if err := rpc.call(intruder); connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("%s as another user: err = %v, want NotFound", rpc.name, err)
		}
	}
	reads := map[string]func() error{
		"GetConversation": func() error {
			_, err := w.svc.GetConversation(intruder.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: w.f.conv.ID.String()}))
			return err
		},
		"DeleteConversation": func() error {
			_, err := w.svc.DeleteConversation(intruder.ctx, connect.NewRequest(&psmithv1.DeleteConversationRequest{Id: w.f.conv.ID.String()}))
			return err
		},
		"UnarchiveConversation": func() error {
			_, err := w.svc.UnarchiveConversation(intruder.ctx, connect.NewRequest(&psmithv1.UnarchiveConversationRequest{Id: w.f.conv.ID.String()}))
			return err
		},
		"ListContexts": func() error {
			_, err := w.svc.ListContexts(intruder.ctx, connect.NewRequest(&psmithv1.ListContextsRequest{ConversationId: w.f.conv.ID.String()}))
			return err
		},
		"ListMessages": func() error {
			_, err := w.svc.ListMessages(intruder.ctx, connect.NewRequest(&psmithv1.ListMessagesRequest{ContextId: w.f.contextID.String()}))
			return err
		},
		"GetMessage": func() error {
			_, err := w.svc.GetMessage(intruder.ctx, connect.NewRequest(&psmithv1.GetMessageRequest{Id: w.userMsg.ID.String()}))
			return err
		},
	}
	for name, call := range reads {
		if err := call(); connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("%s as another user: err = %v, want NotFound", name, err)
		}
	}
	if after := w.snapshot(t); after != before {
		t.Errorf("another user's calls changed state:\nbefore %s\nafter  %s", before, after)
	}
}

func TestEveryConversationRPC_RejectsMalformedIDs(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	bad := "not-a-uuid"
	calls := map[string]func() error{
		"GetConversation": func() error {
			_, err := w.svc.GetConversation(w.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: bad}))
			return err
		},
		"UpdateConversation": func() error {
			_, err := w.svc.UpdateConversation(w.ctx, connect.NewRequest(&psmithv1.UpdateConversationRequest{Id: bad}))
			return err
		},
		"DeleteConversation": func() error {
			_, err := w.svc.DeleteConversation(w.ctx, connect.NewRequest(&psmithv1.DeleteConversationRequest{Id: bad}))
			return err
		},
		"ArchiveConversation": func() error {
			_, err := w.svc.ArchiveConversation(w.ctx, connect.NewRequest(&psmithv1.ArchiveConversationRequest{Id: bad}))
			return err
		},
		"UnarchiveConversation": func() error {
			_, err := w.svc.UnarchiveConversation(w.ctx, connect.NewRequest(&psmithv1.UnarchiveConversationRequest{Id: bad}))
			return err
		},
		"PinConversation": func() error {
			_, err := w.svc.PinConversation(w.ctx, connect.NewRequest(&psmithv1.PinConversationRequest{Id: bad}))
			return err
		},
		"CreateConversation": func() error {
			_, err := w.svc.CreateConversation(w.ctx, connect.NewRequest(&psmithv1.CreateConversationRequest{ProfileId: bad}))
			return err
		},
		"ListConversations(profile filter)": func() error {
			_, err := w.svc.ListConversations(w.ctx, connect.NewRequest(&psmithv1.ListConversationsRequest{ProfileId: &bad}))
			return err
		},
		"ListContexts": func() error {
			_, err := w.svc.ListContexts(w.ctx, connect.NewRequest(&psmithv1.ListContextsRequest{ConversationId: bad}))
			return err
		},
		"ActivateContext": func() error {
			_, err := w.svc.ActivateContext(w.ctx, connect.NewRequest(&psmithv1.ActivateContextRequest{ContextId: bad}))
			return err
		},
		"SetCurrentLeaf(context)": func() error {
			_, err := w.svc.SetCurrentLeaf(w.ctx, connect.NewRequest(&psmithv1.SetCurrentLeafRequest{ContextId: bad}))
			return err
		},
		"SetCurrentLeaf(message)": func() error {
			_, err := w.svc.SetCurrentLeaf(w.ctx, connect.NewRequest(&psmithv1.SetCurrentLeafRequest{ContextId: w.f.contextID.String(), MessageId: bad}))
			return err
		},
		"UpdateContext": func() error {
			_, err := w.svc.UpdateContext(w.ctx, connect.NewRequest(&psmithv1.UpdateContextRequest{ContextId: bad}))
			return err
		},
		"DeleteContext": func() error {
			_, err := w.svc.DeleteContext(w.ctx, connect.NewRequest(&psmithv1.DeleteContextRequest{ContextId: bad}))
			return err
		},
		"ListMessages(context)": func() error {
			_, err := w.svc.ListMessages(w.ctx, connect.NewRequest(&psmithv1.ListMessagesRequest{ContextId: bad}))
			return err
		},
		"ListMessages(leaf)": func() error {
			_, err := w.svc.ListMessages(w.ctx, connect.NewRequest(&psmithv1.ListMessagesRequest{ContextId: w.f.contextID.String(), LeafMessageId: &bad}))
			return err
		},
		"GetMessage": func() error {
			_, err := w.svc.GetMessage(w.ctx, connect.NewRequest(&psmithv1.GetMessageRequest{Id: bad}))
			return err
		},
		"EditMessage": func() error {
			_, err := w.svc.EditMessage(w.ctx, connect.NewRequest(&psmithv1.EditMessageRequest{Id: bad}))
			return err
		},
		"DeleteMessage": func() error {
			_, err := w.svc.DeleteMessage(w.ctx, connect.NewRequest(&psmithv1.DeleteMessageRequest{Id: bad}))
			return err
		},
		"PromoteCompactionToNewContext": func() error {
			_, err := w.svc.PromoteCompactionToNewContext(w.ctx, connect.NewRequest(&psmithv1.PromoteCompactionToNewContextRequest{MessageId: bad}))
			return err
		},
		"CreateContextManual": func() error {
			_, err := w.svc.CreateContextManual(w.ctx, connect.NewRequest(&psmithv1.CreateContextManualRequest{ConversationId: bad}))
			return err
		},
		"SendMessage(conversation)": func() error {
			_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{ConversationId: bad, Content: "x"}))
			return err
		},
		"SendMessage(parent)": func() error {
			_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{ConversationId: w.f.conv.ID.String(), Content: "x", ParentMessageId: &bad}))
			return err
		},
		"SendMessage(provider)": func() error {
			mid := "m"
			_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{ConversationId: w.f.conv.ID.String(), Content: "x", ProviderId: &bad, ModelId: &mid}))
			return err
		},
		"SendMessage(regenerate parent)": func() error {
			_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{ConversationId: w.f.conv.ID.String(), Regenerate: true, ParentMessageId: &bad}))
			return err
		},
		"Compact": func() error {
			_, err := w.svc.Compact(w.ctx, connect.NewRequest(&psmithv1.CompactRequest{ConversationId: bad}))
			return err
		},
	}
	for name, call := range calls {
		if err := call(); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s with a malformed id: err = %v, want InvalidArgument", name, err)
		}
	}
}
