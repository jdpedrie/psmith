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

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
	"github.com/jdpedrie/psmith/server/devicetools"
	"github.com/jdpedrie/psmith/server/elicit"
	"github.com/jdpedrie/psmith/server/providers"
)

// covScriptedDriver answers each Send with the next scripted round. The last
// round repeats once the script runs out, which is how the round-cap test
// keeps the model asking for tools forever.
type covScriptedDriver struct {
	mu      sync.Mutex
	rounds  [][]providers.Chunk
	sendErr map[int]error
	reqs    []providers.SendRequest
}

func (d *covScriptedDriver) Type() string   { return "cov-scripted" }
func (d *covScriptedDriver) Stateful() bool { return false }
func (d *covScriptedDriver) DiscoverModels(context.Context) ([]providers.Model, error) {
	return nil, nil
}
func (d *covScriptedDriver) RenderThinkingToText(json.RawMessage) string { return "" }

func (d *covScriptedDriver) Send(_ context.Context, req providers.SendRequest) (<-chan providers.Chunk, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := len(d.reqs)
	d.reqs = append(d.reqs, req)
	if err := d.sendErr[n]; err != nil {
		return nil, err
	}
	idx := n
	if idx >= len(d.rounds) {
		idx = len(d.rounds) - 1
	}
	chunks := d.rounds[idx]
	ch := make(chan providers.Chunk, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch, nil
}

func (d *covScriptedDriver) requests() []providers.SendRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]providers.SendRequest(nil), d.reqs...)
}

func covChunk(t providers.ChunkType, payload any) providers.Chunk {
	raw, _ := json.Marshal(payload)
	return providers.Chunk{Type: t, Payload: raw}
}

// covToolCall is the three-chunk shape a driver emits for one tool call, with
// the input split across two deltas when it is long enough to split.
func covToolCall(id, name, input string) []providers.Chunk {
	out := []providers.Chunk{
		covChunk(providers.ChunkToolUseStart, map[string]string{"id": id, "name": name}),
	}
	if input != "" {
		half := len(input) / 2
		out = append(out,
			covChunk(providers.ChunkToolUseDelta, map[string]string{"partial_json": input[:half]}),
			covChunk(providers.ChunkToolUseDelta, map[string]string{"partial_json": input[half:]}),
		)
	}
	return append(out, covChunk(providers.ChunkToolUseEnd, map[string]string{}))
}

// covToolPlugin is a ToolProvider whose behaviour is a function the test
// supplies, recording every dispatch it receives.
type covToolPlugin struct {
	name  string
	tools []string
	exec  func(ctx context.Context, name string, input json.RawMessage) (pluginapi.ToolResult, error)

	mu    sync.Mutex
	calls []covToolInvocation
}

type covToolInvocation struct {
	name  string
	input string
}

func (p *covToolPlugin) Name() string        { return p.name }
func (p *covToolPlugin) DisplayName() string { return "Cov " + p.name }
func (p *covToolPlugin) Description() string { return "test tool provider" }

func (p *covToolPlugin) Tools() []pluginapi.ToolDef {
	out := make([]pluginapi.ToolDef, 0, len(p.tools))
	for _, n := range p.tools {
		out = append(out, pluginapi.ToolDef{
			Name:        n,
			Description: "does " + n,
			InputSchema: []byte(`{"type":"object"}`),
		})
	}
	return out
}

func (p *covToolPlugin) ExecuteTool(ctx context.Context, name string, input json.RawMessage) (pluginapi.ToolResult, error) {
	p.mu.Lock()
	p.calls = append(p.calls, covToolInvocation{name: name, input: string(input)})
	p.mu.Unlock()
	if p.exec == nil {
		return pluginapi.ToolResult{Output: json.RawMessage(`{"ok":true}`)}, nil
	}
	return p.exec(ctx, name, input)
}

func (p *covToolPlugin) invocations() []covToolInvocation {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]covToolInvocation(nil), p.calls...)
}

// covPlainPlugin has no capabilities at all; it stands in for the pipeline
// members the tool walk has to skip.
type covPlainPlugin struct{}

func (covPlainPlugin) Name() string        { return "cov_plain" }
func (covPlainPlugin) DisplayName() string { return "Plain" }
func (covPlainPlugin) Description() string { return "" }

// covLoopOpts is the subset of makeToolLoopSendFunc's parameters a test cares
// about; everything unset stays nil, which the loop tolerates.
type covLoopOpts struct {
	pipeline     pluginapi.Pipeline
	onAttachment func(pluginapi.ToolAttachment)
	onCost       func(float64)
	onSpan       func(ToolSpan)
	resolver     host.ProviderResolver
	elicit       *elicitBroker
	convID       uuid.UUID
	userID       uuid.UUID
	contextID    uuid.UUID
	searcher     host.Searcher
	deviceBroker *devicetools.Broker
	deviceReg    *devicetools.Registry
	stateStore   func(string) host.PluginStateStore
	initial      providers.SendRequest
}

func covStartLoop(t *testing.T, ctx context.Context, drv providers.StatelessProvider, o covLoopOpts) <-chan providers.Chunk {
	t.Helper()
	fn := makeToolLoopSendFunc(drv, o.initial, o.pipeline, slog.Default(),
		o.onAttachment, o.onCost, o.onSpan, o.resolver, o.elicit,
		o.convID, o.userID, o.contextID, o.searcher, o.deviceBroker, o.deviceReg, o.stateStore)
	out, err := fn(ctx)
	if err != nil {
		t.Fatalf("send func: %v", err)
	}
	return out
}

