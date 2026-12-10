package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/devicetools"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
)

// --- compaction continuation: the failure legs ---

func covUsage(in, out int, finish string) providers.Chunk {
	u := providers.Usage{InputTokens: &in, OutputTokens: &out}
	if finish != "" {
		u.FinishReason = &finish
	}
	raw, _ := json.Marshal(u)
	return providers.Chunk{Type: providers.ChunkUsage, Payload: raw}
}

func covText(chunks []providers.Chunk) string {
	var b strings.Builder
	for _, c := range covOfType(chunks, providers.ChunkText) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(c.Payload, &p)
		b.WriteString(p.Text)
	}
	return b.String()
}

func covLastUsage(t *testing.T, chunks []providers.Chunk) providers.Usage {
	t.Helper()
	us := covOfType(chunks, providers.ChunkUsage)
	if len(us) == 0 {
		t.Fatal("no usage chunk emitted")
	}
	var u providers.Usage
	if err := json.Unmarshal(us[len(us)-1].Payload, &u); err != nil {
		t.Fatalf("usage payload: %v", err)
	}
	return u
}

func TestContinuation_FirstSendErrorIsReturned(t *testing.T) {
	t.Parallel()
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{{}}, sendErr: map[int]error{0: errors.New("dns failure")}}
	_, err := continuationSendFunc(drv, providers.SendRequest{}, slog.Default())(context.Background())
	if err == nil || !strings.Contains(err.Error(), "dns failure") {
		t.Fatalf("err = %v, want the driver's error so the supervisor can retry", err)
	}
}

func TestContinuation_UpstreamErrorEndsTheStreamWithoutDone(t *testing.T) {
	t.Parallel()
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{{
		textChunk("Partial "),
		{Type: providers.ChunkError, Payload: []byte(`{"message":"overloaded"}`)},
		textChunk("never forwarded"),
		doneChunk(),
	}}}
	out, err := continuationSendFunc(drv, providers.SendRequest{}, slog.Default())(context.Background())
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	chunks := covDrain(t, out)
	if got := covTypes(chunks); !equalChunkTypes(got, []providers.ChunkType{providers.ChunkText, providers.ChunkError}) {
		t.Errorf("chunks = %v, want text then the error and nothing after", got)
	}
	if len(drv.requests()) != 1 {
		t.Errorf("an errored leg must not be continued, got %d sends", len(drv.requests()))
	}
}

func TestContinuation_UpstreamClosesWithoutDone(t *testing.T) {
	t.Parallel()
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{{textChunk("cut off"), covUsage(10, 3, "")}}}
	out, err := continuationSendFunc(drv, providers.SendRequest{}, slog.Default())(context.Background())
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	chunks := covDrain(t, out)
	// The usage the leg did report is passed on; a done the upstream never
	// sent is not invented.
	if got := covTypes(chunks); !equalChunkTypes(got, []providers.ChunkType{providers.ChunkText, providers.ChunkUsage}) {
		t.Errorf("chunks = %v", got)
	}
	if u := covLastUsage(t, chunks); u.InputTokens == nil || *u.InputTokens != 10 || *u.OutputTokens != 3 {
		t.Errorf("usage = %+v", u)
	}
}

func TestContinuation_FailedContinuationKeepsThePartialSummary(t *testing.T) {
	t.Parallel()
	drv := &covScriptedDriver{
		rounds:  [][]providers.Chunk{{textChunk("First half of the summary"), covUsage(100, 50, "max_tokens"), doneChunk()}},
		sendErr: map[int]error{1: errors.New("503")},
	}
	base := providers.SendRequest{Messages: []providers.WireMessage{{Role: "system", Content: "guide"}, {Role: "user", Content: "transcript"}}}
	out, err := continuationSendFunc(drv, base, slog.Default())(context.Background())
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	chunks := covDrain(t, out)
	if got := covText(chunks); got != "First half of the summary" {
		t.Errorf("text = %q", got)
	}
	if n := len(covOfType(chunks, providers.ChunkDone)); n != 1 {
		t.Errorf("done chunks = %d, want exactly 1 so the partial is still persisted", n)
	}
	if n := len(covOfType(chunks, providers.ChunkError)); n != 0 {
		t.Errorf("a failed continuation is not a failed compaction, got %d error chunks", n)
	}
	reqs := drv.requests()
	if len(reqs) != 2 {
		t.Fatalf("sends = %d", len(reqs))
	}
	cont := reqs[1].Messages
	if len(cont) != 4 || cont[2].Role != "assistant" || cont[2].Content != "First half of the summary" ||
		cont[3].Role != "user" || cont[3].Content != compressionContinuePrompt {
		t.Errorf("continuation request = %+v", cont)
	}
	if len(base.Messages) != 2 {
		t.Errorf("the base request must not be mutated, has %d messages", len(base.Messages))
	}
	if u := covLastUsage(t, chunks); u.FinishReason == nil || *u.FinishReason != "max_tokens" {
		t.Errorf("usage should still report the truncation, got %+v", u)
	}
}

