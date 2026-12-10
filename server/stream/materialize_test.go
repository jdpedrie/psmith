package stream

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

// stubProvider is the least a driver has to be for materialization: a type
// name and a thinking renderer.
type stubProvider struct{}

func (stubProvider) Type() string   { return "stub-driver" }
func (stubProvider) Stateful() bool { return false }
func (stubProvider) DiscoverModels(context.Context) ([]providers.Model, error) {
	return nil, nil
}
func (stubProvider) RenderThinkingToText(thinking json.RawMessage) string {
	var blocks []thinkingBlock
	_ = json.Unmarshal(thinking, &blocks)
	if len(blocks) == 0 {
		return ""
	}
	return "rendered: " + blocks[0].Text
}

// unrenderableProvider has nothing to say about thinking as plain text.
type unrenderableProvider struct{ stubProvider }

func (unrenderableProvider) RenderThinkingToText(json.RawMessage) string { return "" }

// shoutPlugin upper-cases assistant content before it is stored and records
// every lifecycle notification it receives.
type shoutPlugin struct {
	persisted chan pluginapi.PersistedMessage
}

func newShoutPlugin() *shoutPlugin {
	return &shoutPlugin{persisted: make(chan pluginapi.PersistedMessage, 4)}
}

func (*shoutPlugin) Name() string        { return "shout" }
func (*shoutPlugin) DisplayName() string { return "Shout" }
func (*shoutPlugin) Description() string { return "upper-cases replies" }
func (*shoutPlugin) TransformAssistantContent(content string) string {
	return strings.ToUpper(content)
}
func (p *shoutPlugin) OnMessagePersisted(_ context.Context, m pluginapi.PersistedMessage) {
	p.persisted <- m
}

type errorRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (r *errorRecorder) Error(msg string, _ ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, msg)
}

func (r *errorRecorder) logged() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.msgs...)
}

func usageChunk(t *testing.T, u providers.Usage) providers.Chunk {
	t.Helper()
	pl, err := json.Marshal(u)
	if err != nil {
		t.Fatalf("marshal usage: %v", err)
	}
	return providers.Chunk{Type: providers.ChunkUsage, Payload: pl}
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }

// priceModel gives the fixture's provider a priced "gpt-test" row.
func (f *fixture) priceModel(t *testing.T, in, out float64, tiers []byte) {
	t.Helper()
	if _, err := f.q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID:   f.prov.ID,
		ModelID:               "gpt-test",
		DisplayName:           "Test",
		InputPricePerMillion:  &in,
		OutputPricePerMillion: &out,
		PricingTiers:          tiers,
		MetadataSource:        "manual",
		MetadataSnapshotAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
}

type costEvent struct {
	amount    float64
	messageID *uuid.UUID
	modelID   string
}