// covDrain reads the loop's output to close, failing instead of hanging if the
// loop never finishes.
func covDrain(t *testing.T, out <-chan providers.Chunk) []providers.Chunk {
	t.Helper()
	var got []providers.Chunk
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ch, ok := <-out:
			if !ok {
				return got
			}
			got = append(got, ch)
		case <-deadline:
			t.Fatalf("tool loop did not close its output; got %d chunks so far", len(got))
		}
	}
}

func covTypes(chunks []providers.Chunk) []providers.ChunkType {
	out := make([]providers.ChunkType, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, c.Type)
	}
	return out
}

func covOfType(chunks []providers.Chunk, t providers.ChunkType) []providers.Chunk {
	var out []providers.Chunk
	for _, c := range chunks {
		if c.Type == t {
			out = append(out, c)
		}
	}
	return out
}

type covToolResultPayload struct {
	ToolUseID       string          `json:"tool_use_id"`
	Output          json.RawMessage `json:"output"`
	Error           string          `json:"error"`
	AttachmentCount int             `json:"attachment_count"`
}

func covDecodeResult(t *testing.T, ch providers.Chunk) covToolResultPayload {
	t.Helper()
	var p covToolResultPayload
	if err := json.Unmarshal(ch.Payload, &p); err != nil {
		t.Fatalf("decode tool_result payload %s: %v", ch.Payload, err)
	}
	return p
}

func covErrorMessage(t *testing.T, ch providers.Chunk) string {
	t.Helper()
	var p struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(ch.Payload, &p); err != nil {
		t.Fatalf("decode error payload %s: %v", ch.Payload, err)
	}
	return p.Message
}

type covResolver struct{}

func (covResolver) ResolveModel(context.Context, string, string) (host.ResolvedModel, error) {
	return host.ResolvedModel{ProviderType: "cov"}, nil
}

type covSearcher struct{}

func (covSearcher) Search(context.Context, string, host.SearchOptions) ([]host.Hit, error) {
	return nil, nil
}

// --- the loop ---

