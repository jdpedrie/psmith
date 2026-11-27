package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/openai/openai-go/responses"

	"github.com/jdpedrie/psmith/server/providers"
)

// The refusal OpenAI sends an organization it hasn't verified.
const summaryRefusal = `{"error":{"message":"Your organization must be verified to generate reasoning summaries. Please go to: https://platform.openai.com/settings/organization/general and click on Verify Organization.","type":"invalid_request_error","param":"reasoning.summary","code":"unsupported_value"}}`

// responsesServer records every /responses body and answers each by
// ordinal: refuse(n) true sends the summary refusal, otherwise a completed
// stream.
func responsesServer(t *testing.T, refuse func(n int, body map[string]json.RawMessage) bool) (*httptest.Server, func() []map[string]json.RawMessage) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := map[string]json.RawMessage{}
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		n := len(bodies)
		mu.Unlock()
		if refuse != nil && refuse(n, body) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(summaryRefusal))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(responsesDone))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []map[string]json.RawMessage {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]json.RawMessage(nil), bodies...)
	}
}

func responsesDriver(t *testing.T, baseURL string) providers.StatelessProvider {
	t.Helper()
	p, err := New(providers.Deps{}, validConfig(t, baseURL, ""))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return forceResponsesAPI(t, p).(providers.StatelessProvider)
}

// reasoningOf decodes a request body's reasoning object; nil when absent.
func reasoningOf(t *testing.T, body map[string]json.RawMessage) map[string]string {
	t.Helper()
	raw, ok := body["reasoning"]
	if !ok {
		return nil
	}
	out := map[string]string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("reasoning is not an object of strings: %s", raw)
	}
	return out
}

func sendThinking(t *testing.T, p providers.StatelessProvider, model string, effort providers.ThinkingEffort) []providers.Chunk {
	t.Helper()
	req := providers.SendRequest{
		ModelID:  model,
		Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
	}
	if effort != "" {
		req.Settings.Thinking = &providers.ThinkingSettings{Effort: effort}
	}
	ch, err := p.Send(context.Background(), req)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	var chunks []providers.Chunk
	for c := range ch {
		chunks = append(chunks, c)
	}
	return chunks
}

func hasError(chunks []providers.Chunk) (string, bool) {
	for _, c := range chunks {
		if c.Type == providers.ChunkError {
			return string(c.Payload), true
		}
	}
	return "", false
}

// The Responses API returns thinking text only as a summary, and only when
// asked.
func TestSend_Responses_AsksForAReasoningSummary(t *testing.T) {
	srv, bodies := responsesServer(t, nil)
	chunks := sendThinking(t, responsesDriver(t, srv.URL), "gpt-5", providers.ThinkingEffortHigh)
	if msg, bad := hasError(chunks); bad {
		t.Fatalf("send failed: %s", msg)
	}
	got := bodies()
	if len(got) != 1 {
		t.Fatalf("sent %d requests, want 1", len(got))
	}
	r := reasoningOf(t, got[0])
	if r["effort"] != "high" || r["summary"] != "auto" {
		t.Errorf("reasoning = %v, want effort high and summary auto", r)
	}
}

// Thinking off sends effort low to a reasoning model, but the user
// asked not to see thinking, so no summary is requested. A model that takes
// no reasoning param gets neither.
func TestSend_Responses_NoSummaryWithoutThinking(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		effort      providers.ThinkingEffort
		wantEffort  string
	}{
		{"off on a reasoning model", "gpt-5", providers.ThinkingEffortOff, "low"},
		{"unset on a reasoning model", "gpt-5", "", ""},
		{"off on a model that does not reason", "gpt-4o", providers.ThinkingEffortOff, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, bodies := responsesServer(t, nil)
			sendThinking(t, responsesDriver(t, srv.URL), tc.model, tc.effort)
			got := bodies()
			if len(got) != 1 {
				t.Fatalf("sent %d requests, want 1", len(got))
			}
			r := reasoningOf(t, got[0])
			if _, asked := r["summary"]; asked {
				t.Errorf("reasoning = %v; a summary was requested with thinking off", r)
			}
			if r["effort"] != tc.wantEffort {
				t.Errorf("effort = %q, want %q", r["effort"], tc.wantEffort)
			}
		})
	}
}

