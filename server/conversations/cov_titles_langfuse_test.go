package conversations

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
)

// covTitleFixture is a conversation with one user → assistant exchange and a
// profile whose title model is the fixture's fake driver.
type covTitleFixture struct {
	sendFixture
	svc       *Service
	q         *store.Queries
	userMsg   store.Message
	asstMsg   store.Message
	driver    string
	profileNm string
}

func covSeedExchange(t *testing.T, q *store.Queries, f sendFixture, userText, asstText string) (store.Message, store.Message) {
	t.Helper()
	ctx := context.Background()
	uid, _ := uuid.NewV7()
	user, err := q.CreateMessage(ctx, store.CreateMessageParams{
		ID: uid, ContextID: f.contextID, ParentID: &f.systemMsgID, Role: "user", Content: userText,
	})
	if err != nil {
		t.Fatalf("CreateMessage(user): %v", err)
	}
	aid, _ := uuid.NewV7()
	mid := f.modelID
	asst, err := q.CreateMessage(ctx, store.CreateMessageParams{
		ID: aid, ContextID: f.contextID, ParentID: &user.ID, Role: "assistant", Content: asstText,
		ProviderID: &f.provider.ID, ModelID: &mid,
	})
	if err != nil {
		t.Fatalf("CreateMessage(assistant): %v", err)
	}
	return user, asst
}

func newCovTitleFixture(t *testing.T, titleChunks []providers.Chunk, sendErr error, configure bool) covTitleFixture {
	t.Helper()
	svc, q, _ := newFullSvc(t)
	driver := registerFakeDriver(t, "cov-title", titleChunks, sendErr)
	f := seedSendable(t, q, driver)
	if configure {
		guide := "Name this chat in three words."
		configureProfileTitle(t, q, f.profile.ID, f.provider.ID, f.modelID, &guide)
	}
	user, asst := covSeedExchange(t, q, f, "How do tides work?", "The moon pulls the ocean.")
	return covTitleFixture{sendFixture: f, svc: svc, q: q, userMsg: user, asstMsg: asst, driver: driver, profileNm: "test"}
}

func (f covTitleFixture) titles(t *testing.T) (conv, cx *string) {
	t.Helper()
	c, err := f.q.GetConversationByID(context.Background(), f.conv.ID)
	if err != nil {
		t.Fatalf("GetConversationByID: %v", err)
	}
	x, err := f.q.GetContextByID(context.Background(), f.contextID)
	if err != nil {
		t.Fatalf("GetContextByID: %v", err)
	}
	return c.Title, x.Title
}

func (f covTitleFixture) generate(t *testing.T) string {
	t.Helper()
	resp, err := f.svc.GenerateConversationTitle(ctxAsUser(f.user), connect.NewRequest(&psmithv1.GenerateConversationTitleRequest{
		Id: f.conv.ID.String(),
	}))
	if err != nil {
		t.Fatalf("GenerateConversationTitle: %v", err)
	}
	return resp.Msg.Title
}

func (f covTitleFixture) derived() string {
	return derivedTitle(f.profileNm, f.conv.CreatedAt)
}

func covStr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// --- GenerateConversationTitle ---