func TestToolLoop_SuccessRunsToolAndReissuesWithResults(t *testing.T) {
	t.Parallel()

	round0 := []providers.Chunk{
		textChunk("Let me check. "),
		covChunk(providers.ChunkThinking, map[string]string{"text": "I should "}),
		covChunk(providers.ChunkThinking, map[string]string{"text": "look it up."}),
		covChunk(providers.ChunkThinkingSignature, map[string]string{"signature": "sig-1"}),
	}
	round0 = append(round0, covChunk(providers.ChunkToolUseStart,
		map[string]string{"id": "call-1", "name": "lookup", "provider_opaque": "thought-sig"}))
	round0 = append(round0,
		covChunk(providers.ChunkToolUseDelta, map[string]string{"partial_json": `{"q":`}),
		covChunk(providers.ChunkToolUseDelta, map[string]string{"partial_json": `"weather"}`}),
		covChunk(providers.ChunkToolUseEnd, map[string]string{}),
		doneChunk(),
	)
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{
		round0,
		{textChunk("It is sunny."), doneChunk()},
	}}

	userID, convID, ctxID := uuid.New(), uuid.New(), uuid.New()
	cost := 0.25
	type seen struct {
		caller    host.CallerInfo
		resolver  host.ProviderResolver
		searcher  host.Searcher
		origin    elicit.Origin
		storeFor  string
		hasClient bool
	}
	var got seen
	var storeAsked []string
	pl := &covToolPlugin{name: "cov_lookup", tools: []string{"lookup"}}
	pl.exec = func(ctx context.Context, _ string, _ json.RawMessage) (pluginapi.ToolResult, error) {
		got.caller = host.CallerInfoFrom(ctx)
		got.resolver = host.ProviderResolverFrom(ctx)
		got.searcher = host.SearcherFrom(ctx)
		got.origin = elicit.OriginFrom(ctx)
		_, got.hasClient = elicit.FromContext(ctx)
		return pluginapi.ToolResult{
			Output: json.RawMessage(`{"forecast":"sunny"}`),
			Attachments: []pluginapi.ToolAttachment{
				{Kind: "image", MimeType: "image/png", Data: []byte("PNG"), Filename: "sky.png"},
			},
			CostUSD: &cost,
		}, nil
	}

	var (
		atts  []pluginapi.ToolAttachment
		costs []float64
		spans []ToolSpan
	)
	initial := providers.SendRequest{
		ModelID:  "m",
		Messages: []providers.WireMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "weather?"}},
	}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{
		pipeline:     pluginapi.Pipeline{covPlainPlugin{}, pl},
		initial:      initial,
		onAttachment: func(a pluginapi.ToolAttachment) { atts = append(atts, a) },
		onCost:       func(c float64) { costs = append(costs, c) },
		onSpan:       func(s ToolSpan) { spans = append(spans, s) },
		resolver:     covResolver{},
		searcher:     covSearcher{},
		convID:       convID, userID: userID, contextID: ctxID,
		stateStore: func(name string) host.PluginStateStore {
			storeAsked = append(storeAsked, name)
			return nil
		},
	})
	chunks := covDrain(t, out)

	// One linear stream: round 0's chunks, the synthetic result, round 1's
	// text, and exactly one done. The upstream's own done chunks are swallowed.
	want := []providers.ChunkType{
		providers.ChunkText, providers.ChunkThinking, providers.ChunkThinking, providers.ChunkThinkingSignature,
		providers.ChunkToolUseStart, providers.ChunkToolUseDelta, providers.ChunkToolUseDelta, providers.ChunkToolUseEnd,
		providers.ChunkToolResult, providers.ChunkText, providers.ChunkDone,
	}
	if gotTypes := covTypes(chunks); !equalChunkTypes(gotTypes, want) {
		t.Fatalf("chunk types\n got %v\nwant %v", gotTypes, want)
	}

	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	if res.ToolUseID != "call-1" || string(res.Output) != `{"forecast":"sunny"}` || res.Error != "" || res.AttachmentCount != 1 {
		t.Errorf("tool_result payload wrong: %+v", res)
	}

	inv := pl.invocations()
	if len(inv) != 1 || inv[0].name != "lookup" || inv[0].input != `{"q":"weather"}` {
		t.Fatalf("plugin should receive the reassembled input once, got %+v", inv)
	}

	if got.caller.UserID != userID || got.caller.ConversationID != convID || got.caller.ActiveContextID != ctxID {
		t.Errorf("caller info not attached: %+v", got.caller)
	}
	if got.resolver == nil || got.searcher == nil {
		t.Errorf("resolver/searcher not attached: %v %v", got.resolver, got.searcher)
	}
	if got.origin.Tool != "lookup" || got.origin.Source != pluginapi.SourceLabel(pl) {
		t.Errorf("elicit origin wrong: %+v", got.origin)
	}
	if got.hasClient {
		t.Error("no elicit broker was supplied, so no elicit client should be attached")
	}
	if len(storeAsked) != 1 || storeAsked[0] != "cov_lookup" {
		t.Errorf("state store should be minted for the owning plugin, got %v", storeAsked)
	}

	reqs := drv.requests()
	if len(reqs) != 2 {
		t.Fatalf("driver should be called twice, got %d", len(reqs))
	}
	if len(reqs[0].Messages) != 2 {
		t.Errorf("first round must send the initial prefix untouched, got %d messages", len(reqs[0].Messages))
	}
	if len(initial.Messages) != 2 {
		t.Errorf("the caller's request must not be mutated, now has %d messages", len(initial.Messages))
	}
	follow := reqs[1].Messages
	if len(follow) != 4 {
		t.Fatalf("follow-up should append assistant+user, got %d messages", len(follow))
	}
	asst, user := follow[2], follow[3]
	if asst.Role != "assistant" || len(asst.ToolUses) != 1 {
		t.Fatalf("assistant wire message wrong: %+v", asst)
	}
	tu := asst.ToolUses[0]
	if tu.ID != "call-1" || tu.Name != "lookup" || string(tu.Input) != `{"q":"weather"}` || tu.ProviderOpaque != "thought-sig" {
		t.Errorf("tool use block wrong: %+v", tu)
	}
	var thinking []anthropicThinkingBlock
	if err := json.Unmarshal(asst.Thinking, &thinking); err != nil {
		t.Fatalf("thinking blob: %v (%s)", err, asst.Thinking)
	}
	if len(thinking) != 1 || thinking[0].Thinking != "I should look it up." || thinking[0].Signature != "sig-1" || thinking[0].Type != "thinking" {
		t.Errorf("signed thinking not carried forward: %+v", thinking)
	}
	if user.Role != "user" || len(user.ToolResults) != 1 {
		t.Fatalf("user wire message wrong: %+v", user)
	}
	tr := user.ToolResults[0]
	if tr.ToolUseID != "call-1" || string(tr.Output) != `{"forecast":"sunny"}` || tr.Error != "" {
		t.Errorf("tool result block wrong: %+v", tr)
	}
	if len(tr.Attachments) != 1 || tr.Attachments[0].Kind != providers.AttachmentImage ||
		tr.Attachments[0].MimeType != "image/png" || string(tr.Attachments[0].Data) != "PNG" || tr.Attachments[0].Filename != "sky.png" {
		t.Errorf("attachment not forwarded to next round: %+v", tr.Attachments)
	}

	if len(atts) != 1 || atts[0].Filename != "sky.png" {
		t.Errorf("attachment callback: %+v", atts)
	}
	if len(costs) != 1 || costs[0] != 0.25 {
		t.Errorf("cost callback: %v", costs)
	}
	if len(spans) != 1 {
		t.Fatalf("span callback fired %d times", len(spans))
	}
	sp := spans[0]
	if sp.ToolName != "lookup" || string(sp.Input) != `{"q":"weather"}` || string(sp.Output) != `{"forecast":"sunny"}` || sp.ErrorMsg != "" {
		t.Errorf("span wrong: %+v", sp)
	}
	if sp.StartedAt.IsZero() || sp.EndedAt.Before(sp.StartedAt) {
		t.Errorf("span window wrong: %v..%v", sp.StartedAt, sp.EndedAt)
	}
}