func TestContinuation_StopsAtTheLegCapAndSumsUsage(t *testing.T) {
	t.Parallel()
	// Every leg reports a length stop. Text differs per leg only in that the
	// script repeats; what matters is the count of sends and the usage total.
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{
		{textChunk("a"), covUsage(100, 10, "length"), doneChunk()},
		{textChunk("b"), covUsage(110, 10, "length"), doneChunk()},
		{textChunk("c"), covUsage(120, 10, "max_output_tokens"), doneChunk()},
		{textChunk("d"), covUsage(130, 10, "MAX_TOKENS"), doneChunk()},
		{textChunk("never requested"), doneChunk()},
	}}
	out, err := continuationSendFunc(drv, providers.SendRequest{}, slog.Default())(context.Background())
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	chunks := covDrain(t, out)
	if n := len(drv.requests()); n != maxCompressionLegs {
		t.Errorf("sends = %d, want the cap %d", n, maxCompressionLegs)
	}
	if got := covText(chunks); got != "abcd" {
		t.Errorf("text = %q", got)
	}
	u := covLastUsage(t, chunks)
	if u.InputTokens == nil || *u.InputTokens != 460 || *u.OutputTokens != 40 {
		t.Errorf("usage should sum every leg's billing, got in=%v out=%v", u.InputTokens, u.OutputTokens)
	}
	if u.FinishReason == nil || *u.FinishReason != "MAX_TOKENS" {
		t.Errorf("finish reason should be the last leg's, got %v", u.FinishReason)
	}
	if n := len(covOfType(chunks, providers.ChunkDone)); n != 1 {
		t.Errorf("done chunks = %d", n)
	}
}

func TestContinuation_CancelledContextStopsForwarding(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	blocked := make(chan providers.Chunk)
	t.Cleanup(func() { close(blocked) })
	out, err := continuationSendFunc(covBlockingProvider{ch: blocked}, providers.SendRequest{}, nil)(ctx)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if chunks := covDrain(t, out); len(chunks) != 0 {
		t.Errorf("a cancelled run should emit nothing, got %v", covTypes(chunks))
	}
}

// covBlockingProvider hands back a channel that never yields, so the only
// way out of a leg is the context.
type covBlockingProvider struct {
	providers.StatelessProvider
	ch chan providers.Chunk
}

func (p covBlockingProvider) Send(context.Context, providers.SendRequest) (<-chan providers.Chunk, error) {
	return p.ch, nil
}

func TestLengthCapped(t *testing.T) {
	t.Parallel()
	for _, r := range []string{"max_tokens", "length", "max_output_tokens", "MAX_TOKENS", "Length"} {
		if !lengthCapped(r) {
			t.Errorf("%q is a length stop", r)
		}
	}
	for _, r := range []string{"", "stop", "end_turn", "tool_use", "SAFETY"} {
		if lengthCapped(r) {
			t.Errorf("%q is not a length stop", r)
		}
	}
}

// --- device tool audit listing ---

