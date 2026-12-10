package conversations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/langfuse"
	"github.com/jdpedrie/psmith/server/modelmeta/modelmetatest"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/storage"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
	"github.com/jdpedrie/psmith/server/testutil"
)

// The plugin and driver registries are process-global and reject duplicates,
// so one type of each is registered for the whole package and a test selects
// its own behaviour through the config blob's "key".
const (
	covToolPluginName = "cov_tools"
	covDriverType     = "cov-scripted-e2e"
)

var (
	covPluginBehaviours sync.Map // key → *covToolPlugin
	covDriverScripts    sync.Map // key → *covScriptedDriver
)

func covKeyFromConfig(cfg json.RawMessage) string {
	var p struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(cfg, &p)
	return p.Key
}

func init() {
	pluginapi.Register(covToolPluginName, func(cfg json.RawMessage) (pluginapi.Plugin, error) {
		if v, ok := covPluginBehaviours.Load(covKeyFromConfig(cfg)); ok {
			return v.(*covToolPlugin), nil
		}
		// Describe builds with a nil config; that instance only has to
		// report that the type provides tools.
		return &covToolPlugin{name: covToolPluginName, tools: []string{"cov_echo"}}, nil
	})
	providers.Register(covDriverType, func(_ providers.Deps, cfg json.RawMessage) (providers.Provider, error) {
		if v, ok := covDriverScripts.Load(covKeyFromConfig(cfg)); ok {
			return v.(*covScriptedDriver), nil
		}
		return nil, errors.New("cov driver: no script registered for this config")
	})
}

// covToolFixture is a conversation whose profile carries the cov tool plugin
// and whose provider is the scripted driver, on a model that can call tools.
type covToolFixture struct {
	sendFixture
	svc    *Service
	q      *store.Queries
	sup    *stream.Supervisor
	plugin *covToolPlugin
	driver *covScriptedDriver
	store  storage.Storage
}

func covKeyConfig(t *testing.T) []byte {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"key": t.Name(), "api_key": "sk-cov", "base_url": "https://cov.test"})
	return raw
}

