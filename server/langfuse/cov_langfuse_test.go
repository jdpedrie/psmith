package langfuse

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// quietEmitter never flushes on its ticker: tests flush by calling Stop,
// which drains synchronously.
func quietEmitter(logs *syncBuf, cfg EmitterConfig) *Emitter {
	cfg.FlushInterval = time.Hour
	var logger *slog.Logger
	if logs != nil {
		logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	return NewEmitter(logger, cfg)
}

type wireEvent struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Timestamp time.Time      `json:"timestamp"`
	Body      map[string]any `json:"body"`
}

func decodeBatch(t *testing.T, raw []byte) []wireEvent {
	t.Helper()
	var env struct {
		Batch []wireEvent `json:"batch"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode batch: %v (%s)", err, raw)
	}
	return env.Batch
}

func (cs *captureServer) snapshot() ([][]byte, []string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return append([][]byte(nil), cs.bodies...), append([]string(nil), cs.auth...)
}

func intPtr(i int) *int { return &i }

func TestProbe_WireShape(t *testing.T) {
	t.Parallel()
	var gotPath, gotMethod, gotCT, gotUser, gotPass string
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotCT = r.URL.Path, r.Method, r.Header.Get("Content-Type")
		gotUser, gotPass, _ = r.BasicAuth()
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		body = buf.Bytes()
		w.WriteHeader(http.StatusMultiStatus)
	}))
	defer srv.Close()

	start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.FixedZone("EST", -5*3600))
	end := start.Add(2 * time.Second)
	cost := 0.0125
	err := Probe(t.Context(), nil,
		Config{Host: srv.URL + "//", PublicKey: "pk-1", SecretKey: "sk-1"},
		Trace{
			ID: "trace-1", Name: "turn", UserID: "u1", SessionID: "conv-1",
			Input: []map[string]string{{"role": "user", "content": "hi"}}, Output: "hello",
			StartTime: start, Metadata: map[string]any{"context_id": "cx"}, Tags: []string{"psmith"},
		},
		Generation{
			ID: "gen-1", TraceID: "trace-1", Name: "llm", Model: "claude-x",
			ModelParameters: map[string]any{"temperature": 0.5},
			Input:           "prompt", Output: "hello", StartTime: start, EndTime: end,
			PromptTokens: intPtr(10), CompletionTokens: intPtr(4), TotalTokens: intPtr(14), CostUSD: &cost,
			Metadata: map[string]any{"k": "v"},
		})
	if err != nil {
		t.Fatalf("Probe: %v (a 207 is a 2xx and must pass)", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/public/ingestion" || gotCT != "application/json" {
		t.Errorf("request = %s %s (%s)", gotMethod, gotPath, gotCT)
	}
	if gotUser != "pk-1" || gotPass != "sk-1" {
		t.Errorf("basic auth = %q:%q", gotUser, gotPass)
	}

	batch := decodeBatch(t, body)
	if len(batch) != 2 || batch[0].Type != "trace-create" || batch[1].Type != "generation-create" {
		t.Fatalf("batch=%s", body)
	}
	if batch[0].ID == "" || batch[0].ID == batch[1].ID || batch[0].Timestamp.IsZero() {
		t.Errorf("event envelope ids/timestamps: %+v", batch)
	}
	tr := batch[0].Body
	if tr["id"] != "trace-1" || tr["name"] != "turn" || tr["userId"] != "u1" || tr["sessionId"] != "conv-1" || tr["output"] != "hello" {
		t.Errorf("trace body=%v", tr)
	}
	if tr["timestamp"] != "2026-03-04T10:06:07Z" {
		t.Errorf("trace timestamp=%v want UTC", tr["timestamp"])
	}
	if tags, _ := tr["tags"].([]any); len(tags) != 1 || tags[0] != "psmith" {
		t.Errorf("tags=%v", tr["tags"])
	}
	if md, _ := tr["metadata"].(map[string]any); md["context_id"] != "cx" {
		t.Errorf("metadata=%v", tr["metadata"])
	}
	gen := batch[1].Body
	if gen["id"] != "gen-1" || gen["traceId"] != "trace-1" || gen["model"] != "claude-x" || gen["input"] != "prompt" {
		t.Errorf("generation body=%v", gen)
	}
	if gen["startTime"] != "2026-03-04T10:06:07Z" || gen["endTime"] != "2026-03-04T10:06:09Z" {
		t.Errorf("generation times=%v / %v", gen["startTime"], gen["endTime"])
	}
	usage, _ := gen["usage"].(map[string]any)
	if usage["input"] != float64(10) || usage["output"] != float64(4) || usage["total"] != float64(14) || usage["unit"] != "TOKENS" || usage["totalCost"] != 0.0125 {
		t.Errorf("usage=%v", usage)
	}
	if mp, _ := gen["modelParameters"].(map[string]any); mp["temperature"] != 0.5 {
		t.Errorf("modelParameters=%v", gen["modelParameters"])
	}
}

func TestProbe_OmitsUnsetOptionalFields(t *testing.T) {
	t.Parallel()
	cs := newCaptureServer(t)
	if err := Probe(t.Context(), cs.server.Client(), Config{Host: cs.server.URL, PublicKey: "p", SecretKey: "s"},
		Trace{ID: "t"}, Generation{ID: "g", TraceID: "t"}); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	bodies, _ := cs.snapshot()
	batch := decodeBatch(t, bodies[0])
	for _, k := range []string{"name", "userId", "sessionId", "input", "output", "metadata", "tags"} {
		if _, ok := batch[0].Body[k]; ok {
			t.Errorf("trace carries empty %q", k)
		}
	}
	usage, _ := batch[1].Body["usage"].(map[string]any)
	for _, k := range []string{"input", "output", "total", "totalCost"} {
		if _, ok := usage[k]; ok {
			t.Errorf("usage carries unset %q: unknown token counts must not be reported as zero", k)
		}
	}
}

func TestProbe_Failures(t *testing.T) {
	t.Parallel()
	good := Trace{ID: "t"}

	cs := newCaptureServer(t)
	cs.respond = http.StatusUnauthorized
	err := Probe(t.Context(), nil, Config{Host: cs.server.URL}, good, Generation{})
	if err == nil || err.Error() != "status 401 Unauthorized" {
		t.Errorf("401: err=%v", err)
	}

	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := dead.URL
	dead.Close()
	if err := Probe(t.Context(), nil, Config{Host: url}, good, Generation{}); err == nil || !strings.HasPrefix(err.Error(), "post: ") {
		t.Errorf("dead host: err=%v", err)
	}

	if err := Probe(t.Context(), nil, Config{Host: "http://bad\x7fhost"}, good, Generation{}); err == nil || !strings.HasPrefix(err.Error(), "build request: ") {
		t.Errorf("bad host: err=%v", err)
	}

	before := cs.count.Load()
	err = Probe(t.Context(), nil, Config{Host: cs.server.URL}, Trace{ID: "t", Input: make(chan int)}, Generation{})
	if err == nil || !strings.HasPrefix(err.Error(), "marshal: ") {
		t.Errorf("unencodable input: err=%v", err)
	}
	if cs.count.Load() != before {
		t.Error("a payload that can't be encoded was still posted")
	}
}

func TestNewEmitter_Defaults(t *testing.T) {
	t.Parallel()
	e := NewEmitter(nil, EmitterConfig{})
	defer e.Stop(t.Context())
	if e.flushInterval != 5*time.Second || e.flushBatch != 32 || e.maxQueue != 1024 {
		t.Errorf("interval=%v batch=%d queue=%d", e.flushInterval, e.flushBatch, e.maxQueue)
	}
	if e.httpClient == nil || e.httpClient.Timeout != 15*time.Second {
		t.Errorf("http client=%+v", e.httpClient)
	}
	if e.logger == nil {
		t.Error("nil logger not replaced")
	}

	custom := &http.Client{}
	e2 := NewEmitter(nil, EmitterConfig{FlushInterval: time.Minute, FlushBatchSize: 2, MaxQueueSize: 3, HTTPClient: custom})
	defer e2.Stop(t.Context())
	if e2.flushInterval != time.Minute || e2.flushBatch != 2 || e2.maxQueue != 3 || e2.httpClient != custom {
		t.Error("explicit EmitterConfig values overridden")
	}
}

func TestEmitSpan_LevelsAndGating(t *testing.T) {
	t.Parallel()
	cs := newCaptureServer(t)
	e := quietEmitter(nil, EmitterConfig{})
	e.SetUserConfig("u1", Config{Host: cs.server.URL, PublicKey: "pk", SecretKey: "sk", Enabled: true})
	e.SetUserConfig("off", Config{Host: cs.server.URL, PublicKey: "pk", SecretKey: "sk", Enabled: false})

	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e.EmitSpan("u1", Span{ID: "s1", TraceID: "t1", Name: "search", Input: map[string]any{"q": "x"}, Output: []string{"r"},
		StartTime: start, EndTime: start.Add(time.Second), Metadata: map[string]any{"plugin": "brave"}})
	e.EmitSpan("u1", Span{ID: "s2", TraceID: "t1", Name: "search", Level: "ERROR", StatusMessage: "timeout"})
	e.EmitSpan("", Span{ID: "anon"})
	e.EmitSpan("stranger", Span{ID: "unconfigured"})
	e.EmitSpan("off", Span{ID: "disabled"})
	e.Stop(t.Context())

	bodies, _ := cs.snapshot()
	if len(bodies) != 1 {
		t.Fatalf("%d POSTs want 1", len(bodies))
	}
	batch := decodeBatch(t, bodies[0])
	if len(batch) != 2 {
		t.Fatalf("batch has %d events want the 2 from the configured user: %s", len(batch), bodies[0])
	}
	for _, ev := range batch {
		if ev.Type != "span-create" {
			t.Errorf("type=%q", ev.Type)
		}
	}
	s1, s2 := batch[0].Body, batch[1].Body
	if s1["id"] != "s1" || s1["traceId"] != "t1" || s1["name"] != "search" || s1["level"] != "DEFAULT" || s1["startTime"] != "2026-01-02T03:04:05Z" || s1["endTime"] != "2026-01-02T03:04:06Z" {
		t.Errorf("span 1=%v", s1)
	}
	if _, ok := s1["statusMessage"]; ok {
		t.Errorf("span 1 carries an empty statusMessage")
	}
	if in, _ := s1["input"].(map[string]any); in["q"] != "x" {
		t.Errorf("span input=%v", s1["input"])
	}
	if s2["level"] != "ERROR" || s2["statusMessage"] != "timeout" {
		t.Errorf("span 2=%v", s2)
	}
}

func TestEmitTrace_QueuesTraceAndGeneration(t *testing.T) {
	t.Parallel()
	cs := newCaptureServer(t)
	e := quietEmitter(nil, EmitterConfig{})
	e.SetUserConfig("u1", Config{Host: cs.server.URL, PublicKey: "pk", SecretKey: "sk", Enabled: true})
	e.EmitTrace("u1", Trace{ID: "title-trace", Name: "title"}, Generation{ID: "title-gen", TraceID: "title-trace"})
	e.EmitTrace("", Trace{ID: "anon"}, Generation{})
	e.Stop(t.Context())

	bodies, auth := cs.snapshot()
	if len(bodies) != 1 {
		t.Fatalf("%d POSTs want 1", len(bodies))
	}
	batch := decodeBatch(t, bodies[0])
	if len(batch) != 2 || batch[0].Body["id"] != "title-trace" || batch[1].Body["traceId"] != "title-trace" {
		t.Errorf("batch=%s", bodies[0])
	}
	if auth[0] != "Basic cGs6c2s=" {
		t.Errorf("Authorization=%q want basic pk:sk", auth[0])
	}
}

func TestLastEmitAt_TracksSuccessfulPostsOnly(t *testing.T) {
	t.Parallel()
	ok := newCaptureServer(t)
	failing := newCaptureServer(t)
	failing.respond = http.StatusInternalServerError
	logs := &syncBuf{}
	e := quietEmitter(logs, EmitterConfig{})
	e.SetUserConfig("good", Config{Host: ok.server.URL, PublicKey: "pk", SecretKey: "sk", Enabled: true})
	e.SetUserConfig("bad", Config{Host: failing.server.URL, PublicKey: "pk", SecretKey: "sk", Enabled: true})
	if !e.LastEmitAt("good").IsZero() {
		t.Error("LastEmitAt non-zero before any emit")
	}

	before := time.Now().UTC().Add(-time.Second)
	e.EmitTurn("good", Trace{ID: "t1"}, Generation{ID: "g1"})
	e.EmitTurn("bad", Trace{ID: "t2"}, Generation{ID: "g2"})
	e.Stop(t.Context())

	if got := e.LastEmitAt("good"); got.Before(before) || got.Location() != time.UTC {
		t.Errorf("LastEmitAt(good)=%v", got)
	}
	if got := e.LastEmitAt("bad"); !got.IsZero() {
		t.Errorf("LastEmitAt(bad)=%v; a failed POST must not count", got)
	}
	out := logs.String()
	if !strings.Contains(out, "langfuse: send failed") || !strings.Contains(out, "user_id=bad") || !strings.Contains(out, "events=2") {
		t.Errorf("failure log=%q", out)
	}

	// Forgetting a user clears their freshness stamp too.
	e.SetUserConfig("good", Config{})
	if !e.LastEmitAt("good").IsZero() {
		t.Error("LastEmitAt survived forgetting the user")
	}
}

// Events queued for a user whose config is removed before the flush are
// dropped: there are no credentials left to send them with.
func TestFlush_DropsEventsForForgottenUser(t *testing.T) {
	t.Parallel()
	cs := newCaptureServer(t)
	e := quietEmitter(nil, EmitterConfig{})
	e.SetUserConfig("u1", Config{Host: cs.server.URL, PublicKey: "pk", SecretKey: "sk", Enabled: true})
	e.EmitTurn("u1", Trace{ID: "t1"}, Generation{ID: "g1"})
	e.SetUserConfig("u1", Config{})
	e.Stop(t.Context())
	if n := cs.count.Load(); n != 0 {
		t.Errorf("%d POSTs for a forgotten user", n)
	}
}

func TestEnqueue_DropsWhenQueueFull(t *testing.T) {
	t.Parallel()
	cs := newCaptureServer(t)
	logs := &syncBuf{}
	e := quietEmitter(logs, EmitterConfig{MaxQueueSize: 3})
	e.SetUserConfig("u1", Config{Host: cs.server.URL, PublicKey: "pk", SecretKey: "sk", Enabled: true})
	e.EmitTurn("u1", Trace{ID: "t1"}, Generation{ID: "g1"})
	e.EmitTurn("u1", Trace{ID: "t2"}, Generation{ID: "g2"})
	e.EmitSpan("u1", Span{ID: "s3"})
	e.Stop(t.Context())

	bodies, _ := cs.snapshot()
	if len(bodies) != 1 {
		t.Fatalf("%d POSTs want 1", len(bodies))
	}
	batch := decodeBatch(t, bodies[0])
	var ids []string
	for _, ev := range batch {
		ids = append(ids, ev.Body["id"].(string))
	}
	if strings.Join(ids, ",") != "t1,g1,t2" {
		t.Errorf("sent ids=%v want the first three queued", ids)
	}
	out := logs.String()
	if strings.Count(out, "queue full, dropping event") != 2 || !strings.Contains(out, "type=generation-create") || !strings.Contains(out, "type=span-create") {
		t.Errorf("drop log=%q", out)
	}
}

// Stop honours its context: a flush stuck on a hung host doesn't hold up
// shutdown.
func TestStop_ReturnsWhenContextEndsDuringStuckFlush(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	arrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(arrived)
		<-release
	}))
	defer srv.Close()
	defer close(release)

	e := quietEmitter(nil, EmitterConfig{})
	e.SetUserConfig("u1", Config{Host: srv.URL, PublicKey: "pk", SecretKey: "sk", Enabled: true})
	e.EmitTurn("u1", Trace{ID: "t1"}, Generation{ID: "g1"})

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		e.Stop(ctx)
		close(stopped)
	}()
	<-arrived
	select {
	case <-stopped:
		t.Fatal("Stop returned while the flush was still in flight and its context was live")
	default:
	}
	cancel()
	<-stopped
	// A second Stop is safe.
	e.Stop(ctx)
}