func equalChunkTypes(a, b []providers.ChunkType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestToolLoop_ToolErrorIsReportedToModelAndLoopContinues(t *testing.T) {
	t.Parallel()

	round0 := append(covToolCall("call-1", "boom", `{"a":1}`), doneChunk())
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0, {textChunk("sorry"), doneChunk()}}}
	pl := &covToolPlugin{name: "cov_boom", tools: []string{"boom"}}
	pl.exec = func(context.Context, string, json.RawMessage) (pluginapi.ToolResult, error) {
		// A failing tool that still returned bytes: none of them may leak
		// into the result, the cost total, or the attachment list.
		c := 9.0
		return pluginapi.ToolResult{
			Output:      json.RawMessage(`{"partial":true}`),
			Attachments: []pluginapi.ToolAttachment{{Kind: "image", MimeType: "image/png", Data: []byte("x")}},
			CostUSD:     &c,
		}, errors.New("upstream said no")
	}
	var spans []ToolSpan
	var costs []float64
	var atts int
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{
		pipeline:     pluginapi.Pipeline{pl},
		onSpan:       func(s ToolSpan) { spans = append(spans, s) },
		onCost:       func(c float64) { costs = append(costs, c) },
		onAttachment: func(pluginapi.ToolAttachment) { atts++ },
	})
	chunks := covDrain(t, out)

	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	if res.Error != "upstream said no" || len(res.Output) != 0 && string(res.Output) != "null" || res.AttachmentCount != 0 {
		t.Errorf("errored tool_result wrong: %+v", res)
	}
	if last := chunks[len(chunks)-1]; last.Type != providers.ChunkDone {
		t.Errorf("a tool error is not a stream error; want done, got %s", last.Type)
	}
	if n := len(covOfType(chunks, providers.ChunkError)); n != 0 {
		t.Errorf("no error chunk expected, got %d", n)
	}

	reqs := drv.requests()
	if len(reqs) != 2 {
		t.Fatalf("model should get a second round to react, got %d sends", len(reqs))
	}
	tr := reqs[1].Messages[len(reqs[1].Messages)-1].ToolResults[0]
	if tr.Error != "upstream said no" || len(tr.Output) != 0 || len(tr.Attachments) != 0 {
		t.Errorf("result block should carry only the error: %+v", tr)
	}
	if len(spans) != 1 || spans[0].ErrorMsg != "upstream said no" || len(spans[0].Output) != 0 || string(spans[0].Input) != `{"a":1}` {
		t.Errorf("error span wrong: %+v", spans)
	}
	if len(costs) != 0 || atts != 0 {
		t.Errorf("failed tool must not report cost or attachments: costs=%v atts=%d", costs, atts)
	}
}

func TestToolLoop_UnknownToolBecomesToolError(t *testing.T) {
	t.Parallel()

	round0 := append(covToolCall("call-9", "not_registered", ""), doneChunk())
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0, {textChunk("ok"), doneChunk()}}}
	pl := &covToolPlugin{name: "cov_known", tools: []string{"known"}}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}})
	chunks := covDrain(t, out)

	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	if res.Error != `no plugin owns tool "not_registered"` {
		t.Errorf("error = %q", res.Error)
	}
	if len(pl.invocations()) != 0 {
		t.Errorf("the known plugin must not be invoked for a tool it does not own: %+v", pl.invocations())
	}
	// A call with no input deltas still has to be valid JSON on the way back.
	reqs := drv.requests()
	if len(reqs) != 2 {
		t.Fatalf("sends = %d", len(reqs))
	}
	asst := reqs[1].Messages[len(reqs[1].Messages)-2]
	if string(asst.ToolUses[0].Input) != "{}" {
		t.Errorf("empty input should be replayed as {}, got %q", asst.ToolUses[0].Input)
	}
	if asst.Thinking != nil {
		t.Errorf("no signed thinking was emitted, so none should be replayed: %s", asst.Thinking)
	}
}

func TestToolLoop_NoToolProviderInPipeline(t *testing.T) {
	t.Parallel()

	round0 := append(covToolCall("call-1", "ghost", `{}`), doneChunk())
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0, {doneChunk()}}}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{covPlainPlugin{}}})
	chunks := covDrain(t, out)

	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	if res.Error != "no ToolProvider in pipeline" {
		t.Errorf("error = %q", res.Error)
	}
}

func TestToolLoop_RoundCapEndsWithError(t *testing.T) {
	t.Parallel()

	drv := &covScriptedDriver{rounds: [][]providers.Chunk{
		append(covToolCall("call-x", "again", `{}`), doneChunk()),
	}}
	pl := &covToolPlugin{name: "cov_again", tools: []string{"again"}}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}})
	chunks := covDrain(t, out)

	if n := len(drv.requests()); n != maxToolRounds {
		t.Errorf("driver sends = %d, want the cap %d", n, maxToolRounds)
	}
	if n := len(pl.invocations()); n != maxToolRounds {
		t.Errorf("tool dispatches = %d, want %d", n, maxToolRounds)
	}
	last := chunks[len(chunks)-1]
	if last.Type != providers.ChunkError {
		t.Fatalf("last chunk = %s, want error", last.Type)
	}
	if msg := covErrorMessage(t, last); msg != "tool loop exceeded 8 rounds" {
		t.Errorf("error message = %q", msg)
	}
	if n := len(covOfType(chunks, providers.ChunkDone)); n != 0 {
		t.Errorf("a capped loop must not also report done, got %d", n)
	}
	// Each round's prefix grows by exactly the assistant+user pair.
	reqs := drv.requests()
	for i, r := range reqs {
		if len(r.Messages) != 2*i {
			t.Errorf("round %d sent %d messages, want %d", i, len(r.Messages), 2*i)
		}
	}
}