func newCovToolFixture(t *testing.T, rounds [][]providers.Chunk, exec func(context.Context, string, json.RawMessage) (pluginapi.ToolResult, error)) covToolFixture {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	sup := stream.New(q, slog.Default())
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatalf("storage.NewFS: %v", err)
	}
	svc := NewService(q, pool, modelmetatest.Offline(), sup, crypto.Nop{}, fs, slog.Default())

	drv := &covScriptedDriver{rounds: rounds}
	pl := &covToolPlugin{name: covToolPluginName, tools: []string{"cov_echo"}, exec: exec}
	covDriverScripts.Store(t.Name(), drv)
	covPluginBehaviours.Store(t.Name(), pl)
	t.Cleanup(func() {
		covDriverScripts.Delete(t.Name())
		covPluginBehaviours.Delete(t.Name())
	})

	f := seedSendable(t, q, registerFakeDriver(t, "cov-unused", nil, nil))
	ctx := context.Background()
	prid, _ := uuid.NewV7()
	prov, err := q.CreateUserModelProvider(ctx, store.CreateUserModelProviderParams{
		ID: prid, UserID: f.user.ID, Type: covDriverType, Label: "Cov Provider", ConfigEncrypted: covKeyConfig(t),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	in, out := 2.0, 8.0
	if _, err := q.UpsertUserModel(ctx, store.UpsertUserModelParams{
		UserModelProviderID:   prov.ID,
		ModelID:               "cov-model",
		DisplayName:           "Cov Model",
		InputPricePerMillion:  &in,
		OutputPricePerMillion: &out,
		Capabilities:          []byte(`{"Streaming":true,"ToolUse":true}`),
		MetadataSource:        "manual",
		MetadataSnapshotAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
	f.provider = prov
	f.modelID = "cov-model"
	insertProfilePlugin(t, q, f.profile.ID, 0, covToolPluginName, string(covKeyConfig(t)), false)

	return covToolFixture{sendFixture: f, svc: svc, q: q, sup: sup, plugin: pl, driver: drv, store: fs}
}

func (f covToolFixture) send(t *testing.T, content string) (*psmithv1.SendMessageResponse, store.StreamRun) {
	t.Helper()
	pid := f.provider.ID.String()
	mid := f.modelID
	resp, err := f.svc.SendMessage(ctxAsUser(f.user), connect.NewRequest(&psmithv1.SendMessageRequest{
		ConversationId: f.conv.ID.String(),
		Content:        content,
		ProviderId:     &pid,
		ModelId:        &mid,
	}))
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	runID, _ := uuid.Parse(resp.Msg.StreamRun.Id)
	return resp.Msg, waitForTerminal(t, f.sup, runID)
}

// covLangfuseSink is a fake Langfuse ingestion endpoint that records every
// event posted to it.
type covLangfuseSink struct {
	mu     sync.Mutex
	events []covLangfuseEvent
	auth   []string
	srv    *httptest.Server
}

type covLangfuseEvent struct {
	Type string         `json:"type"`
	Body map[string]any `json:"body"`
}

func newCovLangfuseSink(t *testing.T) *covLangfuseSink {
	t.Helper()
	s := &covLangfuseSink{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var env struct {
			Batch []covLangfuseEvent `json:"batch"`
		}
		_ = json.Unmarshal(raw, &env)
		user, _, _ := r.BasicAuth()
		s.mu.Lock()
		s.events = append(s.events, env.Batch...)
		s.auth = append(s.auth, user)
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// attach installs an emitter on svc that posts to the sink on behalf of
// userID, and returns a flush that drains the emitter's queue.
func (s *covLangfuseSink) attach(t *testing.T, svc *Service, userID uuid.UUID) (flush func()) {
	t.Helper()
	em := langfuse.NewEmitter(slog.Default(), langfuse.EmitterConfig{FlushInterval: time.Hour})
	em.SetUserConfig(userID.String(), langfuse.Config{
		Host: s.srv.URL, PublicKey: "pk-cov", SecretKey: "sk-cov", Enabled: true,
	})
	svc.SetLangfuseEmitter(em)
	var once sync.Once
	flush = func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			em.Stop(ctx)
		})
	}
	t.Cleanup(flush)
	return flush
}

func (s *covLangfuseSink) ofType(typ string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, e := range s.events {
		if e.Type == typ {
			out = append(out, e.Body)
		}
	}
	return out
}

// covCompactJSON strips the whitespace JSONB adds on the way back out.
func covCompactJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		t.Fatalf("compact %q: %v", raw, err)
	}
	return buf.String()
}

