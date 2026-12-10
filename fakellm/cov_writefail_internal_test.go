package fakellm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// failAfter accepts n writes, then fails every later one, counting attempts.
type failAfter struct {
	n        int
	attempts int
	flushes  int
	buf      strings.Builder
}

func (f *failAfter) Write(p []byte) (int, error) {
	f.attempts++
	if f.attempts > f.n {
		return 0, errors.New("client gone")
	}
	return f.buf.Write(p)
}

func (f *failAfter) Flush() { f.flushes++ }

func fullScript() Script {
	return Script{
		Events: []Event{
			{Type: EventText, Text: "a"},
			{Type: EventThinking, Text: "b"},
			{Type: EventToolUseStart, ToolName: "t", ToolID: "id"},
			{Type: EventToolUseDelta, ToolInput: json.RawMessage(`{}`)},
			{Type: EventToolUseEnd, ToolName: "t", ToolID: "id"},
		},
		Usage: &Usage{InputTokens: 1, OutputTokens: 1},
	}
}

// Once a write fails the Anthropic and Responses emitters stop: exactly one
// failed attempt, no further writes, and no flush for the failed event.
func TestEmitters_StopAtFirstFailedWrite(t *testing.T) {
	t.Parallel()
	emitters := map[string]func(context.Context, *failAfter, Script){
		"anthropic": func(ctx context.Context, w *failAfter, s Script) { emitAnthropic(ctx, w, w, s) },
		"responses": func(ctx context.Context, w *failAfter, s Script) { emitOpenAIResponses(ctx, w, w, s) },
	}
	for name, emit := range emitters {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			whole := &failAfter{n: 1 << 30}
			emit(t.Context(), whole, fullScript())
			total := whole.attempts
			if total < 5 {
				t.Fatalf("expected a multi-event stream, got %d writes", total)
			}
			for n := 0; n < total; n++ {
				w := &failAfter{n: n}
				emit(t.Context(), w, fullScript())
				if w.attempts != n+1 {
					t.Errorf("fail after %d writes: %d attempts, want %d", n, w.attempts, n+1)
				}
				if w.flushes != n {
					t.Errorf("fail after %d writes: %d flushes, want %d", n, w.flushes, n)
				}
				if !strings.HasPrefix(whole.buf.String(), w.buf.String()) {
					t.Errorf("fail after %d writes: output is not a prefix of the full stream", n)
				}
			}
		})
	}
}

// The Chat emitter keeps going after a failed chunk but never flushes one.
func TestEmitOpenAIChat_FailedChunkIsNotFlushed(t *testing.T) {
	t.Parallel()
	w := &failAfter{n: 0}
	emitOpenAIChat(t.Context(), w, w, Script{Error: &ErrorSpec{Message: "x"}})
	if w.attempts != 1 || w.flushes != 0 {
		t.Errorf("attempts=%d flushes=%d want 1, 0", w.attempts, w.flushes)
	}
}

// Payloads json.Marshal rejects degrade to an empty object so the stream
// stays parseable.
func TestWriters_UnmarshalablePayloadBecomesEmptyObject(t *testing.T) {
	t.Parallel()
	bad := map[string]any{"c": make(chan int)}

	w := &failAfter{n: 10}
	if !writeAnthropicEvent(w, w, "ping", bad) {
		t.Fatal("writeAnthropicEvent reported failure")
	}
	if got := w.buf.String(); got != "event: ping\ndata: {}\n\n" {
		t.Errorf("anthropic=%q", got)
	}

	w = &failAfter{n: 10}
	if !writeOAResponsesEvent(w, w, "ping", bad) {
		t.Fatal("writeOAResponsesEvent reported failure")
	}
	if got := w.buf.String(); got != "event: ping\ndata: {}\n\n" {
		t.Errorf("responses=%q", got)
	}

	w = &failAfter{n: 10}
	writeChatChunk(w, w, bad)
	if got := w.buf.String(); got != "data: {}\n\n" {
		t.Errorf("chat=%q", got)
	}
}

type plainWriter struct{ rec *httptest.ResponseRecorder }

func (p plainWriter) Header() http.Header         { return p.rec.Header() }
func (p plainWriter) Write(b []byte) (int, error) { return p.rec.Write(b) }
func (p plainWriter) WriteHeader(code int)        { p.rec.WriteHeader(code) }

type errBody struct{}

func (errBody) Read([]byte) (int, error) { return 0, errors.New("torn") }
func (errBody) Close() error             { return nil }

func TestHandle_RejectsUnstreamableWriterBadBodyAndUnknownFlavor(t *testing.T) {
	t.Parallel()

	s := &Server{flavor: FlavorAnthropic}
	s.Enqueue(Script{})
	rec := httptest.NewRecorder()
	s.handle(plainWriter{rec}, httptest.NewRequest("POST", "/x", strings.NewReader("{}")))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "not a Flusher") {
		t.Errorf("non-flusher: code=%d body=%q", rec.Code, rec.Body.String())
	}

	s = &Server{flavor: FlavorAnthropic}
	s.Enqueue(Script{})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/x", nil)
	req.Body = errBody{}
	s.handle(rec, req)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "read body") {
		t.Errorf("bad body: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if len(s.Requests()) != 0 || s.QueueLen() != 1 {
		t.Errorf("an unreadable request must not be recorded or consume a script: reqs=%d queue=%d", len(s.Requests()), s.QueueLen())
	}

	s = &Server{flavor: Flavor(42)}
	s.Enqueue(Script{Events: []Event{{Type: EventText, Text: "x"}}})
	rec = httptest.NewRecorder()
	s.handle(rec, httptest.NewRequest("POST", "/x", strings.NewReader("{}")))
	if !strings.Contains(rec.Body.String(), "unknown flavor 42") {
		t.Errorf("unknown flavor body=%q", rec.Body.String())
	}
}