func TestToolLoop_DriverSendErrorOnLaterRound(t *testing.T) {
	t.Parallel()

	drv := &covScriptedDriver{
		rounds:  [][]providers.Chunk{append(covToolCall("c", "t", `{}`), doneChunk())},
		sendErr: map[int]error{1: errors.New("connection reset")},
	}
	pl := &covToolPlugin{name: "cov_t", tools: []string{"t"}}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}})
	chunks := covDrain(t, out)

	last := chunks[len(chunks)-1]
	if last.Type != providers.ChunkError {
		t.Fatalf("last chunk = %s, want error", last.Type)
	}
	if msg := covErrorMessage(t, last); msg != "tool round 1: connection reset" {
		t.Errorf("error message = %q", msg)
	}
	if n := len(covOfType(chunks, providers.ChunkToolResult)); n != 1 {
		t.Errorf("round 0's result should already be on the wire, got %d", n)
	}
}

func TestToolLoop_UpstreamErrorChunkStopsTheLoop(t *testing.T) {
	t.Parallel()

	round0 := covToolCall("c", "t", `{}`)
	round0 = append(round0,
		covChunk(providers.ChunkError, map[string]string{"message": "overloaded"}),
		textChunk("never forwarded"),
	)
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0}}
	pl := &covToolPlugin{name: "cov_t", tools: []string{"t"}}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}})
	chunks := covDrain(t, out)

	last := chunks[len(chunks)-1]
	if last.Type != providers.ChunkError || covErrorMessage(t, last) != "overloaded" {
		t.Fatalf("upstream error should be forwarded verbatim and last, got %s %s", last.Type, last.Payload)
	}
	if len(pl.invocations()) != 0 {
		t.Errorf("tools from an errored round must not run: %+v", pl.invocations())
	}
	if len(drv.requests()) != 1 {
		t.Errorf("no follow-up round after an upstream error, got %d sends", len(drv.requests()))
	}
}

func TestToolLoop_ToolReturningCancellationEndsSilently(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"canceled", context.Canceled},
		{"deadline", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			drv := &covScriptedDriver{rounds: [][]providers.Chunk{append(covToolCall("c", "t", `{}`), doneChunk())}}
			pl := &covToolPlugin{name: "cov_t", tools: []string{"t"}}
			pl.exec = func(context.Context, string, json.RawMessage) (pluginapi.ToolResult, error) {
				return pluginapi.ToolResult{}, tc.err
			}
			var spans int
			out := covStartLoop(t, context.Background(), drv, covLoopOpts{
				pipeline: pluginapi.Pipeline{pl},
				onSpan:   func(ToolSpan) { spans++ },
			})
			chunks := covDrain(t, out)

			for _, typ := range []providers.ChunkType{providers.ChunkToolResult, providers.ChunkDone, providers.ChunkError} {
				if n := len(covOfType(chunks, typ)); n != 0 {
					t.Errorf("cancelled run emitted %d %s chunks", n, typ)
				}
			}
			if len(drv.requests()) != 1 || spans != 0 {
				t.Errorf("cancelled run should stop dead: sends=%d spans=%d", len(drv.requests()), spans)
			}
		})
	}
}

func TestToolLoop_ContextCancelledBetweenToolsSkipsTheRest(t *testing.T) {
	t.Parallel()

	round0 := append(covToolCall("c1", "first", `{}`), covToolCall("c2", "second", `{}`)...)
	round0 = append(round0, doneChunk())
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pl := &covToolPlugin{name: "cov_two", tools: []string{"first", "second"}}
	pl.exec = func(_ context.Context, name string, _ json.RawMessage) (pluginapi.ToolResult, error) {
		if name == "first" {
			cancel()
		}
		return pluginapi.ToolResult{Output: json.RawMessage(`{}`)}, nil
	}
	// Unbuffered consumption is deliberate: the loop's forward() races the
	// result send against ctx.Done, so the only stable assertions are about
	// what never happens.
	out := covStartLoop(t, ctx, drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}})
	chunks := covDrain(t, out)

	inv := pl.invocations()
	if len(inv) != 1 || inv[0].name != "first" {
		t.Errorf("only the first tool may run after cancellation, got %+v", inv)
	}
	if len(drv.requests()) != 1 {
		t.Errorf("no follow-up round after cancellation, got %d sends", len(drv.requests()))
	}
	if n := len(covOfType(chunks, providers.ChunkDone)); n != 0 {
		t.Errorf("cancelled run reported done")
	}
}