func TestListDeviceToolCalls_LimitsAndFilters(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	user, conv, _ := seedUserAndConversation(t, q)
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		svc.recordDeviceToolCompletion(devicetools.CompletionEvent{
			CallID: uuid.New(), ConversationID: conv.ID, ToolName: "calendar_list_events",
			Input: json.RawMessage(`{}`), Output: json.RawMessage(`{}`), Status: "ok",
			InvokedAt: now.Add(-time.Duration(i) * time.Minute), CompletedAt: now,
		})
	}
	h := svc.DeviceToolsService()
	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: user.ID, Username: user.Username})

	list := func(req *psmithv1.ListDeviceToolCallsRequest) (int, error) {
		resp, err := h.ListDeviceToolCalls(ctx, connect.NewRequest(req))
		if err != nil {
			return 0, err
		}
		return len(resp.Msg.Calls), nil
	}
	two, huge, zero := int32(2), int32(100000), int32(0)
	if n, err := list(&psmithv1.ListDeviceToolCallsRequest{Limit: &two}); err != nil || n != 2 {
		t.Errorf("limit 2: %d rows, err %v", n, err)
	}
	if n, err := list(&psmithv1.ListDeviceToolCallsRequest{Limit: &huge}); err != nil || n != 3 {
		t.Errorf("oversized limit: %d rows, err %v", n, err)
	}
	if n, err := list(&psmithv1.ListDeviceToolCallsRequest{Limit: &zero}); err != nil || n != 3 {
		t.Errorf("zero limit falls back to the default: %d rows, err %v", n, err)
	}
	convStr := conv.ID.String()
	if n, err := list(&psmithv1.ListDeviceToolCallsRequest{ConversationId: &convStr, Limit: &two}); err != nil || n != 2 {
		t.Errorf("by conversation: %d rows, err %v", n, err)
	}
	bad := "nope"
	_, err := list(&psmithv1.ListDeviceToolCallsRequest{ConversationId: &bad})
	assertCode(t, err, connect.CodeInvalidArgument)

	_, err = h.ListDeviceToolCalls(context.Background(), connect.NewRequest(&psmithv1.ListDeviceToolCallsRequest{}))
	assertCode(t, err, connect.CodeUnauthenticated)
}

// --- plugin panel actions ---

func TestInvokePluginAction_Rejections(t *testing.T) {
	t.Parallel()
	svc, q, ctx, convID := panelFixture(t, "cov-panel")
	other := mustCreateUser(t, q, "cov-panel-other")

	invoke := func(c context.Context, conv, plugin, action string) error {
		_, err := svc.InvokePluginAction(c, connect.NewRequest(&psmithv1.InvokePluginActionRequest{
			ConversationId: conv, PluginName: plugin, Action: action, Params: map[string]string{"id": "runbook"},
		}))
		return err
	}
	assertCode(t, invoke(ctx, convID.String(), "context_packs", ""), connect.CodeInvalidArgument)
	assertCode(t, invoke(ctx, "nope", "context_packs", "arm"), connect.CodeInvalidArgument)
	assertCode(t, invoke(ctxAs(other), convID.String(), "context_packs", "arm"), connect.CodeNotFound)
	// A plugin that is not on the conversation cannot be driven.
	assertCode(t, invoke(ctx, convID.String(), "lettered_choices", "arm"), connect.CodeInvalidArgument)
}

// covActionPlugin handles actions but has no panel, like a plugin whose
// buttons live in message fragments.
type covActionPlugin struct {
	mu   sync.Mutex
	got  []string
	leaf uuid.UUID
}

func (*covActionPlugin) Name() string        { return "cov_actions" }
func (*covActionPlugin) DisplayName() string { return "Cov actions" }
func (*covActionPlugin) Description() string { return "" }
func (p *covActionPlugin) HandleAction(ctx context.Context, action string, params map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, action+":"+params["id"])
	if st := host.PluginStateStoreFrom(ctx); st != nil {
		p.leaf = st.Leaf()
	}
	return nil
}

var covActionInstances sync.Map // key → *covActionPlugin

func init() {
	pluginapi.Register("cov_actions", func(cfg json.RawMessage) (pluginapi.Plugin, error) {
		if p, ok := covActionInstances.Load(covKeyFromConfig(cfg)); ok {
			return p.(*covActionPlugin), nil
		}
		return &covActionPlugin{}, nil
	})
}

func TestInvokePluginAction_PanelLessPluginGetsTheBranchLeaf(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	pl := &covActionPlugin{}
	covActionInstances.Store(t.Name(), pl)
	t.Cleanup(func() { covActionInstances.Delete(t.Name()) })
	cfg, _ := json.Marshal(map[string]string{"key": t.Name()})
	insertProfilePlugin(t, w.q, w.f.profile.ID, 0, "cov_actions", string(cfg), false)

	resp, err := w.svc.InvokePluginAction(w.ctx, connect.NewRequest(&psmithv1.InvokePluginActionRequest{
		ConversationId: w.f.conv.ID.String(), PluginName: "cov_actions", Action: "poke", Params: map[string]string{"id": "42"},
	}))
	if err != nil {
		t.Fatalf("InvokePluginAction: %v", err)
	}
	if len(resp.Msg.Fragments) != 0 {
		t.Errorf("a plugin with no panel has nothing to re-render, got %d fragments", len(resp.Msg.Fragments))
	}
	if len(pl.got) != 1 || pl.got[0] != "poke:42" {
		t.Errorf("plugin received %v", pl.got)
	}
	if pl.leaf != w.asstMsg.ID {
		t.Errorf("state store anchored at %v, want the conversation's current leaf %v", pl.leaf, w.asstMsg.ID)
	}
}