// An unverified organization gets a 400 for the summary. The send goes
// again without it and succeeds, and the driver stops asking.
func TestSend_Responses_SummaryRefusedRetriesWithoutAndRemembers(t *testing.T) {
	srv, bodies := responsesServer(t, func(_ int, body map[string]json.RawMessage) bool {
		return strings.Contains(string(body["reasoning"]), "summary")
	})
	p := responsesDriver(t, srv.URL)

	chunks := sendThinking(t, p, "gpt-5", providers.ThinkingEffortMedium)
	if msg, bad := hasError(chunks); bad {
		t.Fatalf("the retry should hide the refusal, got: %s", msg)
	}
	if len(chunks) == 0 || chunks[len(chunks)-1].Type != providers.ChunkDone {
		t.Errorf("the retried send did not finish with done: %+v", chunks)
	}
	got := bodies()
	if len(got) != 2 {
		t.Fatalf("sent %d requests, want 2 (with summary, then without)", len(got))
	}
	if r := reasoningOf(t, got[0]); r["summary"] != "auto" {
		t.Errorf("first attempt reasoning = %v, want summary auto", r)
	}
	r := reasoningOf(t, got[1])
	if _, asked := r["summary"]; asked {
		t.Errorf("the retry still asks for a summary: %v", r)
	}
	if r["effort"] != "medium" {
		t.Errorf("the retry lost the effort: %v", r)
	}
	// Everything but the summary is the same request.
	for k, v := range got[0] {
		if k != "reasoning" && string(got[1][k]) != string(v) {
			t.Errorf("the retry changed %s: %s -> %s", k, v, got[1][k])
		}
	}

	// The next send on this driver doesn't pay for a doomed request.
	if msg, bad := hasError(sendThinking(t, p, "gpt-5", providers.ThinkingEffortMedium)); bad {
		t.Fatalf("second send failed: %s", msg)
	}
	got = bodies()
	if len(got) != 3 {
		t.Fatalf("sent %d requests after the second send, want 3", len(got))
	}
	if _, asked := reasoningOf(t, got[2])["summary"]; asked {
		t.Error("the driver asked for a summary again after being refused")
	}
}

// An endpoint that keeps failing with the same message gets one retry.
func TestSend_Responses_SummaryRetryFiresOnce(t *testing.T) {
	srv, bodies := responsesServer(t, func(int, map[string]json.RawMessage) bool { return true })
	chunks := sendThinking(t, responsesDriver(t, srv.URL), "gpt-5", providers.ThinkingEffortMedium)
	if _, bad := hasError(chunks); !bad {
		t.Error("a persistent refusal must reach the consumer")
	}
	if n := len(bodies()); n != 2 {
		t.Errorf("sent %d requests, want 2", n)
	}
}

// Any other 400 is not retried: it goes straight to the consumer.
func TestSend_Responses_OtherErrorsAreNotRetried(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Unsupported value: 'xhigh' is not supported with this model.","type":"invalid_request_error","param":"reasoning.effort","code":"unsupported_value"}}`))
	}))
	defer srv.Close()
	chunks := sendThinking(t, responsesDriver(t, srv.URL), "gpt-5", providers.ThinkingEffortXHigh)
	msg, bad := hasError(chunks)
	if !bad || !strings.Contains(msg, "xhigh") {
		t.Errorf("want the provider's own error, got %q", msg)
	}
	if calls != 1 {
		t.Errorf("sent %d requests, want 1", calls)
	}
}