func TestToolLoop_SpanCallbackPanicDoesNotBreakDispatch(t *testing.T) {
	t.Parallel()

	drv := &covScriptedDriver{rounds: [][]providers.Chunk{
		append(covToolCall("c", "t", `{}`), doneChunk()),
		{textChunk("fine"), doneChunk()},
	}}
	pl := &covToolPlugin{name: "cov_t", tools: []string{"t"}}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{
		pipeline: pluginapi.Pipeline{pl},
		onSpan:   func(ToolSpan) { panic("langfuse exploded") },
	})
	chunks := covDrain(t, out)

	if last := chunks[len(chunks)-1]; last.Type != providers.ChunkDone {
		t.Fatalf("loop should finish normally after a panicking span callback, last=%s", last.Type)
	}
	if len(drv.requests()) != 2 {
		t.Errorf("follow-up round should still run, got %d sends", len(drv.requests()))
	}
}

func TestToolLoop_NilCostAndNoToolsRound(t *testing.T) {
	t.Parallel()

	// A round with no tool calls at all is the plain-chat path through the
	// wrapper: forward, then one done.
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{{
		textChunk("hello"),
		covChunk(providers.ChunkUsage, map[string]int{"input_tokens": 3}),
		doneChunk(),
	}}}
	pl := &covToolPlugin{name: "cov_t", tools: []string{"t"}}
	var costs int
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{
		pipeline: pluginapi.Pipeline{pl},
		onCost:   func(float64) { costs++ },
	})
	chunks := covDrain(t, out)

	want := []providers.ChunkType{providers.ChunkText, providers.ChunkUsage, providers.ChunkDone}
	if got := covTypes(chunks); !equalChunkTypes(got, want) {
		t.Errorf("chunk types got %v want %v", got, want)
	}
	if len(pl.invocations()) != 0 || costs != 0 {
		t.Errorf("nothing should be dispatched: %+v costs=%d", pl.invocations(), costs)
	}
}

func TestToolLoop_ElicitChunkEmittedAndAnswerReachesTool(t *testing.T) {
	t.Parallel()

	drv := &covScriptedDriver{rounds: [][]providers.Chunk{
		append(covToolCall("c", "ask", `{}`), doneChunk()),
		{textChunk("thanks"), doneChunk()},
	}}
	broker := newElicitBroker()
	convID := uuid.New()
	pl := &covToolPlugin{name: "cov_ask", tools: []string{"ask"}}
	pl.exec = func(ctx context.Context, _ string, _ json.RawMessage) (pluginapi.ToolResult, error) {
		client, ok := elicit.FromContext(ctx)
		if !ok {
			return pluginapi.ToolResult{}, errors.New("no elicit client")
		}
		resp, err := client.Elicit(ctx, elicit.Request{
			Message:         "API key?",
			RequestedSchema: json.RawMessage(`{"type":"object"}`),
		})
		if err != nil {
			return pluginapi.ToolResult{}, err
		}
		out, _ := json.Marshal(map[string]any{"action": resp.Action, "content": resp.Content})
		return pluginapi.ToolResult{Output: out}, nil
	}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{
		pipeline: pluginapi.Pipeline{pl},
		elicit:   broker,
		convID:   convID,
	})

	var chunks []providers.Chunk
	deadline := time.After(10 * time.Second)
	answered := false
	for done := false; !done; {
		select {
		case ch, ok := <-out:
			if !ok {
				done = true
				break
			}
			chunks = append(chunks, ch)
			if ch.Type != providers.ChunkElicit {
				continue
			}
			var p struct {
				ElicitationID   uuid.UUID       `json:"elicitation_id"`
				Message         string          `json:"message"`
				RequestedSchema json.RawMessage `json:"requested_schema"`
				Source          string          `json:"source"`
				Tool            string          `json:"tool"`
			}
			if err := json.Unmarshal(ch.Payload, &p); err != nil {
				t.Fatalf("elicit payload: %v", err)
			}
			if p.Message != "API key?" || string(p.RequestedSchema) != `{"type":"object"}` || p.Tool != "ask" || p.Source != pluginapi.SourceLabel(pl) {
				t.Errorf("elicit chunk payload wrong: %s", ch.Payload)
			}
			if err := broker.Respond(convID, p.ElicitationID, elicit.Response{
				Action: elicit.ActionAccept, Content: json.RawMessage(`{"key":"abc"}`),
			}); err != nil {
				t.Fatalf("Respond: %v", err)
			}
			answered = true
		case <-deadline:
			t.Fatal("loop did not finish")
		}
	}
	if !answered {
		t.Fatal("no elicit chunk was emitted")
	}
	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	if res.Error != "" || !strings.Contains(string(res.Output), `"accept"`) || !strings.Contains(string(res.Output), `"abc"`) {
		t.Errorf("tool should see the user's answer, got %+v", res)
	}
}