func TestGenerateConversationTitle_UsesTheConfiguredModel(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk(`  "Lunar   Tide`), textChunk(` Mechanics"  `), doneChunk()}, nil, true)
	sink := newCovLangfuseSink(t)
	flush := sink.attach(t, f.svc, f.user.ID)

	got := f.generate(t)
	if got != "Lunar Tide Mechanics" {
		t.Errorf("title = %q, want the sanitized model output", got)
	}
	conv, cx := f.titles(t)
	if covStr(conv) != "Lunar Tide Mechanics" || covStr(cx) != "Lunar Tide Mechanics" {
		t.Errorf("persisted titles conv=%q ctx=%q", covStr(conv), covStr(cx))
	}

	req := fetchDriver(t, f.driver).lastRequest
	if req == nil || len(req.Messages) != 2 {
		t.Fatalf("title request = %+v", req)
	}
	if req.Messages[0].Role != "system" || req.Messages[0].Content != "Name this chat in three words." {
		t.Errorf("the profile's guide should be the system message, got %+v", req.Messages[0])
	}
	if want := "[user]: How do tides work?\n\n[assistant]: The moon pulls the ocean."; req.Messages[1].Content != want {
		t.Errorf("transcript = %q, want %q", req.Messages[1].Content, want)
	}
	if req.ModelID != f.modelID {
		t.Errorf("model = %q", req.ModelID)
	}

	flush()
	traces, gens := sink.ofType("trace-create"), sink.ofType("generation-create")
	if len(traces) != 1 || len(gens) != 1 {
		t.Fatalf("langfuse events traces=%d gens=%d", len(traces), len(gens))
	}
	tr := traces[0]
	if tr["id"] != f.asstMsg.ID.String()+":title" || tr["name"] != "title · Lunar Tide Mechanics" ||
		tr["output"] != "Lunar Tide Mechanics" || tr["sessionId"] != f.conv.ID.String() {
		t.Errorf("title trace = %+v", tr)
	}
	if tags, _ := tr["tags"].([]any); len(tags) != 1 || tags[0] != "title" {
		t.Errorf("title trace tags = %v", tr["tags"])
	}
	meta, _ := tr["metadata"].(map[string]any)
	if meta["trigger"] != "auto_title" || meta["model_id"] != f.modelID || meta["provider_id"] != f.provider.ID.String() {
		t.Errorf("title trace metadata = %+v", meta)
	}
	if gens[0]["id"] != f.asstMsg.ID.String()+":title:gen" || gens[0]["model"] != f.modelID {
		t.Errorf("title generation = %+v", gens[0])
	}
}

func TestGenerateConversationTitle_LeavesAnExistingContextTitleAlone(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk("Fresh Title"), doneChunk()}, nil, true)
	mine := "My own name"
	if err := f.q.UpdateContextTitle(context.Background(), store.UpdateContextTitleParams{ID: f.contextID, Title: &mine}); err != nil {
		t.Fatalf("UpdateContextTitle: %v", err)
	}
	if got := f.generate(t); got != "Fresh Title" {
		t.Errorf("title = %q", got)
	}
	conv, cx := f.titles(t)
	if covStr(conv) != "Fresh Title" || covStr(cx) != "My own name" {
		t.Errorf("conv=%q ctx=%q; the context title was already set and must survive", covStr(conv), covStr(cx))
	}
}