// --- bookkeeping stamps are best-effort ---

// An edit or delete must land even when the stamps that follow it cannot be
// written: they only feed the cost forecast and the other clients' staleness
// check.
func TestEditAndDelete_SurviveFailedBookkeepingStamps(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"conversations", "contexts"} {
		t.Run(table+" stamp fails", func(t *testing.T) {
			t.Parallel()
			w := newCovWorld(t)
			w.failWrites(t, table)

			resp, err := w.svc.EditMessage(w.ctx, connect.NewRequest(&psmithv1.EditMessageRequest{Id: w.userMsg.ID.String(), Content: "edited"}))
			if err != nil {
				t.Fatalf("EditMessage: %v", err)
			}
			if resp.Msg.Message.Content != "edited" {
				t.Errorf("edit response content = %q", resp.Msg.Message.Content)
			}
			row, err := w.q.GetMessageByID(context.Background(), w.userMsg.ID)
			if err != nil || row.Content != "edited" {
				t.Errorf("stored content = %q, err %v", row.Content, err)
			}

			if table != "conversations" {
				// Deleting the context's current leaf nulls the cursor, which
				// is a contexts write in its own right and not a stamp.
				return
			}
			// Cascade removes the assistant reply; stitch then removes the
			// user message itself.
			if _, err := w.svc.DeleteMessage(w.ctx, connect.NewRequest(&psmithv1.DeleteMessageRequest{Id: w.asstMsg.ID.String(), Cascade: true})); err != nil {
				t.Fatalf("DeleteMessage(cascade): %v", err)
			}
			if _, err := w.svc.DeleteMessage(w.ctx, connect.NewRequest(&psmithv1.DeleteMessageRequest{Id: w.userMsg.ID.String()})); err != nil {
				t.Fatalf("DeleteMessage(stitch): %v", err)
			}
			for name, id := range map[string]uuid.UUID{"assistant": w.asstMsg.ID, "user": w.userMsg.ID} {
				if _, err := w.q.GetMessageByID(context.Background(), id); err == nil {
					t.Errorf("%s message should be gone", name)
				}
			}
		})
	}
}

func TestEditMessage_RoleChangeRules(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	edit := func(id uuid.UUID, role psmithv1.MessageRole) (*psmithv1.Message, error) {
		resp, err := w.svc.EditMessage(w.ctx, connect.NewRequest(&psmithv1.EditMessageRequest{Id: id.String(), Content: "same", Role: &role}))
		if err != nil {
			return nil, err
		}
		return resp.Msg.Message, nil
	}
	_, err := edit(w.userMsg.ID, psmithv1.MessageRole_MESSAGE_ROLE_UNSPECIFIED)
	assertCode(t, err, connect.CodeInvalidArgument)
	_, err = edit(w.userMsg.ID, psmithv1.MessageRole_MESSAGE_ROLE_SYSTEM)
	assertCode(t, err, connect.CodeInvalidArgument)
	_, err = edit(w.f.systemMsgID, psmithv1.MessageRole_MESSAGE_ROLE_USER)
	assertCode(t, err, connect.CodeInvalidArgument)
	row, _ := w.q.GetMessageByID(context.Background(), w.userMsg.ID)
	if row.Role != "user" || row.Content != "hello" {
		t.Errorf("refused edits changed the row: role=%s content=%q", row.Role, row.Content)
	}

	msg, err := edit(w.userMsg.ID, psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT)
	if err != nil {
		t.Fatalf("user → assistant: %v", err)
	}
	if msg.Role != psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT || msg.Content != "same" || msg.EditedAt == nil {
		t.Errorf("edited message = %+v", msg)
	}
	_, err = w.svc.EditMessage(w.ctx, connect.NewRequest(&psmithv1.EditMessageRequest{Id: uuid.NewString(), Content: "x"}))
	assertCode(t, err, connect.CodeNotFound)
	_, err = w.svc.DeleteMessage(w.ctx, connect.NewRequest(&psmithv1.DeleteMessageRequest{Id: uuid.NewString()}))
	assertCode(t, err, connect.CodeNotFound)
}