func TestToolLoop_DeviceToolChunkEmittedAndResponseReachesTool(t *testing.T) {
	t.Parallel()

	drv := &covScriptedDriver{rounds: [][]providers.Chunk{
		append(covToolCall("c", "cal", `{}`), doneChunk()),
		{textChunk("done"), doneChunk()},
	}}
	broker := devicetools.NewBroker()
	registry := devicetools.NewRegistry()
	userID, convID := uuid.New(), uuid.New()
	registry.Register(userID, uuid.Nil, []string{"calendar_list_events"}, nil)

	pl := &covToolPlugin{name: "cov_cal", tools: []string{"cal"}}
	pl.exec = func(ctx context.Context, _ string, _ json.RawMessage) (pluginapi.ToolResult, error) {
		b := host.DeviceToolBrokerFrom(ctx)
		if b == nil {
			return pluginapi.ToolResult{}, errors.New("no device broker")
		}
		if _, ok := b.SupportedTools(ctx)["calendar_list_events"]; !ok {
			return pluginapi.ToolResult{}, errors.New("registry entry not visible")
		}
		raw, err := b.Invoke(ctx, "calendar_list_events", json.RawMessage(`{"days":1}`))
		if err != nil {
			return pluginapi.ToolResult{}, err
		}
		return pluginapi.ToolResult{Output: raw}, nil
	}
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{
		pipeline:     pluginapi.Pipeline{pl},
		deviceBroker: broker, deviceReg: registry,
		userID: userID, convID: convID,
	})

	var chunks []providers.Chunk
	deadline := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case ch, ok := <-out:
			if !ok {
				done = true
				break
			}
			chunks = append(chunks, ch)
			if ch.Type != providers.ChunkDeviceToolUse {
				continue
			}
			var req devicetools.Request
			if err := json.Unmarshal(ch.Payload, &req); err != nil {
				t.Fatalf("device chunk payload: %v", err)
			}
			if req.ToolName != "calendar_list_events" || string(req.Input) != `{"days":1}` {
				t.Errorf("device chunk wrong: %s", ch.Payload)
			}
			if err := broker.Respond(convID, req.CallID, devicetools.Response{Output: json.RawMessage(`{"events":[]}`)}); err != nil {
				t.Fatalf("Respond: %v", err)
			}
		case <-deadline:
			t.Fatal("loop did not finish")
		}
	}
	if n := len(covOfType(chunks, providers.ChunkDeviceToolUse)); n != 1 {
		t.Fatalf("device_tool_use chunks = %d", n)
	}
	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	if res.Error != "" || string(res.Output) != `{"events":[]}` {
		t.Errorf("tool result = %+v", res)
	}
}

// --- collectPipelineTools / buildToolDispatch ---

func TestCollectPipelineTools(t *testing.T) {
	t.Parallel()

	if got := collectPipelineTools(nil); got != nil {
		t.Errorf("empty pipeline should yield nil, got %+v", got)
	}
	if got := collectPipelineTools(pluginapi.Pipeline{covPlainPlugin{}}); got != nil {
		t.Errorf("a pipeline with no ToolProvider should yield nil, got %+v", got)
	}

	a := &covToolPlugin{name: "a", tools: []string{"one", "two"}}
	b := &covToolPlugin{name: "b", tools: []string{"three"}}
	got := collectPipelineTools(pluginapi.Pipeline{a, covPlainPlugin{}, b})
	if len(got) != 3 {
		t.Fatalf("tools = %+v", got)
	}
	for i, want := range []string{"one", "two", "three"} {
		if got[i].Name != want || got[i].Description != "does "+want || string(got[i].InputSchema) != `{"type":"object"}` {
			t.Errorf("tool %d = %+v", i, got[i])
		}
	}
}

func TestBuildToolDispatch_FirstOwnerWinsOnDuplicateName(t *testing.T) {
	t.Parallel()

	if d := buildToolDispatch(pluginapi.Pipeline{covPlainPlugin{}}, nil, nil, host.CallerInfo{}, nil); d != nil {
		t.Error("no ToolProvider in the pipeline should yield a nil dispatcher")
	}

	first := &covToolPlugin{name: "first", tools: []string{"shared"}}
	second := &covToolPlugin{name: "second", tools: []string{"shared", "only_second"}}
	d := buildToolDispatch(pluginapi.Pipeline{first, second}, nil, nil, host.CallerInfo{}, nil)
	if _, err := d(context.Background(), "shared", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("dispatch shared: %v", err)
	}
	if _, err := d(context.Background(), "only_second", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("dispatch only_second: %v", err)
	}
	if n := len(first.invocations()); n != 1 {
		t.Errorf("first plugin should own the duplicated name, got %d calls", n)
	}
	if inv := second.invocations(); len(inv) != 1 || inv[0].name != "only_second" {
		t.Errorf("second plugin should only see its unique tool, got %+v", inv)
	}
	if _, err := d(context.Background(), "nope", nil); err == nil || !strings.Contains(err.Error(), `no plugin owns tool "nope"`) {
		t.Errorf("unknown tool error = %v", err)
	}
}