func TestGenerateConversationTitle_FallsBackToDerivedTitle(t *testing.T) {
	t.Parallel()

	errChunk := providers.Chunk{Type: providers.ChunkError, Payload: []byte(`{"message":"overloaded"}`)}
	cases := []struct {
		name      string
		chunks    []providers.Chunk
		sendErr   error
		configure bool
		prep      func(t *testing.T, f covTitleFixture)
		wantSends bool
	}{
		{name: "no title model on the profile", chunks: []providers.Chunk{textChunk("unused"), doneChunk()}},
		{name: "driver refuses the send", sendErr: errors.New("401"), configure: true, wantSends: true},
		{name: "model returns an error chunk", chunks: []providers.Chunk{textChunk("partial"), errChunk}, configure: true, wantSends: true},
		{name: "model returns only whitespace", chunks: []providers.Chunk{textChunk(`  ""  `), doneChunk()}, configure: true, wantSends: true},
		{
			name: "no assistant turn yet", chunks: []providers.Chunk{textChunk("unused"), doneChunk()}, configure: true,
			prep: func(t *testing.T, f covTitleFixture) {
				if err := f.q.DeleteMessageByID(context.Background(), f.asstMsg.ID); err != nil {
					t.Fatalf("DeleteMessageByID: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCovTitleFixture(t, tc.chunks, tc.sendErr, tc.configure)
			if tc.prep != nil {
				tc.prep(t, f)
			}
			sink := newCovLangfuseSink(t)
			flush := sink.attach(t, f.svc, f.user.ID)

			got := f.generate(t)
			if got != f.derived() {
				t.Errorf("title = %q, want derived fallback %q", got, f.derived())
			}
			conv, cx := f.titles(t)
			if covStr(conv) != f.derived() || covStr(cx) != f.derived() {
				t.Errorf("persisted conv=%q ctx=%q, want %q on both", covStr(conv), covStr(cx), f.derived())
			}
			_, built := driverByType.Load(f.driver)
			if built != tc.wantSends {
				t.Errorf("title driver built=%v, want %v", built, tc.wantSends)
			}
			flush()
			if n := len(sink.ofType("trace-create")); n != 0 {
				t.Errorf("a fallback is not a generation; %d traces emitted", n)
			}
		})
	}
}

func TestGenerateConversationTitle_Rejections(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, nil, nil, false)
	other := mustCreateUser(t, f.q, "cov-title-other")

	_, err := f.svc.GenerateConversationTitle(ctxAsUser(f.user), connect.NewRequest(&psmithv1.GenerateConversationTitleRequest{Id: "nope"}))
	assertCode(t, err, connect.CodeInvalidArgument)
	_, err = f.svc.GenerateConversationTitle(ctxAs(other), connect.NewRequest(&psmithv1.GenerateConversationTitleRequest{Id: f.conv.ID.String()}))
	assertCode(t, err, connect.CodeNotFound)
	if conv, _ := f.titles(t); conv != nil {
		t.Errorf("a refused call must not title the conversation, got %q", *conv)
	}
}

// --- MaybeGenerateTitle, driven synchronously ---

func (f covTitleFixture) maybe() {
	f.svc.MaybeGenerateTitle(context.Background(), stream.StartParams{
		ConversationID: f.conv.ID, ContextID: f.contextID, UserID: f.user.ID,
	}, f.asstMsg.ID)
}

func TestMaybeGenerateTitle_GeneratesAndEmitsTrace(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk("Ocean Tides"), doneChunk()}, nil, true)
	sink := newCovLangfuseSink(t)
	flush := sink.attach(t, f.svc, f.user.ID)

	f.maybe()
	conv, cx := f.titles(t)
	if covStr(conv) != "Ocean Tides" || covStr(cx) != "Ocean Tides" {
		t.Errorf("conv=%q ctx=%q", covStr(conv), covStr(cx))
	}
	flush()
	traces := sink.ofType("trace-create")
	if len(traces) != 1 || traces[0]["id"] != f.asstMsg.ID.String()+":title" {
		t.Errorf("title traces = %+v", traces)
	}
}

func TestMaybeGenerateTitle_FailuresWriteTheDerivedFallback(t *testing.T) {
	t.Parallel()
	errChunk := providers.Chunk{Type: providers.ChunkError, Payload: []byte(`{}`)}
	cases := []struct {
		name    string
		chunks  []providers.Chunk
		sendErr error
	}{
		{name: "send error", sendErr: errors.New("boom")},
		{name: "error chunk", chunks: []providers.Chunk{errChunk}},
		{name: "unusable output", chunks: []providers.Chunk{textChunk("   "), doneChunk()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCovTitleFixture(t, tc.chunks, tc.sendErr, true)
			f.maybe()
			conv, cx := f.titles(t)
			cxRow, _ := f.q.GetContextByID(context.Background(), f.contextID)
			if covStr(conv) != f.derived() {
				t.Errorf("conversation title = %q, want %q", covStr(conv), f.derived())
			}
			if want := derivedTitle(f.profileNm, cxRow.CreatedAt); covStr(cx) != want {
				t.Errorf("context title = %q, want %q", covStr(cx), want)
			}
		})
	}
}

func TestMaybeGenerateTitle_UnknownAssistantMessageFallsBack(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk("never used"), doneChunk()}, nil, true)
	f.svc.MaybeGenerateTitle(context.Background(), stream.StartParams{
		ConversationID: f.conv.ID, ContextID: f.contextID,
	}, uuid.New())
	conv, _ := f.titles(t)
	if covStr(conv) != f.derived() {
		t.Errorf("conversation title = %q, want fallback", covStr(conv))
	}
	if _, built := driverByType.Load(f.driver); built {
		t.Error("no model call should be made without an assistant message to title from")
	}
}