func TestPromoteCompaction_Rules(t *testing.T) {
	t.Parallel()
	w := newCovWorld(t)
	promote := func(id uuid.UUID) (*psmithv1.Context, error) {
		resp, err := w.svc.PromoteCompactionToNewContext(w.ctx, connect.NewRequest(&psmithv1.PromoteCompactionToNewContextRequest{MessageId: id.String()}))
		if err != nil {
			return nil, err
		}
		return resp.Msg.Context, nil
	}
	_, err := promote(uuid.New())
	assertCode(t, err, connect.CodeNotFound)
	_, err = promote(w.userMsg.ID)
	assertCode(t, err, connect.CodeInvalidArgument)

	cx, err := promote(w.summary.ID)
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if cx.GetParentContextId() != w.oldCtx.ID.String() {
		t.Errorf("new context parent = %q, want the summary's context", cx.GetParentContextId())
	}
	newID, _ := uuid.Parse(cx.Id)
	rows, err := w.q.ListMessagesByContext(context.Background(), store.ListMessagesByContextParams{ContextID: newID, RowLimit: 10})
	if err != nil {
		t.Fatalf("ListMessagesByContext: %v", err)
	}
	if len(rows) != 2 || rows[0].Role != "system" || rows[0].Content != "You are concise." ||
		rows[1].Role != "context" || rows[1].Content != "They said hello." || rows[1].ParentID == nil || *rows[1].ParentID != rows[0].ID {
		t.Errorf("seeded rows = %+v", rows)
	}
	// One summary starts one context.
	_, err = promote(w.summary.ID)
	assertCode(t, err, connect.CodeFailedPrecondition)
}

// --- title gating ---

func TestMaybeGenerateTitle_OnlyTheFirstAssistantTurnTriggersIt(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk("Should Not Appear"), doneChunk()}, nil, true)
	bg := context.Background()
	// The conversation carries the pre-seeded fallback; the context is untitled.
	preseed := f.derived()
	if err := f.q.UpdateConversationTitle(bg, store.UpdateConversationTitleParams{ID: f.conv.ID, Title: &preseed}); err != nil {
		t.Fatalf("UpdateConversationTitle: %v", err)
	}
	// A second assistant turn: this is no longer the first.
	second, _ := uuid.NewV7()
	if _, err := f.q.CreateMessage(bg, store.CreateMessageParams{
		ID: second, ContextID: f.contextID, ParentID: &f.asstMsg.ID, Role: "assistant", Content: "more",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	f.svc.MaybeGenerateTitle(bg, stream.StartParams{ConversationID: f.conv.ID, ContextID: f.contextID}, second)

	conv, cx := f.titles(t)
	if covStr(conv) != preseed || cx != nil {
		t.Errorf("a later turn must not retitle: conv=%q ctx=%q", covStr(conv), covStr(cx))
	}
	if _, built := driverByType.Load(f.driver); built {
		t.Error("no model call on a later turn")
	}
}

func TestMaybeGenerateTitle_UserTitleThatLooksDatedIsKept(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk("Generated"), doneChunk()}, nil, true)
	bg := context.Background()
	mine, ctxTitle := "Trip notes (2024-05-01)", "kept"
	if err := f.q.UpdateConversationTitle(bg, store.UpdateConversationTitleParams{ID: f.conv.ID, Title: &mine}); err != nil {
		t.Fatalf("UpdateConversationTitle: %v", err)
	}
	if err := f.q.UpdateContextTitle(bg, store.UpdateContextTitleParams{ID: f.contextID, Title: &ctxTitle}); err != nil {
		t.Fatalf("UpdateContextTitle: %v", err)
	}
	f.maybe()
	conv, cx := f.titles(t)
	if covStr(conv) != mine || covStr(cx) != "kept" {
		t.Errorf("a user title ending in a date is not our fallback: conv=%q ctx=%q", covStr(conv), covStr(cx))
	}
	if _, built := driverByType.Load(f.driver); built {
		t.Error("no model call when nothing needs a title")
	}
}