// A tool call the output limit cut off mid-argument is not run. The model and
// the transcript are told what happened and where the limit is set, and the
// next round's echo of the call carries arguments the provider will accept.
func TestToolLoop_ACallCutOffByTheOutputLimitIsNotRunAndSaysSo(t *testing.T) {
	t.Parallel()

	round0 := []providers.Chunk{
		covChunk(providers.ChunkToolUseStart, map[string]string{"id": "call-1", "name": "write"}),
		covChunk(providers.ChunkToolUseDelta, map[string]string{"partial_json": `{"text":"a long prompt that sto`}),
		covChunk(providers.ChunkToolUseEnd, map[string]string{}),
		covChunk(providers.ChunkUsage, map[string]string{"finish_reason": "max_tokens"}),
		doneChunk(),
	}
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0, {textChunk("I'll send it in pieces"), doneChunk()}}}
	pl := &covToolPlugin{name: "cov_write", tools: []string{"write"}}
	pl.exec = func(context.Context, string, json.RawMessage) (pluginapi.ToolResult, error) {
		return pluginapi.ToolResult{Output: json.RawMessage(`{}`)}, nil
	}
	limit := 4096
	var spans []ToolSpan
	out := covStartLoop(t, context.Background(), drv, covLoopOpts{
		pipeline: pluginapi.Pipeline{pl},
		onSpan:   func(s ToolSpan) { spans = append(spans, s) },
		initial:  providers.SendRequest{Settings: providers.CallSettings{MaxOutputTokens: &limit}},
	})
	chunks := covDrain(t, out)

	if n := len(pl.invocations()); n != 0 {
		t.Fatalf("a call with cut-off arguments ran %d times", n)
	}
	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	for _, want := range []string{"output limit", "4096", "cut off", "not run", "Max output tokens"} {
		if !strings.Contains(res.Error, want) {
			t.Errorf("error %q doesn't mention %q", res.Error, want)
		}
	}
	if last := chunks[len(chunks)-1]; last.Type != providers.ChunkDone {
		t.Errorf("the model gets a round to react; want done, got %s", last.Type)
	}
	reqs := drv.requests()
	if len(reqs) != 2 {
		t.Fatalf("want a second round, got %d sends", len(reqs))
	}
	msgs := reqs[1].Messages
	echo := msgs[len(msgs)-2].ToolUses[0]
	if string(echo.Input) != `{}` {
		t.Errorf("the echoed call carries %s; a provider rejects arguments that aren't a JSON object", echo.Input)
	}
	if tr := msgs[len(msgs)-1].ToolResults[0]; tr.Error != res.Error {
		t.Errorf("the model was told %q, the transcript %q", tr.Error, res.Error)
	}
	if len(spans) != 1 || string(spans[0].Input) != `{"text":"a long prompt that sto` || spans[0].ErrorMsg != res.Error {
		t.Errorf("the span should keep what arrived and the error: %+v", spans)
	}
}

// With no limit set on the request the message still names the cause, and a
// provider's own word for the cap counts.
func TestToolLoop_ACutOffCallWithNoConfiguredLimit(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"length", "MAX_TOKENS", "max_output_tokens"} {
		round0 := []providers.Chunk{
			covChunk(providers.ChunkToolUseStart, map[string]string{"id": "call-1", "name": "write"}),
			covChunk(providers.ChunkToolUseDelta, map[string]string{"partial_json": `{"text":"abc`}),
			covChunk(providers.ChunkUsage, map[string]string{"finish_reason": reason}),
			doneChunk(),
		}
		drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0, {doneChunk()}}}
		pl := &covToolPlugin{name: "cov_write", tools: []string{"write"}}
		chunks := covDrain(t, covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}}))
		res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
		if !strings.Contains(res.Error, "output limit") || strings.Contains(res.Error, "(0 tokens)") || len(pl.invocations()) != 0 {
			t.Errorf("%s: error %q, invocations %d", reason, res.Error, len(pl.invocations()))
		}
	}
}

// Arguments that aren't JSON for any other reason are not run either, and
// aren't blamed on the output limit.
func TestToolLoop_InvalidArgumentsWithoutACapAreNotRun(t *testing.T) {
	t.Parallel()
	round0 := []providers.Chunk{
		covChunk(providers.ChunkToolUseStart, map[string]string{"id": "call-1", "name": "write"}),
		covChunk(providers.ChunkToolUseDelta, map[string]string{"partial_json": `{"text": oops}`}),
		covChunk(providers.ChunkToolUseEnd, map[string]string{}),
		covChunk(providers.ChunkUsage, map[string]string{"finish_reason": "tool_use"}),
		doneChunk(),
	}
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0, {doneChunk()}}}
	pl := &covToolPlugin{name: "cov_write", tools: []string{"write"}}
	chunks := covDrain(t, covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}}))
	res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0])
	if !strings.Contains(res.Error, "not valid JSON") || strings.Contains(res.Error, "output limit") || len(pl.invocations()) != 0 {
		t.Errorf("error %q, invocations %d", res.Error, len(pl.invocations()))
	}
}

// A reply that hits the limit after a complete tool call still runs the call.
func TestToolLoop_ACompleteCallBeforeTheLimitStillRuns(t *testing.T) {
	t.Parallel()
	round0 := append(covToolCall("call-1", "write", `{"text":"fits"}`),
		covChunk(providers.ChunkUsage, map[string]string{"finish_reason": "max_tokens"}), doneChunk())
	drv := &covScriptedDriver{rounds: [][]providers.Chunk{round0, {doneChunk()}}}
	pl := &covToolPlugin{name: "cov_write", tools: []string{"write"}}
	pl.exec = func(context.Context, string, json.RawMessage) (pluginapi.ToolResult, error) {
		return pluginapi.ToolResult{Output: json.RawMessage(`{"ok":true}`)}, nil
	}
	chunks := covDrain(t, covStartLoop(t, context.Background(), drv, covLoopOpts{pipeline: pluginapi.Pipeline{pl}}))
	if res := covDecodeResult(t, covOfType(chunks, providers.ChunkToolResult)[0]); res.Error != "" || len(pl.invocations()) != 1 {
		t.Errorf("error %q, invocations %d", res.Error, len(pl.invocations()))
	}
}