func TestMaybeGenerateTitle_EmptyTranscriptFallsBack(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	driver := registerFakeDriver(t, "cov-title", []providers.Chunk{textChunk("never used"), doneChunk()}, nil)
	f := seedSendable(t, q, driver)
	configureProfileTitle(t, q, f.profile.ID, f.provider.ID, f.modelID, nil)
	// An assistant row with no parent and no text: nothing to summarise.
	aid, _ := uuid.NewV7()
	if _, err := q.CreateMessage(context.Background(), store.CreateMessageParams{
		ID: aid, ContextID: f.contextID, Role: "assistant", Content: "",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	svc.MaybeGenerateTitle(context.Background(), stream.StartParams{ConversationID: f.conv.ID, ContextID: f.contextID}, aid)

	conv, err := q.GetConversationByID(context.Background(), f.conv.ID)
	if err != nil {
		t.Fatalf("GetConversationByID: %v", err)
	}
	if covStr(conv.Title) != derivedTitle("test", f.conv.CreatedAt) {
		t.Errorf("title = %q, want fallback", covStr(conv.Title))
	}
	if _, built := driverByType.Load(driver); built {
		t.Error("an empty transcript must not reach the model")
	}
}

func TestMaybeGenerateTitle_NothingToDo(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk("Should Not Appear"), doneChunk()}, nil, true)
	convTitle, ctxTitle := "Chosen by me", "Also mine"
	bg := context.Background()
	if err := f.q.UpdateConversationTitle(bg, store.UpdateConversationTitleParams{ID: f.conv.ID, Title: &convTitle}); err != nil {
		t.Fatalf("UpdateConversationTitle: %v", err)
	}
	if err := f.q.UpdateContextTitle(bg, store.UpdateContextTitleParams{ID: f.contextID, Title: &ctxTitle}); err != nil {
		t.Fatalf("UpdateContextTitle: %v", err)
	}
	f.maybe()
	conv, cx := f.titles(t)
	if covStr(conv) != "Chosen by me" || covStr(cx) != "Also mine" {
		t.Errorf("existing titles were overwritten: conv=%q ctx=%q", covStr(conv), covStr(cx))
	}
	if _, built := driverByType.Load(f.driver); built {
		t.Error("no model call when both titles already exist")
	}

	// Unknown conversation or context: logged and dropped, nothing written.
	f.svc.MaybeGenerateTitle(bg, stream.StartParams{ConversationID: uuid.New(), ContextID: f.contextID}, f.asstMsg.ID)
	f.svc.MaybeGenerateTitle(bg, stream.StartParams{ConversationID: f.conv.ID, ContextID: uuid.New()}, f.asstMsg.ID)
	conv, cx = f.titles(t)
	if covStr(conv) != "Chosen by me" || covStr(cx) != "Also mine" {
		t.Errorf("titles changed after lookups that should fail: conv=%q ctx=%q", covStr(conv), covStr(cx))
	}
}

func TestCallTitleModel_Preconditions(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	if _, err := svc.callTitleModel(context.Background(), uuid.New(), "m", "g", "t"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("unknown provider err = %v", err)
	}
	bare := NewService(q, nil, nil, nil, nil, nil, nil)
	if _, err := bare.callTitleModel(context.Background(), uuid.New(), "m", "g", "t"); err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Errorf("nil catalog err = %v", err)
	}
}

// --- Langfuse emit paths not reached through a send ---