func TestSendMessage_ToolLoop_EndToEnd(t *testing.T) {
	t.Parallel()

	type toolCtx struct {
		leaf     uuid.UUID
		resolved host.ResolvedModel
		resErr   error
		caller   host.CallerInfo
	}
	var seen toolCtx
	var fx covToolFixture
	cost := 0.04
	rounds := [][]providers.Chunk{
		append(append([]providers.Chunk{textChunk("Checking. ")}, covToolCall("toolu_1", "cov_echo", `{"say":"hi"}`)...), doneChunk()),
		{textChunk("The tool said hi."), doneChunk()},
	}
	fx = newCovToolFixture(t, rounds, func(ctx context.Context, _ string, input json.RawMessage) (pluginapi.ToolResult, error) {
		seen.caller = host.CallerInfoFrom(ctx)
		if st := host.PluginStateStoreFrom(ctx); st != nil {
			seen.leaf = st.Leaf()
		}
		if r := host.ProviderResolverFrom(ctx); r != nil {
			seen.resolved, seen.resErr = r.ResolveModel(ctx, fx.provider.ID.String(), "cov-model")
		}
		return pluginapi.ToolResult{
			Output: json.RawMessage(`{"echo":"hi"}`),
			Attachments: []pluginapi.ToolAttachment{
				{Kind: "image", MimeType: "image/png", Data: []byte("fake-png-bytes"), Filename: "shot.png"},
				// Incomplete attachments are skipped, not persisted as empty rows.
				{Kind: "image", MimeType: "image/png"},
			},
			CostUSD: &cost,
		}, nil
	})
	sink := newCovLangfuseSink(t)
	flush := sink.attach(t, fx.svc, fx.user.ID)

	resp, final := fx.send(t, "please echo")
	if final.Status != "completed" {
		t.Fatalf("status=%q err=%s", final.Status, final.ErrorPayload)
	}
	asst, err := fx.q.GetMessageByID(context.Background(), *final.ResultMessageID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if asst.Content != "Checking. The tool said hi." {
		t.Errorf("assistant content = %q", asst.Content)
	}
	if got := numericToFloat64Ptr(asst.ToolCostUsd); got == nil || *got != 0.04 {
		t.Errorf("tool_cost_usd = %v, want 0.04", got)
	}

	// The persisted message reports the call to clients.
	got, err := fx.svc.GetMessage(ctxAsUser(fx.user), connect.NewRequest(&psmithv1.GetMessageRequest{Id: asst.ID.String()}))
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	calls := got.Msg.Message.ToolCalls
	if len(calls) != 1 || calls[0].Id != "toolu_1" || calls[0].Name != "cov_echo" ||
		covCompactJSON(t, calls[0].Input) != `{"say":"hi"}` || covCompactJSON(t, calls[0].Output) != `{"echo":"hi"}` || calls[0].Error != nil {
		t.Errorf("tool calls on the message = %+v", calls)
	}

	// The driver was offered the plugin's tool, and the second round carried
	// the result back.
	reqs := fx.driver.requests()
	if len(reqs) != 2 {
		t.Fatalf("driver sends = %d, want 2", len(reqs))
	}
	if len(reqs[0].Tools) != 1 || reqs[0].Tools[0].Name != "cov_echo" {
		t.Errorf("tools on the wire = %+v", reqs[0].Tools)
	}
	last := reqs[1].Messages[len(reqs[1].Messages)-1]
	if len(last.ToolResults) != 1 || string(last.ToolResults[0].Output) != `{"echo":"hi"}` {
		t.Errorf("round 2 tool results = %+v", last.ToolResults)
	}
	if inv := fx.plugin.invocations(); len(inv) != 1 || inv[0].input != `{"say":"hi"}` {
		t.Errorf("plugin invocations = %+v", inv)
	}

	// What the tool could reach through its context.
	userMsgID, _ := uuid.Parse(resp.UserMessage.Id)
	if seen.leaf != userMsgID {
		t.Errorf("state store leaf = %v, want the just-sent user message %v", seen.leaf, userMsgID)
	}
	if seen.caller.UserID != fx.user.ID || seen.caller.ConversationID != fx.conv.ID || seen.caller.ActiveContextID != fx.contextID {
		t.Errorf("caller info = %+v", seen.caller)
	}
	if seen.resErr != nil {
		t.Fatalf("resolver: %v", seen.resErr)
	}
	want := host.ResolvedModel{
		ProviderType: covDriverType, ProviderID: fx.provider.ID.String(), ModelID: "cov-model",
		APIKey: "sk-cov", BaseURL: "https://cov.test",
		Pricing: host.ResolvedPricing{InputPerMillion: 2, OutputPerMillion: 8},
	}
	if seen.resolved != want {
		t.Errorf("resolved model\n got %+v\nwant %+v", seen.resolved, want)
	}

	// The attachment landed in storage and is bound to the assistant message.
	rows, err := fx.q.ListAttachmentsForMessage(context.Background(), asst.ID)
	if err != nil {
		t.Fatalf("ListAttachmentsForMessage: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("attachments = %d, want 1 (the incomplete one is skipped)", len(rows))
	}
	att := rows[0]
	if att.RoleHint != "tool_result" || att.Kind != "image" || att.MimeType != "image/png" ||
		att.SizeBytes != int64(len("fake-png-bytes")) || att.OriginalFilename == nil || *att.OriginalFilename != "shot.png" || att.Ordinal != 0 {
		t.Errorf("attachment row = %+v", att)
	}
	rc, err := fx.store.Get(context.Background(), fx.user.ID, att.Sha256)
	if err != nil {
		t.Fatalf("storage.Get: %v", err)
	}
	blob, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(blob) != "fake-png-bytes" {
		t.Errorf("stored blob = %q", blob)
	}

	// Langfuse: one trace, one generation, one span, all under the assistant id.
	flush()
	traces, gens, spans := sink.ofType("trace-create"), sink.ofType("generation-create"), sink.ofType("span-create")
	if len(traces) != 1 || len(gens) != 1 || len(spans) != 1 {
		t.Fatalf("langfuse events: traces=%d gens=%d spans=%d", len(traces), len(gens), len(spans))
	}
	tr := traces[0]
	if tr["id"] != asst.ID.String() || tr["name"] != "please echo" || tr["input"] != "please echo" ||
		tr["output"] != "Checking. The tool said hi." || tr["sessionId"] != fx.conv.ID.String() || tr["userId"] != fx.user.ID.String() {
		t.Errorf("trace = %+v", tr)
	}
	tags, _ := tr["tags"].([]any)
	if len(tags) != 2 || tags[0] != "Cov Provider" || tags[1] != "cov-model" {
		t.Errorf("trace tags = %v", tags)
	}
	meta, _ := tr["metadata"].(map[string]any)
	if meta["context_id"] != fx.contextID.String() || meta["provider_label"] != "Cov Provider" ||
		meta["model_id"] != "cov-model" || meta["provider_id"] != fx.provider.ID.String() ||
		meta["profile_id"] != fx.profile.ID.String() || meta["assistant_msg_id"] != asst.ID.String() {
		t.Errorf("trace metadata = %+v", meta)
	}
	g := gens[0]
	if g["id"] != asst.ID.String()+":gen" || g["traceId"] != asst.ID.String() || g["name"] != "cov-model" || g["model"] != "cov-model" {
		t.Errorf("generation = %+v", g)
	}
	sp := spans[0]
	if sp["id"] != asst.ID.String()+":span:0" || sp["traceId"] != asst.ID.String() || sp["name"] != "cov_echo" || sp["level"] != "DEFAULT" {
		t.Errorf("span = %+v", sp)
	}
	if in, _ := sp["input"].(map[string]any); in["say"] != "hi" {
		t.Errorf("span input should be structured JSON, got %#v", sp["input"])
	}
	if out, _ := sp["output"].(map[string]any); out["echo"] != "hi" {
		t.Errorf("span output should be structured JSON, got %#v", sp["output"])
	}
}

func TestSendMessage_ToolLoop_ToolErrorStillCompletes(t *testing.T) {
	t.Parallel()

	rounds := [][]providers.Chunk{
		append(covToolCall("toolu_1", "cov_echo", `{"n":1}`), doneChunk()),
		{textChunk("That failed, sorry."), doneChunk()},
	}
	fx := newCovToolFixture(t, rounds, func(context.Context, string, json.RawMessage) (pluginapi.ToolResult, error) {
		return pluginapi.ToolResult{}, errors.New("backend unavailable")
	})
	sink := newCovLangfuseSink(t)
	flush := sink.attach(t, fx.svc, fx.user.ID)

	_, final := fx.send(t, "try it")
	if final.Status != "completed" {
		t.Fatalf("a tool error must not fail the run: status=%q err=%s", final.Status, final.ErrorPayload)
	}
	asst, err := fx.q.GetMessageByID(context.Background(), *final.ResultMessageID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if asst.Content != "That failed, sorry." {
		t.Errorf("assistant content = %q", asst.Content)
	}
	if asst.ToolCostUsd.Valid {
		t.Errorf("no tool reported a cost, tool_cost_usd should be NULL, got %+v", asst.ToolCostUsd)
	}
	got, err := fx.svc.GetMessage(ctxAsUser(fx.user), connect.NewRequest(&psmithv1.GetMessageRequest{Id: asst.ID.String()}))
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if calls := got.Msg.Message.ToolCalls; len(calls) != 1 || calls[0].Id != "toolu_1" || calls[0].GetError() != "backend unavailable" {
		t.Errorf("tool calls on the message = %+v", calls)
	}
	reqs := fx.driver.requests()
	if len(reqs) != 2 {
		t.Fatalf("driver sends = %d", len(reqs))
	}
	if tr := reqs[1].Messages[len(reqs[1].Messages)-1].ToolResults; len(tr) != 1 || tr[0].Error != "backend unavailable" {
		t.Errorf("model should be told about the failure: %+v", tr)
	}
	rows, _ := fx.q.ListAttachmentsForMessage(context.Background(), asst.ID)
	if len(rows) != 0 {
		t.Errorf("no attachments expected, got %d", len(rows))
	}

	flush()
	spans := sink.ofType("span-create")
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	if spans[0]["level"] != "ERROR" || spans[0]["statusMessage"] != "backend unavailable" {
		t.Errorf("error span = %+v", spans[0])
	}
	if in, _ := spans[0]["input"].(map[string]any); in["n"] != float64(1) {
		t.Errorf("a failed call still records what the model asked for, got %#v", spans[0]["input"])
	}
	if _, has := spans[0]["output"]; has {
		t.Errorf("failed span should have no output, got %#v", spans[0]["output"])
	}
}

func TestSendMessage_ToolLoop_RoundCapMaterializesError(t *testing.T) {
	t.Parallel()
	withFastSendRetry(t)

	rounds := [][]providers.Chunk{append(covToolCall("toolu_x", "cov_echo", `{}`), doneChunk())}
	fx := newCovToolFixture(t, rounds, nil)
	sink := newCovLangfuseSink(t)
	flush := sink.attach(t, fx.svc, fx.user.ID)

	_, final := fx.send(t, "loop forever")
	if final.Status == "completed" {
		t.Fatalf("a capped tool loop must not complete cleanly")
	}
	if !strings.Contains(string(final.ErrorPayload), "tool loop exceeded 8 rounds") {
		t.Errorf("error payload = %s", final.ErrorPayload)
	}
	if n := len(fx.plugin.invocations()); n != maxToolRounds {
		t.Errorf("tool ran %d times, want %d", n, maxToolRounds)
	}
	// Errored runs emit nothing to Langfuse.
	flush()
	if n := len(sink.ofType("trace-create")) + len(sink.ofType("span-create")); n != 0 {
		t.Errorf("errored run emitted %d langfuse events", n)
	}
}

func TestSendMessage_ToolPluginOnModelWithoutToolUse(t *testing.T) {
	t.Parallel()

	fx := newCovToolFixture(t, [][]providers.Chunk{{doneChunk()}}, nil)
	if _, err := fx.q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID: fx.provider.ID,
		ModelID:             "cov-model",
		DisplayName:         "Cov Model",
		Capabilities:        []byte(`{"Streaming":true}`),
		MetadataSource:      "manual",
		MetadataSnapshotAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
	pid, mid := fx.provider.ID.String(), fx.modelID
	_, err := fx.svc.SendMessage(ctxAsUser(fx.user), connect.NewRequest(&psmithv1.SendMessageRequest{
		ConversationId: fx.conv.ID.String(), Content: "hi", ProviderId: &pid, ModelId: &mid,
	}))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if len(fx.driver.requests()) != 0 {
		t.Errorf("driver must not be called when the capability gate refuses")
	}
	msgs, _ := fx.q.ListMessagesByContext(context.Background(), store.ListMessagesByContextParams{ContextID: fx.contextID, RowLimit: 10})
	for _, m := range msgs {
		if m.Role == "user" {
			t.Errorf("refused send must not persist a user message")
		}
	}
}