func (f *fixture) costEvents(t *testing.T) []costEvent {
	t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT amount_usd::float8, message_id, model_id FROM cost_events WHERE provider_id = $1 ORDER BY id`, f.prov.ID)
	if err != nil {
		t.Fatalf("query cost_events: %v", err)
	}
	defer rows.Close()
	var out []costEvent
	for rows.Next() {
		var e costEvent
		if err := rows.Scan(&e.amount, &e.messageID, &e.modelID); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, e)
	}
	return out
}

func (f *fixture) finishedMessage(t *testing.T, runID uuid.UUID) (store.StreamRun, store.Message) {
	t.Helper()
	waitGone(t, f, runID)
	r, err := f.sup.Get(context.Background(), runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if r.ResultMessageID == nil {
		t.Fatalf("run %s (%s) has no result message", runID, r.Status)
	}
	msg, err := f.q.GetMessageByID(context.Background(), *r.ResultMessageID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	return r, msg
}

func strOr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// One clean assistant turn exercising every column the supervisor derives
// from the chunk stream and the run's parameters.
func TestMaterializeAssistant_StampsDerivedColumns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.priceModel(t, 2.0, 10.0, nil)
	plugin := newShoutPlugin()

	src := newFakeSource(32)
	p := f.startParams(src.recv(), PurposeAssistantResponse)
	p.Provider = stubProvider{}
	p.Persona = "Narrator"
	p.PersonaIndex = 2
	attached := false
	p.ExplicitCacheAttached = &attached
	p.Pipeline = pluginapi.Pipeline{plugin}
	toolSpend := 0.25
	p.ToolCostProvider = func() *float64 { return &toolSpend }
	perRun := make(chan uuid.UUID, 1)
	p.OnAssistantMaterialized = func(_ context.Context, id uuid.UUID) { perRun <- id }

	global := make(chan uuid.UUID, 1)
	f.sup.SetOnAssistantMaterialized(func(_ context.Context, sp StartParams, id uuid.UUID) {
		if sp.ConversationID == f.conv.ID {
			global <- id
		}
	})
	var mutated atomic.Int32
	f.sup.SetOnRunMaterialized(func(sp StartParams) {
		if sp.ContextID == f.ctx.ID {
			mutated.Add(1)
		}
	})

	runID, err := f.sup.Start(context.Background(), p)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	src.push(providers.Chunk{Type: providers.ChunkSessionHandle, Payload: []byte(`{"session_id":"sess-old"}`)})
	src.push(thinkingChunk("let me think"))
	src.push(textChunk("draft that gets thrown away"))
	src.push(providers.Chunk{Type: providers.ChunkContentReset, Payload: []byte(`{}`)})
	src.push(textChunk("final "))
	src.push(textChunk("answer"))
	src.push(toolChunk(providers.ChunkToolUseStart, `{"id":"t1","name":"lookup"}`))
	src.push(toolChunk(providers.ChunkToolUseEnd, `{}`))
	src.push(toolChunk(providers.ChunkToolResult, `{"tool_use_id":"t1","output":"ok"}`))
	// A handle with no session id doesn't displace the one already seen.
	src.push(providers.Chunk{Type: providers.ChunkSessionHandle, Payload: []byte(`{"session_id":""}`)})
	src.push(providers.Chunk{Type: providers.ChunkSessionHandle, Payload: []byte(`{"session_id":"sess-new"}`)})
	finish := "end_turn"
	src.push(usageChunk(t, providers.Usage{
		InputTokens:  intPtr(1_000_000),
		OutputTokens: intPtr(100_000),
		ProviderRaw:  json.RawMessage(`{"vendor":"raw"}`),
		FinishReason: &finish,
	}))
	src.close()

	r, msg := f.finishedMessage(t, runID)
	if r.Status != statusCompleted {
		t.Fatalf("status = %q", r.Status)
	}
	if msg.Content != "FINAL ANSWER" {
		t.Errorf("content = %q, want the post-reset text after the plugin transform", msg.Content)
	}
	if strOr(msg.Persona) != "Narrator" || msg.PersonaIndex == nil || *msg.PersonaIndex != 2 {
		t.Errorf("persona = %s / %v", strOr(msg.Persona), msg.PersonaIndex)
	}
	if strOr(msg.HarnessHandle) != "sess-new" {
		t.Errorf("harness handle = %s, want the last non-empty one", strOr(msg.HarnessHandle))
	}
	if strOr(msg.ThinkingProviderType) != "stub-driver" {
		t.Errorf("thinking provider type = %s", strOr(msg.ThinkingProviderType))
	}
	if strOr(msg.ThinkingRenderedText) != "rendered: let me think" {
		t.Errorf("thinking rendered text = %s", strOr(msg.ThinkingRenderedText))
	}
	if msg.ThinkingDurationMs == nil {
		t.Error("thinking duration not recorded")
	}
	if strOr(msg.FinishReason) != "end_turn" {
		t.Errorf("finish reason = %s", strOr(msg.FinishReason))
	}
	if msg.ExplicitCacheAttached == nil || *msg.ExplicitCacheAttached {
		t.Errorf("explicit_cache_attached = %v, want false", msg.ExplicitCacheAttached)
	}
	if string(msg.ProviderUsageRaw) == "" || !strings.Contains(string(msg.ProviderUsageRaw), "vendor") {
		t.Errorf("provider usage raw = %s", msg.ProviderUsageRaw)
	}
	var calls []toolCallEntry
	if err := json.Unmarshal(msg.ToolCalls, &calls); err != nil || len(calls) != 1 || calls[0].Name != "lookup" || string(calls[0].Output) != `"ok"` {
		t.Errorf("tool calls = %s (%v)", msg.ToolCalls, err)
	}

	// 1M input at $2/M + 100k output at $10/M + $0.25 of tool spend.
	for name, tc := range map[string]struct {
		got  pgtype.Numeric
		want float64
	}{
		"input":  {msg.InputCostUsd, 2.0},
		"output": {msg.OutputCostUsd, 1.0},
		"tool":   {msg.ToolCostUsd, 0.25},
		"total":  {msg.TotalCostUsd, 3.25},
	} {
		if got := numericFloat(t, tc.got); !almost(got, tc.want) {
			t.Errorf("%s cost = %v, want %v", name, got, tc.want)
		}
	}
	if msg.CacheReadCostUsd.Valid || msg.CacheWriteCostUsd.Valid {
		t.Error("cache costs set with no cache tokens reported")
	}
	events := f.costEvents(t)
	if len(events) != 1 || !almost(events[0].amount, 3.25) || events[0].messageID == nil || *events[0].messageID != msg.ID || events[0].modelID != "gpt-test" {
		t.Errorf("cost events = %+v, want one of 3.25 for the new message", events)
	}

	cctx, err := f.q.GetContextByID(context.Background(), f.ctx.ID)
	if err != nil {
		t.Fatalf("GetContextByID: %v", err)
	}
	if cctx.CurrentLeafMessageID == nil || *cctx.CurrentLeafMessageID != msg.ID {
		t.Errorf("current leaf = %v, want the new assistant message", cctx.CurrentLeafMessageID)
	}

	for name, ch := range map[string]chan uuid.UUID{"per-run hook": perRun, "supervisor hook": global} {
		select {
		case id := <-ch:
			if id != msg.ID {
				t.Errorf("%s got %s, want %s", name, id, msg.ID)
			}
		case <-time.After(settle):
			t.Errorf("%s never fired", name)
		}
	}
	if got := mutated.Load(); got != 1 {
		t.Errorf("run-materialized hook fired %d times, want 1", got)
	}
	select {
	case m := <-plugin.persisted:
		want := pluginapi.PersistedMessage{
			ID: msg.ID.String(), ContextID: f.ctx.ID.String(), Role: "assistant",
			Content: "FINAL ANSWER", ProviderID: f.prov.ID.String(), ModelID: "gpt-test",
		}
		if m != want {
			t.Errorf("lifecycle hook got %+v, want %+v", m, want)
		}
	case <-time.After(settle):
		t.Error("plugin lifecycle hook never fired")
	}
}

// An errored turn is still a row and still a conversation mutation, but the
// hooks that act on a finished reply stay quiet.
func TestMaterializeAssistant_ErroredTurnSkipsReplyHooks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	plugin := newShoutPlugin()

	src := newFakeSource(8)
	p := f.startParams(src.recv(), PurposeAssistantResponse)
	p.Pipeline = pluginapi.Pipeline{plugin}
	var perRun, global, mutated atomic.Int32
	p.OnAssistantMaterialized = func(context.Context, uuid.UUID) { perRun.Add(1) }
	f.sup.SetOnAssistantMaterialized(func(context.Context, StartParams, uuid.UUID) { global.Add(1) })
	f.sup.SetOnRunMaterialized(func(StartParams) { mutated.Add(1) })

	runID, err := f.sup.Start(context.Background(), p)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	src.push(textChunk("half"))
	src.push(providers.Chunk{Type: providers.ChunkError, Payload: []byte(`{"message":"overloaded"}`)})
	src.push(providers.Chunk{Type: providers.ChunkError, Payload: []byte(`{"message":"second error"}`)})
	src.close()

	r, msg := f.finishedMessage(t, runID)
	if r.Status != statusErrored {
		t.Fatalf("status = %q", r.Status)
	}
	var payload chunkErrorPayload
	if err := json.Unmarshal(msg.ErrorPayload, &payload); err != nil {
		t.Fatalf("error payload %s: %v", msg.ErrorPayload, err)
	}
	if payload.Message != "overloaded" {
		t.Errorf("error message = %q, want the first error", payload.Message)
	}
	if msg.Content != "HALF" {
		t.Errorf("content = %q", msg.Content)
	}
	if msg.Persona != nil || msg.PersonaIndex != nil || msg.HarnessHandle != nil || msg.ToolCalls != nil {
		t.Errorf("unset attribution leaked onto the row: %+v", msg)
	}
	if mutated.Load() != 1 {
		t.Errorf("run-materialized hook fired %d times, want 1", mutated.Load())
	}
	if perRun.Load() != 0 || global.Load() != 0 {
		t.Errorf("reply hooks fired on an errored turn: per-run=%d supervisor=%d", perRun.Load(), global.Load())
	}
	select {
	case m := <-plugin.persisted:
		t.Errorf("plugin lifecycle hook fired on an errored turn: %+v", m)
	default:
	}
	if events := f.costEvents(t); len(events) != 0 {
		t.Errorf("cost events for a turn with no usage: %+v", events)
	}
}

func TestMaterializeAssistant_ThinkingWithoutRenderedText(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	src := newFakeSource(4)
	p := f.startParams(src.recv(), PurposeAssistantResponse)
	p.Provider = unrenderableProvider{}
	runID, err := f.sup.Start(context.Background(), p)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	src.push(thinkingChunk("hmm"))
	src.close()

	_, msg := f.finishedMessage(t, runID)
	if strOr(msg.ThinkingProviderType) != "stub-driver" {
		t.Errorf("thinking provider type = %s", strOr(msg.ThinkingProviderType))
	}
	if msg.ThinkingRenderedText != nil {
		t.Errorf("rendered text = %q, want NULL when the driver renders nothing", *msg.ThinkingRenderedText)
	}
	var blocks []thinkingBlock
	if err := json.Unmarshal(msg.Thinking, &blocks); err != nil || len(blocks) != 1 || blocks[0].Text != "hmm" {
		t.Errorf("thinking = %s (%v)", msg.Thinking, err)
	}
}

func TestMaterializeCompression_CleanRunFiresHooksAndLedger(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.priceModel(t, 1.0, 4.0, nil)
	plugin := newShoutPlugin()

	src := newFakeSource(8)
	p := f.startParams(src.recv(), PurposeCompression)
	p.Pipeline = pluginapi.Pipeline{plugin}
	summarised := make(chan uuid.UUID, 1)
	p.OnCompressionMaterialized = func(_ context.Context, id uuid.UUID) { summarised <- id }
	var mutated atomic.Int32
	f.sup.SetOnRunMaterialized(func(StartParams) { mutated.Add(1) })

	runID, err := f.sup.Start(context.Background(), p)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	src.push(textChunk("the story so far"))
	finish := "max_tokens"
	src.push(usageChunk(t, providers.Usage{InputTokens: intPtr(500_000), OutputTokens: intPtr(250_000), FinishReason: &finish}))
	src.close()

	r, msg := f.finishedMessage(t, runID)
	if r.Status != statusCompleted || r.ResultContextID != nil {
		t.Fatalf("run = %q, result context %v", r.Status, r.ResultContextID)
	}
	if msg.Role != "compression_summary" || msg.Content != "the story so far" {
		t.Errorf("summary = %s %q; the content transformer applies to replies only", msg.Role, msg.Content)
	}
	if strOr(msg.FinishReason) != "max_tokens" {
		t.Errorf("finish reason = %s, want the upstream's so a capped summary is diagnosable", strOr(msg.FinishReason))
	}
	// 500k at $1/M + 250k at $4/M.
	if got := numericFloat(t, msg.TotalCostUsd); !almost(got, 1.5) {
		t.Errorf("total cost = %v, want 1.5", got)
	}
	if events := f.costEvents(t); len(events) != 1 || !almost(events[0].amount, 1.5) || events[0].messageID == nil || *events[0].messageID != msg.ID {
		t.Errorf("cost events = %+v", events)
	}
	cctx, err := f.q.GetContextByID(context.Background(), f.ctx.ID)
	if err != nil {
		t.Fatalf("GetContextByID: %v", err)
	}
	if cctx.CurrentLeafMessageID == nil || *cctx.CurrentLeafMessageID != msg.ID {
		t.Errorf("current leaf = %v, want the summary", cctx.CurrentLeafMessageID)
	}
	select {
	case id := <-summarised:
		if id != msg.ID {
			t.Errorf("compression hook got %s, want %s", id, msg.ID)
		}
	case <-time.After(settle):
		t.Error("compression hook never fired")
	}
	if mutated.Load() != 1 {
		t.Errorf("run-materialized hook fired %d times", mutated.Load())
	}
	select {
	case m := <-plugin.persisted:
		if m.Role != "compression_summary" || m.ID != msg.ID.String() || m.Content != "the story so far" {
			t.Errorf("lifecycle hook got %+v", m)
		}
	case <-time.After(settle):
		t.Error("plugin lifecycle hook never fired")
	}
}

func TestMaterializeCompression_ErroredRunSkipsHooks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	plugin := newShoutPlugin()
	src := newFakeSource(8)
	p := f.startParams(src.recv(), PurposeCompression)
	p.Pipeline = pluginapi.Pipeline{plugin}
	var summarised atomic.Int32
	p.OnCompressionMaterialized = func(context.Context, uuid.UUID) { summarised.Add(1) }

	runID, err := f.sup.Start(context.Background(), p)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	src.push(providers.Chunk{Type: providers.ChunkError, Payload: []byte(`"summariser fell over"`)})
	src.close()

	r, msg := f.finishedMessage(t, runID)
	if r.Status != statusErrored {
		t.Fatalf("status = %q", r.Status)
	}
	if !strings.Contains(string(msg.ErrorPayload), "summariser fell over") {
		t.Errorf("error payload = %s", msg.ErrorPayload)
	}
	if summarised.Load() != 0 {
		t.Error("compression hook fired on an errored run")
	}
	select {
	case m := <-plugin.persisted:
		t.Errorf("plugin lifecycle hook fired on an errored run: %+v", m)
	default:
	}
}

// Deleting the conversation mid-stream removes everything the run would write
// to. The run must still end: subscribers get a terminal built from what the
// supervisor knows, and the live state is released.
func TestRun_ConversationDeletedMidStream(t *testing.T) {
	t.Parallel()
	for _, purpose := range []StreamPurpose{PurposeAssistantResponse, PurposeCompression} {
		t.Run(string(purpose), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			var mutated atomic.Int32
			f.sup.SetOnRunMaterialized(func(StartParams) { mutated.Add(1) })

			src := newFakeSource(8)
			runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), purpose))
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			rs := liveState(t, f, runID)
			sub, err := f.sup.Subscribe(context.Background(), runID, 0)
			if err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			waitSubscribers(t, rs, 1)
			src.push(textChunk("before"))
			waitFanned(t, rs, 0)

			if _, err := f.pool.Exec(context.Background(), `DELETE FROM conversations WHERE id = $1`, f.conv.ID); err != nil {
				t.Fatalf("delete conversation: %v", err)
			}
			src.push(textChunk("after"))
			src.close()

			chunks, terminal := drainAll(t, sub, settle)
			if len(chunks) != 2 {
				t.Errorf("live subscriber got %d chunks, want both even though the second could not be persisted", len(chunks))
			}
			if terminal == nil {
				t.Fatal("no terminal event")
			}
			if terminal.ID != runID || terminal.Status != statusCompleted || terminal.ConversationID != f.conv.ID ||
				terminal.Purpose != string(purpose) || terminal.ResultMessageID != nil ||
				terminal.ProviderID == nil || *terminal.ProviderID != f.prov.ID || terminal.ModelID != "gpt-test" {
				t.Errorf("synthetic terminal = %+v", terminal)
			}
			waitGone(t, f, runID)
			if mutated.Load() != 0 {
				t.Error("run-materialized hook fired with nothing materialized")
			}
		})
	}
}

func TestBuildUsageParams(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tiers, _ := json.Marshal([]map[string]any{{
		"threshold_tokens":        1000,
		"output_per_million":      20.0,
		"cache_read_per_million":  2.0,
		"cache_write_per_million": 8.0,
	}})
	f.priceModel(t, 4.0, 10.0, tiers)
	bg := context.Background()

	t.Run("no usage, no tool cost: nothing to record", func(t *testing.T) {
		log := &errorRecorder{}
		got := buildUsageParams(bg, f.q, f.prov.ID, "gpt-test", nil, nil, log)
		if got.InputTokens != nil || got.TotalCostUsd.Valid || got.ToolCostUsd.Valid {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("tool cost alone becomes the total", func(t *testing.T) {
		got := buildUsageParams(bg, f.q, f.prov.ID, "gpt-test", nil, floatPtr(0.4), &errorRecorder{})
		if !almost(numericFloat(t, got.ToolCostUsd), 0.4) || !almost(numericFloat(t, got.TotalCostUsd), 0.4) {
			t.Errorf("tool = %v, total = %v", got.ToolCostUsd, got.TotalCostUsd)
		}
	})

	t.Run("unknown model: tokens recorded, token costs left null", func(t *testing.T) {
		log := &errorRecorder{}
		got := buildUsageParams(bg, f.q, f.prov.ID, "no-such-model", &providers.Usage{
			InputTokens: intPtr(10), ReasoningTokens: intPtr(3),
		}, floatPtr(0.1), log)
		if got.InputTokens == nil || *got.InputTokens != 10 || got.ReasoningTokens == nil || *got.ReasoningTokens != 3 {
			t.Errorf("tokens = %v / %v", got.InputTokens, got.ReasoningTokens)
		}
		if got.OutputTokens != nil {
			t.Errorf("output tokens = %v, want nil when the provider reported none", *got.OutputTokens)
		}
		if got.InputCostUsd.Valid {
			t.Error("input cost priced without a model row")
		}
		if !almost(numericFloat(t, got.TotalCostUsd), 0.1) {
			t.Errorf("total = %v, want the tool cost", got.TotalCostUsd)
		}
		if len(log.logged()) != 0 {
			t.Errorf("a missing model row is expected, not an error: %v", log.logged())
		}
	})

	t.Run("lookup failure is logged and tokens still recorded", func(t *testing.T) {
		log := &errorRecorder{}
		got := buildUsageParams(cancelledCtx(), f.q, f.prov.ID, "gpt-test", &providers.Usage{InputTokens: intPtr(10)}, nil, log)
		if got.InputTokens == nil || *got.InputTokens != 10 {
			t.Errorf("input tokens = %v", got.InputTokens)
		}
		if got.InputCostUsd.Valid || got.TotalCostUsd.Valid {
			t.Error("costs set despite the failed price lookup")
		}
		if l := log.logged(); len(l) != 1 || !strings.Contains(l[0], "fetch user_model failed") {
			t.Errorf("logged = %v", l)
		}
	})

	t.Run("tier overrides output and cache rates, inherits input", func(t *testing.T) {
		got := buildUsageParams(bg, f.q, f.prov.ID, "gpt-test", &providers.Usage{
			InputTokens:      intPtr(1_000_000),
			OutputTokens:     intPtr(1_000_000),
			CacheReadTokens:  intPtr(1_000_000),
			CacheWriteTokens: intPtr(1_000_000),
		}, floatPtr(1), &errorRecorder{})
		for name, tc := range map[string]struct {
			got  pgtype.Numeric
			want float64
		}{
			"input":       {got.InputCostUsd, 4},
			"output":      {got.OutputCostUsd, 20},
			"cache read":  {got.CacheReadCostUsd, 2},
			"cache write": {got.CacheWriteCostUsd, 8},
			"total":       {got.TotalCostUsd, 35},
		} {
			if v := numericFloat(t, tc.got); !almost(v, tc.want) {
				t.Errorf("%s = %v, want %v", name, v, tc.want)
			}
		}
	})

	t.Run("below the tier threshold the base columns apply", func(t *testing.T) {
		got := buildUsageParams(bg, f.q, f.prov.ID, "gpt-test", &providers.Usage{
			InputTokens: intPtr(500), OutputTokens: intPtr(1_000_000), CacheReadTokens: intPtr(100),
		}, nil, &errorRecorder{})
		if v := numericFloat(t, got.OutputCostUsd); !almost(v, 10) {
			t.Errorf("output = %v, want the base rate (10)", v)
		}
		if got.CacheReadCostUsd.Valid {
			t.Error("cache read priced with no base cache rate")
		}
	})
}

func TestCostHelpers(t *testing.T) {
	t.Parallel()
	if costFromTokens(nil, floatPtr(1)).Valid || costFromTokens(intPtr(1), nil).Valid {
		t.Error("cost computed with a missing operand")
	}
	if got := numericFloat(t, costFromTokens(intPtr(250_000), floatPtr(8))); !almost(got, 2) {
		t.Errorf("250k at $8/M = %v, want 2", got)
	}
	if sumNumerics().Valid || sumNumerics(pgtype.Numeric{}, pgtype.Numeric{}).Valid {
		t.Error("sum of nothing is valid; it should be NULL, not zero")
	}
	if got := numericFloat(t, sumNumerics(floatToNumeric(1.5), pgtype.Numeric{}, floatToNumeric(0.25))); !almost(got, 1.75) {
		t.Errorf("sum = %v, want 1.75", got)
	}
	if intToPtrInt32(nil) != nil {
		t.Error("nil tokens became a value")
	}
	if got := intToPtrInt32(intPtr(77)); got == nil || *got != 77 {
		t.Errorf("intToPtrInt32(77) = %v", got)
	}
}

func TestLogCostEvent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	bg := context.Background()
	log := &errorRecorder{}

	logCostEvent(bg, f.q, f.prov.ID, "gpt-test", nil, pgtype.Numeric{}, log)
	logCostEvent(bg, f.q, f.prov.ID, "gpt-test", nil, floatToNumeric(0), log)
	if events := f.costEvents(t); len(events) != 0 {
		t.Fatalf("free turns wrote ledger rows: %+v", events)
	}

	logCostEvent(bg, f.q, f.prov.ID, "gpt-test", nil, floatToNumeric(0.125), log)
	events := f.costEvents(t)
	if len(events) != 1 || !almost(events[0].amount, 0.125) || events[0].messageID != nil {
		t.Fatalf("events = %+v, want one of 0.125 with no message", events)
	}
	if len(log.logged()) != 0 {
		t.Fatalf("unexpected errors: %v", log.logged())
	}

	// A provider that no longer exists can't take a ledger row; the failure is
	// logged, not raised.
	logCostEvent(bg, f.q, mustUUID(t), "gpt-test", nil, floatToNumeric(1), log)
	if l := log.logged(); len(l) != 1 || !strings.Contains(l[0], "cost_events: insert failed") {
		t.Errorf("logged = %v", l)
	}
	if n := len(f.costEvents(t)); n != 1 {
		t.Errorf("ledger has %d rows, want 1", n)
	}
}

func TestTurnAggregate_Observe(t *testing.T) {
	t.Parallel()
	var (
		agg               turnAggregate
		content, thinking strings.Builder
		first, last       time.Time
		seenErr           *chunkErrorPayload
		usage             *providers.Usage
	)
	obs := func(c providers.Chunk) {
		agg.observe(c, &content, &thinking, &first, &last, &seenErr, &usage)
	}

	obs(providers.Chunk{Type: providers.ChunkSessionHandle, Payload: []byte(`garbage`)})
	if agg.harnessHandle != "" {
		t.Errorf("handle from a malformed payload: %q", agg.harnessHandle)
	}
	obs(providers.Chunk{Type: providers.ChunkUsage, Payload: []byte(`garbage`)})
	if usage != nil {
		t.Errorf("usage from a malformed payload: %+v", usage)
	}
	obs(usageChunk(t, providers.Usage{InputTokens: intPtr(1)}))
	obs(usageChunk(t, providers.Usage{InputTokens: intPtr(9)}))
	if usage == nil || *usage.InputTokens != 9 {
		t.Errorf("usage = %+v, want the latest report", usage)
	}

	obs(thinkingChunk("a"))
	firstSeen := first
	obs(thinkingChunk("b"))
	if thinking.String() != "ab" {
		t.Errorf("thinking = %q", thinking.String())
	}
	if first.IsZero() || !first.Equal(firstSeen) || last.Before(first) {
		t.Errorf("thinking window = %v..%v, first seen %v", first, last, firstSeen)
	}

	obs(textChunk("one"))
	obs(providers.Chunk{Type: providers.ChunkContentReset})
	obs(textChunk("two"))
	if content.String() != "two" {
		t.Errorf("content = %q, want only the text after the reset", content.String())
	}

	obs(providers.Chunk{Type: providers.ChunkError, Payload: []byte(`{"message":"first"}`)})
	obs(providers.Chunk{Type: providers.ChunkError, Payload: []byte(`{"message":"second"}`)})
	if seenErr == nil || seenErr.Message != "first" || string(seenErr.Raw) != `{"message":"first"}` {
		t.Errorf("error = %+v, want the first one with its raw payload", seenErr)
	}
	obs(providers.Chunk{Type: providers.ChunkDone, Payload: []byte(`{}`)})
	if content.String() != "two" {
		t.Errorf("a done chunk changed content to %q", content.String())
	}
}

func TestStartChunkCleanup_AppliesDefaultsAndSweepsImmediately(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	runID := mustCreateRun(t, f)
	mustInsertChunks(t, f, runID, 4)
	mustFinalize(t, f, runID)
	// Finalized two hours ago: outside the default one-hour retention.
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE stream_runs SET ended_at = now() - interval '2 hours' WHERE id = $1`, uuid.UUID(runID)); err != nil {
		t.Fatalf("age run: %v", err)
	}
	fresh := mustCreateRun(t, f)
	mustInsertChunks(t, f, fresh, 2)
	mustFinalize(t, f, fresh)

	stop := StartChunkCleanup(context.Background(), f.q, CleanupConfig{}, nil)
	defer stop()
	waitFor(t, func() bool { return chunkCount(t, f, runID) == 0 }, settle, "startup sweep pruned the aged run")
	if n := chunkCount(t, f, fresh); n != 2 {
		t.Errorf("fresh run has %d chunks, want 2 kept by the default retention", n)
	}
}

func TestSweepOnce_FailureIsLoggedNotRaised(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var buf syncBuffer
	logger := newBufLogger(&buf)
	sweepOnce(cancelledCtx(), f.q, time.Hour, logger)
	out := buf.String()
	for _, want := range []string{"prune expired provider files failed", "prune finalized stream chunks failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("log output missing %q:\n%s", want, out)
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newBufLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, nil))
}