func TestEmitLangfuseTurn_ParentlessAssistantAndSkips(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newFullSvcWithPool(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-lf", nil, nil))
	bg := context.Background()

	aid, _ := uuid.NewV7()
	if _, err := q.CreateMessage(bg, store.CreateMessageParams{
		ID: aid, ContextID: f.contextID, Role: "assistant", Content: "unprompted",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	if _, err := pool.Exec(bg, `UPDATE messages SET input_tokens = 7, output_tokens = 5, total_cost_usd = 0.5 WHERE id = $1`, aid); err != nil {
		t.Fatalf("set usage: %v", err)
	}
	failedID, _ := uuid.NewV7()
	if _, err := q.CreateMessage(bg, store.CreateMessageParams{
		ID: failedID, ContextID: f.contextID, Role: "assistant", Content: "",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	if _, err := pool.Exec(bg, `UPDATE messages SET error_payload = '{"message":"x"}' WHERE id = $1`, failedID); err != nil {
		t.Fatalf("set error payload: %v", err)
	}
	params := stream.StartParams{ConversationID: f.conv.ID, ContextID: f.contextID}

	// No emitter installed: a no-op, not a nil dereference.
	svc.EmitLangfuseTurn(bg, params, aid)

	sink := newCovLangfuseSink(t)
	flush := sink.attach(t, svc, f.user.ID)
	svc.EmitLangfuseTurn(bg, params, aid)
	// Each of these is dropped: errored row, unknown message, unknown conversation.
	svc.EmitLangfuseTurn(bg, params, failedID)
	svc.EmitLangfuseTurn(bg, params, uuid.New())
	svc.EmitLangfuseTurn(bg, stream.StartParams{ConversationID: uuid.New(), ContextID: f.contextID}, aid)
	svc.emitLangfuseAssistantTurn(bg, f.user.ID, f.conv.ID, f.contextID, uuid.Nil, uuid.Nil, nil)
	svc.emitLangfuseAssistantTurn(bg, f.user.ID, uuid.New(), f.contextID, uuid.Nil, aid, nil)
	flush()

	traces, gens := sink.ofType("trace-create"), sink.ofType("generation-create")
	if len(traces) != 1 || len(gens) != 1 {
		t.Fatalf("exactly the one good turn should be emitted: traces=%d gens=%d", len(traces), len(gens))
	}
	tr := traces[0]
	if tr["name"] != "(psmith turn)" || tr["output"] != "unprompted" {
		t.Errorf("trace = %+v", tr)
	}
	if _, has := tr["input"]; has && tr["input"] != "" {
		t.Errorf("a parentless turn has no input, got %#v", tr["input"])
	}
	if _, has := tr["tags"]; has {
		t.Errorf("no provider or model means no tags, got %v", tr["tags"])
	}
	g := gens[0]
	if g["name"] != "generation" {
		t.Errorf("generation name = %v, want the model-less default", g["name"])
	}
	usage, _ := g["usage"].(map[string]any)
	if usage["input"] != float64(7) || usage["output"] != float64(5) || usage["total"] != float64(12) || usage["totalCost"] != 0.5 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestEmitLangfuseCompressionTurn(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newFullSvcWithPool(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-lfc", nil, nil))
	bg := context.Background()

	sid, _ := uuid.NewV7()
	mid := f.modelID
	if _, err := q.CreateMessage(bg, store.CreateMessageParams{
		ID: sid, ContextID: f.contextID, Role: roleCompressionSummary,
		Content: "They discussed tides at length, and " + strings.Repeat("x", 80), ProviderID: &f.provider.ID, ModelID: &mid,
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	if _, err := pool.Exec(bg, `UPDATE messages SET output_tokens = 40 WHERE id = $1`, sid); err != nil {
		t.Fatalf("set usage: %v", err)
	}
	failedID, _ := uuid.NewV7()
	if _, err := q.CreateMessage(bg, store.CreateMessageParams{
		ID: failedID, ContextID: f.contextID, Role: roleCompressionSummary, Content: "",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	if _, err := pool.Exec(bg, `UPDATE messages SET error_payload = '{"message":"x"}' WHERE id = $1`, failedID); err != nil {
		t.Fatalf("set error payload: %v", err)
	}

	svc.emitLangfuseCompressionTurn(bg, f.user.ID, f.conv.ID, f.contextID, sid) // no emitter yet

	sink := newCovLangfuseSink(t)
	flush := sink.attach(t, svc, f.user.ID)
	svc.emitLangfuseCompressionTurn(bg, f.user.ID, f.conv.ID, f.contextID, sid)
	svc.emitLangfuseCompressionTurn(bg, f.user.ID, f.conv.ID, f.contextID, failedID)
	svc.emitLangfuseCompressionTurn(bg, f.user.ID, f.conv.ID, f.contextID, uuid.New())
	svc.emitLangfuseCompressionTurn(bg, f.user.ID, f.conv.ID, f.contextID, uuid.Nil)
	flush()

	traces, gens := sink.ofType("trace-create"), sink.ofType("generation-create")
	if len(traces) != 1 || len(gens) != 1 {
		t.Fatalf("traces=%d gens=%d, want one of each", len(traces), len(gens))
	}
	tr := traces[0]
	if tr["id"] != sid.String()+":compaction" || tr["sessionId"] != f.conv.ID.String() {
		t.Errorf("trace = %+v", tr)
	}
	name, _ := tr["name"].(string)
	if !strings.HasPrefix(name, "compression · They discussed tides") || !strings.HasSuffix(name, "…") {
		t.Errorf("trace name should be the truncated summary, got %q", name)
	}
	if tags, _ := tr["tags"].([]any); len(tags) != 1 || tags[0] != "compression" {
		t.Errorf("tags = %v", tr["tags"])
	}
	meta, _ := tr["metadata"].(map[string]any)
	if meta["compression_msg_id"] != sid.String() || meta["model_id"] != f.modelID ||
		meta["provider_id"] != f.provider.ID.String() || meta["context_id"] != f.contextID.String() {
		t.Errorf("metadata = %+v", meta)
	}
	g := gens[0]
	if g["name"] != "compression" || g["model"] != f.modelID {
		t.Errorf("generation = %+v", g)
	}
	usage, _ := g["usage"].(map[string]any)
	if _, has := usage["input"]; has {
		t.Errorf("unset input tokens should be omitted, got %v", usage["input"])
	}
	if usage["output"] != float64(40) || usage["total"] != float64(40) {
		t.Errorf("usage = %+v", usage)
	}
}

func TestLangfuseHelpers(t *testing.T) {
	t.Parallel()
	if got := truncateLangfuseName("abcdef", 3); got != "abc…" {
		t.Errorf("truncate = %q", got)
	}
	if got := truncateLangfuseName("abc", 3); got != "abc" {
		t.Errorf("exact fit should be untouched, got %q", got)
	}
	if got := truncateLangfuseName("abc", 0); got != "abc" {
		t.Errorf("a non-positive limit disables truncation, got %q", got)
	}
	if sumTotalTokens(nil, nil) != nil {
		t.Error("no usage at all should stay nil rather than become zero")
	}
	in, out := int32(3), int32(4)
	if got := sumTotalTokens(&in, nil); got == nil || *got != 3 {
		t.Errorf("input only = %v", got)
	}
	if got := sumTotalTokens(&in, &out); got == nil || *got != 7 {
		t.Errorf("sum = %v", got)
	}
	if int32PtrToInt(nil) != nil {
		t.Error("nil stays nil")
	}
	if got := int32PtrToInt(&out); got == nil || *got != 4 {
		t.Errorf("int32PtrToInt = %v", got)
	}
	if rawJSONOrString(nil) != nil {
		t.Error("empty bytes should be omitted")
	}
	if got, ok := rawJSONOrString([]byte(`{"a":1}`)).(map[string]any); !ok || got["a"] != float64(1) {
		t.Errorf("valid JSON should decode, got %#v", got)
	}
	if got := rawJSONOrString([]byte(`plain text`)); got != "plain text" {
		t.Errorf("invalid JSON should pass through as a string, got %#v", got)
	}
}

func TestOnAssistantPersisted_TitlesInTheBackground(t *testing.T) {
	t.Parallel()
	f := newCovTitleFixture(t, []providers.Chunk{textChunk("Background Title"), doneChunk()}, nil, true)
	f.svc.OnAssistantPersisted(context.Background(), stream.StartParams{
		ConversationID: f.conv.ID, ContextID: f.contextID,
	}, f.asstMsg.ID)
	if got := waitForTitlePopulated(t, f.q, f.conv.ID, 5*time.Second); got != "Background Title" {
		t.Errorf("title = %q", got)
	}
}