// Plan usage goes through the same path: the summary is requested, and a
// refusal there costs one retry, not the send.
func TestPlanUsage_SummaryRequestedAndRefusalSurvived(t *testing.T) {
	srv, bodies := responsesServer(t, func(n int, _ map[string]json.RawMessage) bool { return n == 1 })
	chunks := sendThinking(t, planDriver(t, srv.URL), "gpt-5", providers.ThinkingEffortHigh)
	if msg, bad := hasError(chunks); bad {
		t.Fatalf("plan send failed: %s", msg)
	}
	got := bodies()
	if len(got) != 2 {
		t.Fatalf("sent %d requests, want 2", len(got))
	}
	if r := reasoningOf(t, got[0]); r["summary"] != "auto" {
		t.Errorf("plan request reasoning = %v, want summary auto", r)
	}
	for i, body := range got {
		if string(body["store"]) != "false" {
			t.Errorf("request %d: store = %s, want false on every plan attempt", i+1, body["store"])
		}
		if _, ok := body["temperature"]; ok {
			t.Errorf("request %d carries temperature", i+1)
		}
	}
}

// scriptedStream plays back events, then fails.
type scriptedStream struct {
	events []responses.ResponseStreamEventUnion
	i      int
	err    error
}

func (s *scriptedStream) Next() bool {
	if s.i >= len(s.events) {
		return false
	}
	s.i++
	return true
}
func (s *scriptedStream) Current() responses.ResponseStreamEventUnion { return s.events[s.i-1] }
func (s *scriptedStream) Err() error                                  { return s.err }
func (s *scriptedStream) Close() error                                { return nil }

// A retry replays the whole request. Once text has reached the consumer
// that would duplicate it, so a failure after output is terminal even when
// its message looks like a summary refusal.
func TestPumpAttempt_NoRetryOnceOutputHasStreamed(t *testing.T) {
	d := &Driver{}
	refusal := errors.New("reasoning.summary is not supported")
	always := func(error) bool { return true }

	var delta responses.ResponseStreamEventUnion
	if err := json.Unmarshal([]byte(`{"type":"response.output_text.delta","delta":"partial"}`), &delta); err != nil {
		t.Fatal(err)
	}
	out := make(chan providers.Chunk, 8)
	if d.pumpAttempt(context.Background(), &scriptedStream{events: []responses.ResponseStreamEventUnion{delta}, err: refusal}, out, always) {
		t.Fatal("asked for a retry after text had streamed")
	}
	close(out)
	var types []providers.ChunkType
	for c := range out {
		types = append(types, c.Type)
	}
	if len(types) != 2 || types[0] != providers.ChunkText || types[1] != providers.ChunkError {
		t.Errorf("chunks = %v, want the text then the error", types)
	}

	// The same failure before any output is the retriable case, and
	// nothing is emitted for it.
	out = make(chan providers.Chunk, 8)
	if !d.pumpAttempt(context.Background(), &scriptedStream{err: refusal}, out, always) {
		t.Fatal("no retry for a refusal before any output")
	}
	if len(out) != 0 {
		t.Errorf("emitted %d chunks for an attempt that will be retried", len(out))
	}
}

func TestIsReasoningSummaryRejection(t *testing.T) {
	for _, m := range []string{
		`POST "https://api.openai.com/v1/responses": 400 Bad Request {"message":"Your organization must be verified to generate reasoning summaries.","param":"reasoning.summary"}`,
		"Unsupported parameter: 'reasoning.summary' is not supported with this model.",
		"unknown field reasoning.summary",
	} {
		if !isReasoningSummaryRejection(errors.New(m)) {
			t.Errorf("not recognised as a summary rejection: %q", m)
		}
	}
	for _, m := range []string{
		"Unsupported value: 'xhigh' is not supported with this model. param: reasoning.effort",
		"Unsupported parameter: 'reasoning' is not supported with this model.",
		"context deadline exceeded",
		"subscription_sharing_usage_limit_exceeded",
	} {
		if isReasoningSummaryRejection(errors.New(m)) {
			t.Errorf("wrongly recognised as a summary rejection: %q", m)
		}
	}
	if isReasoningSummaryRejection(nil) {
		t.Error("nil is not a summary rejection")
	}
}
