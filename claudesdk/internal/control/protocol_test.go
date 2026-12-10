package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// guard bounds every blocking wait so a broken protocol fails the test instead
// of hanging it. No test relies on it elapsing.
const guard = 10 * time.Second

type fakeTransport struct {
	in     chan []byte
	writes chan map[string]any

	mu        sync.Mutex
	writeErr  error
	readCalls int
	badFrames []string
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{
		in:     make(chan []byte, 256),
		writes: make(chan map[string]any, 256),
	}
}

func (f *fakeTransport) Write(_ context.Context, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	// The CLI reads JSON lines: exactly one newline, at the end.
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.Count(data, []byte("\n")) != 1 {
		f.badFrames = append(f.badFrames, string(data))
		return nil
	}
	var msg map[string]any
	if err := json.Unmarshal(data, &msg); err != nil {
		f.badFrames = append(f.badFrames, string(data))
		return nil
	}
	f.writes <- msg
	return nil
}

func (f *fakeTransport) Read(_ context.Context) <-chan []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readCalls++
	return f.in
}

func (f *fakeTransport) Close() error { return nil }

func (f *fakeTransport) failWrites(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeErr = err
}

func newStarted(t *testing.T, opts ...ProtocolOption) (*Protocol, *fakeTransport) {
	t.Helper()
	ft := newFakeTransport()
	p := NewProtocol(ft, opts...)
	if err := p.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		ft.mu.Lock()
		defer ft.mu.Unlock()
		if len(ft.badFrames) > 0 {
			t.Errorf("writes that were not a single JSON line: %q", ft.badFrames)
		}
	})
	return p, ft
}

func (f *fakeTransport) deliver(t *testing.T, msg any) {
	t.Helper()
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal incoming: %v", err)
	}
	f.in <- data
}

func (f *fakeTransport) nextWrite(t *testing.T) map[string]any {
	t.Helper()
	select {
	case msg := <-f.writes:
		return msg
	case <-time.After(guard):
		t.Fatal("no write arrived")
		return nil
	}
}

func (f *fakeTransport) assertNoWrites(t *testing.T) {
	t.Helper()
	select {
	case msg := <-f.writes:
		t.Fatalf("unexpected write: %v", msg)
	default:
	}
}

func nextStream(t *testing.T, p *Protocol) map[string]any {
	t.Helper()
	select {
	case msg, ok := <-p.ReceiveMessages():
		if !ok {
			t.Fatal("stream closed")
		}
		return msg
	case <-time.After(guard):
		t.Fatal("no stream message arrived")
		return nil
	}
}

func wantStreamClosed(t *testing.T, p *Protocol) {
	t.Helper()
	select {
	case msg, ok := <-p.ReceiveMessages():
		if ok {
			t.Fatalf("stream delivered %v, want it closed", msg)
		}
	default:
		t.Fatal("stream still open after Close")
	}
}

// syncLoop delivers a marker message and waits for it on the stream. The read loop
// is sequential, so everything delivered earlier has been fully handled.
func syncLoop(t *testing.T, p *Protocol, ft *fakeTransport) {
	t.Helper()
	ft.deliver(t, map[string]any{"type": "marker"})
	if got := nextStream(t, p); got["type"] != "marker" {
		t.Fatalf("expected marker on stream, got %v", got)
	}
}

func controlRequest(id string, request map[string]any) map[string]any {
	return map[string]any{"type": "control_request", "request_id": id, "request": request}
}

func successResponse(id string, payload any) map[string]any {
	return map[string]any{
		"type":     "control_response",
		"response": map[string]any{"subtype": "success", "request_id": id, "response": payload},
	}
}

func errorResponse(id, msg string) map[string]any {
	return map[string]any{
		"type":     "control_response",
		"response": map[string]any{"subtype": "error", "request_id": id, "error": msg},
	}
}

// wantReply asserts the envelope of a reply to an incoming control request and
// returns the inner response object.
func wantReply(t *testing.T, got map[string]any, subtype, requestID string) map[string]any {
	t.Helper()
	if got["type"] != "control_response" {
		t.Fatalf("type = %v, want control_response (%v)", got["type"], got)
	}
	resp, ok := got["response"].(map[string]any)
	if !ok {
		t.Fatalf("response missing: %v", got)
	}
	if resp["subtype"] != subtype || resp["request_id"] != requestID {
		t.Fatalf("response = %v, want subtype %q request_id %q", resp, subtype, requestID)
	}
	return resp
}

func wantErrorReply(t *testing.T, got map[string]any, requestID, errMsg string) {
	t.Helper()
	resp := wantReply(t, got, "error", requestID)
	if resp["error"] != errMsg {
		t.Fatalf("error = %q, want %q", resp["error"], errMsg)
	}
	if _, has := resp["response"]; has {
		t.Fatalf("error reply carries a response payload: %v", resp)
	}
}

func wantSuccessPayload(t *testing.T, got map[string]any, requestID string, want map[string]any) {
	t.Helper()
	resp := wantReply(t, got, "success", requestID)
	if !reflect.DeepEqual(resp["response"], any(want)) {
		t.Fatalf("payload = %#v\nwant      %#v", resp["response"], want)
	}
	if _, has := resp["error"]; has {
		t.Fatalf("success reply carries an error: %v", resp)
	}
}

type callResult struct {
	value any
	err   error
}

// sendAsync runs fn in a goroutine and returns the outgoing request the
// protocol wrote plus a channel for the eventual result.
func sendAsync(t *testing.T, ft *fakeTransport, fn func() (any, error)) (map[string]any, <-chan callResult) {
	t.Helper()
	done := make(chan callResult, 1)
	go func() {
		v, err := fn()
		done <- callResult{v, err}
	}()
	return ft.nextWrite(t), done
}

func await(t *testing.T, done <-chan callResult) callResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(guard):
		t.Fatal("call did not return")
		return callResult{}
	}
}

func requestID(t *testing.T, outgoing map[string]any) string {
	t.Helper()
	if outgoing["type"] != "control_request" {
		t.Fatalf("outgoing type = %v, want control_request", outgoing["type"])
	}
	id, _ := outgoing["request_id"].(string)
	if id == "" {
		t.Fatalf("outgoing request has no request_id: %v", outgoing)
	}
	return id
}

func pendingCount(p *Protocol) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.pendingRequests)
}

func TestStartIsIdempotent(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	if err := p.Start(t.Context()); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	syncLoop(t, p, ft)
	// Close waits for every read loop, and each loop calls Read before
	// anything else, so the count is final here.
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if ft.readCalls != 1 {
		t.Fatalf("transport.Read called %d times, want 1", ft.readCalls)
	}
}

func TestCloseLifecycle(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	if p.IsClosed() {
		t.Fatal("new protocol reports closed")
	}
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ft.deliver(t, map[string]any{"type": "assistant", "n": 1})
	if got := nextStream(t, p); got["n"] != float64(1) {
		t.Fatalf("stream message = %v", got)
	}
	if p.IsClosed() {
		t.Fatal("started protocol reports closed")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !p.IsClosed() {
		t.Fatal("IsClosed false after Close")
	}
	wantStreamClosed(t, p)
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestCloseWithoutStart(t *testing.T) {
	t.Parallel()
	p := NewProtocol(newFakeTransport())
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !p.IsClosed() {
		t.Fatal("IsClosed false after Close")
	}
	wantStreamClosed(t, p)
}

func TestReadLoopStopsWhenTransportCloses(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ft.deliver(t, map[string]any{"type": "result"})
	close(ft.in)
	// wg.Wait returns only once the loop has drained the buffered frame and
	// seen the closed channel; the parent context is still live.
	p.wg.Wait()
	if got := nextStream(t, p); got["type"] != "result" {
		t.Fatalf("stream message = %v", got)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadLoopStopsWhenParentContextCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	ft := newFakeTransport()
	p := NewProtocol(ft)
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	p.wg.Wait()
	if p.IsClosed() {
		t.Fatal("cancelling the parent context must not mark the protocol closed")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadLoopSurvivesBadInput(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	ft.in <- []byte("{not json")
	ft.in <- []byte(`[1,2,3]`)
	// Routing errors: malformed control frames.
	ft.deliver(t, map[string]any{"type": "control_response"})
	ft.deliver(t, map[string]any{"type": "control_request"})
	ft.deliver(t, map[string]any{"type": "user", "after": true})
	got := nextStream(t, p)
	if got["type"] != "user" || got["after"] != true {
		t.Fatalf("stream message = %v, want the user message after the bad frames", got)
	}
	ft.assertNoWrites(t)
}

func TestNonControlMessagesAreForwardedInOrder(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	msgs := []map[string]any{
		{"type": "system", "subtype": "init"},
		{"type": "assistant", "message": map[string]any{"role": "assistant"}},
		{"no_type": "still forwarded"},
		{"type": float64(7)},
		{"type": "result", "is_error": false},
	}
	for _, m := range msgs {
		ft.deliver(t, m)
	}
	for i, want := range msgs {
		if got := nextStream(t, p); !reflect.DeepEqual(got, want) {
			t.Fatalf("message %d = %v, want %v", i, got, want)
		}
	}
	ft.assertNoWrites(t)
}

func TestForwardToStreamHonoursContextWhenStreamIsFull(t *testing.T) {
	t.Parallel()
	p := NewProtocol(newFakeTransport())
	for i := range cap(p.messageStream) {
		if err := p.HandleIncomingMessage(t.Context(), map[string]any{"type": "assistant", "i": i}); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := p.HandleIncomingMessage(ctx, map[string]any{"type": "assistant", "i": "overflow"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(p.messageStream) != cap(p.messageStream) {
		t.Fatalf("stream length = %d, want %d", len(p.messageStream), cap(p.messageStream))
	}
}

func TestSendControlRequestSuccess(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	out, done := sendAsync(t, ft, func() (any, error) {
		return p.SendControlRequest(t.Context(), map[string]any{"subtype": "custom", "n": 3}, guard)
	})
	id := requestID(t, out)
	if !strings.HasPrefix(id, "req_1_") || len(id) != len("req_1_")+8 {
		t.Fatalf("request id = %q, want req_1_<8 hex>", id)
	}
	if want := map[string]any{"subtype": "custom", "n": float64(3)}; !reflect.DeepEqual(out["request"], any(want)) {
		t.Fatalf("request = %v, want %v", out["request"], want)
	}
	if pendingCount(p) != 1 {
		t.Fatalf("pending = %d, want 1 while waiting", pendingCount(p))
	}
	ft.deliver(t, successResponse(id, map[string]any{"ok": true}))
	r := await(t, done)
	if r.err != nil {
		t.Fatalf("err = %v", r.err)
	}
	if want := map[string]any{"ok": true}; !reflect.DeepEqual(r.value, any(want)) {
		t.Fatalf("value = %v, want %v", r.value, want)
	}
	if pendingCount(p) != 0 {
		t.Fatalf("pending = %d, want 0 after return", pendingCount(p))
	}
}

func TestSendControlRequestCorrelatesConcurrentRequests(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	outA, doneA := sendAsync(t, ft, func() (any, error) {
		return p.SendControlRequest(t.Context(), map[string]any{"subtype": "a"}, guard)
	})
	outB, doneB := sendAsync(t, ft, func() (any, error) {
		return p.SendControlRequest(t.Context(), map[string]any{"subtype": "b"}, guard)
	})
	idA, idB := requestID(t, outA), requestID(t, outB)
	if idA == idB {
		t.Fatalf("request ids collide: %q", idA)
	}
	if !strings.HasPrefix(idB, "req_2_") {
		t.Fatalf("second id = %q, want req_2_ prefix", idB)
	}
	// Answer in reverse order; each caller must get its own payload.
	ft.deliver(t, successResponse(idB, "for-b"))
	ft.deliver(t, successResponse(idA, "for-a"))
	if r := await(t, doneA); r.err != nil || r.value != "for-a" {
		t.Fatalf("a got (%v, %v)", r.value, r.err)
	}
	if r := await(t, doneB); r.err != nil || r.value != "for-b" {
		t.Fatalf("b got (%v, %v)", r.value, r.err)
	}
}

func TestSendControlRequestErrorResponse(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	out, done := sendAsync(t, ft, func() (any, error) {
		return p.SendControlRequest(t.Context(), map[string]any{"subtype": "x"}, guard)
	})
	ft.deliver(t, errorResponse(requestID(t, out), "model not available"))
	r := await(t, done)
	if r.value != nil {
		t.Fatalf("value = %v, want nil", r.value)
	}
	if r.err == nil || r.err.Error() != "control request error: model not available" {
		t.Fatalf("err = %v", r.err)
	}
}

func TestSendControlRequestIgnoresUnknownRequestID(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	out, done := sendAsync(t, ft, func() (any, error) {
		return p.SendControlRequest(t.Context(), map[string]any{"subtype": "x"}, guard)
	})
	ft.deliver(t, successResponse("req_999_deadbeef", "stale"))
	syncLoop(t, p, ft)
	select {
	case r := <-done:
		t.Fatalf("request resolved by a response for another id: %+v", r)
	default:
	}
	ft.deliver(t, successResponse(requestID(t, out), "mine"))
	if r := await(t, done); r.err != nil || r.value != "mine" {
		t.Fatalf("got (%v, %v), want (mine, nil)", r.value, r.err)
	}
}

func TestSendControlRequestContextCancelled(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	ctx, cancel := context.WithCancel(t.Context())
	_, done := sendAsync(t, ft, func() (any, error) {
		return p.SendControlRequest(ctx, map[string]any{"subtype": "x"}, guard)
	})
	cancel()
	r := await(t, done)
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", r.err)
	}
	if pendingCount(p) != 0 {
		t.Fatalf("pending = %d, want 0", pendingCount(p))
	}
}

func TestSendControlRequestTimeout(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	_, err := p.SendControlRequest(t.Context(), map[string]any{"subtype": "x"}, time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if !strings.HasPrefix(err.Error(), "control request timeout: ") {
		t.Fatalf("err = %q", err)
	}
	if pendingCount(p) != 0 {
		t.Fatalf("pending = %d, want 0", pendingCount(p))
	}
	// A late response for the timed-out request is dropped without disturbing the loop.
	out := ft.nextWrite(t)
	ft.deliver(t, successResponse(requestID(t, out), "late"))
	syncLoop(t, p, ft)
}

func TestSendControlRequestWriteFailure(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	boom := errors.New("pipe closed")
	ft.failWrites(boom)
	_, err := p.SendControlRequest(t.Context(), map[string]any{"subtype": "x"}, guard)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped %v", err, boom)
	}
	if !strings.HasPrefix(err.Error(), "failed to send control request: ") {
		t.Fatalf("err = %q", err)
	}
	if pendingCount(p) != 0 {
		t.Fatalf("pending = %d, want 0", pendingCount(p))
	}
}

func TestSendControlRequestUnmarshalableRequest(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	_, err := p.SendControlRequest(t.Context(), map[string]any{"bad": make(chan int)}, guard)
	if err == nil || !strings.HasPrefix(err.Error(), "failed to marshal control request: ") {
		t.Fatalf("err = %v", err)
	}
	ft.assertNoWrites(t)
	if pendingCount(p) != 0 {
		t.Fatalf("pending = %d, want 0", pendingCount(p))
	}
}

func TestSendControlRequestAfterCloseDoesNotHang(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := p.SendControlRequest(t.Context(), map[string]any{"subtype": "x"}, time.Millisecond)
	if err == nil {
		t.Fatal("request on a closed protocol returned no error")
	}
	if pendingCount(p) != 0 {
		t.Fatalf("pending = %d, want 0", pendingCount(p))
	}
}

func TestHandleControlResponseMalformed(t *testing.T) {
	t.Parallel()
	p := NewProtocol(newFakeTransport())
	tests := []struct {
		name string
		msg  map[string]any
		want string
	}{
		{"no response", map[string]any{"type": "control_response"}, "invalid control response: missing response field"},
		{"response not an object", map[string]any{"type": "control_response", "response": "x"}, "invalid control response: missing response field"},
		{"no request id", map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success"}}, "invalid control response: missing request_id"},
		{"request id not a string", map[string]any{"type": "control_response", "response": map[string]any{"request_id": 4.0}}, "invalid control response: missing request_id"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := p.HandleIncomingMessage(t.Context(), tc.msg)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHandleControlResponseShapes(t *testing.T) {
	t.Parallel()
	p := NewProtocol(newFakeTransport())

	t.Run("error keeps message and drops payload", func(t *testing.T) {
		ch := make(chan *Response, 1)
		p.setPendingRequest("r1", ch)
		msg := map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "error", "request_id": "r1", "error": "nope", "response": "ignored",
		}}
		if err := p.HandleIncomingMessage(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		want := &Response{Subtype: "error", RequestID: "r1", Error: "nope"}
		if got := <-ch; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("error without a string message", func(t *testing.T) {
		ch := make(chan *Response, 1)
		p.setPendingRequest("r2", ch)
		msg := map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "error", "request_id": "r2", "error": 5.0,
		}}
		if err := p.HandleIncomingMessage(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		want := &Response{Subtype: "error", RequestID: "r2"}
		if got := <-ch; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("missing subtype is treated as a payload", func(t *testing.T) {
		ch := make(chan *Response, 1)
		p.setPendingRequest("r3", ch)
		msg := map[string]any{"type": "control_response", "response": map[string]any{
			"request_id": "r3", "response": []any{"a"},
		}}
		if err := p.HandleIncomingMessage(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		want := &Response{RequestID: "r3", Response: []any{"a"}}
		if got := <-ch; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("duplicate response does not block", func(t *testing.T) {
		ch := make(chan *Response, 1)
		p.setPendingRequest("r4", ch)
		for _, payload := range []string{"first", "second"} {
			if err := p.HandleIncomingMessage(t.Context(), successResponse("r4", payload)); err != nil {
				t.Fatal(err)
			}
		}
		if got := <-ch; got.Response != "first" {
			t.Fatalf("got %v, want the first response", got.Response)
		}
		if len(ch) != 0 {
			t.Fatal("second response was queued")
		}
	})
}

func TestInitialize(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	out, done := sendAsync(t, ft, func() (any, error) { return p.Initialize(t.Context()) })
	if want := map[string]any{"subtype": "initialize"}; !reflect.DeepEqual(out["request"], any(want)) {
		t.Fatalf("request = %v, want %v (no hooks key without hooks)", out["request"], want)
	}
	ft.deliver(t, successResponse(requestID(t, out), map[string]any{
		"supported_commands": []any{"interrupt", 42, "set_model"},
		"other":              "ignored",
	}))
	r := await(t, done)
	if r.err != nil {
		t.Fatalf("Initialize: %v", r.err)
	}
	first := r.value.(*InitializeResponse)
	if want := []string{"interrupt", "set_model"}; !reflect.DeepEqual(first.SupportedCommands, want) {
		t.Fatalf("SupportedCommands = %v, want %v", first.SupportedCommands, want)
	}

	again := make(chan callResult, 1)
	go func() {
		v, err := p.Initialize(t.Context())
		again <- callResult{v, err}
	}()
	select {
	case r := <-again:
		if r.err != nil {
			t.Fatalf("second Initialize: %v", r.err)
		}
		if r.value.(*InitializeResponse) != first {
			t.Fatal("second Initialize did not return the cached response")
		}
	case out := <-ft.writes:
		t.Fatalf("second Initialize sent another handshake: %v", out)
	}
	ft.assertNoWrites(t)
}

func TestInitializeToleratesUnexpectedResponseShapes(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]any{
		"null":              nil,
		"string":            "ok",
		"commands not list": map[string]any{"supported_commands": "interrupt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, ft := newStarted(t)
			out, done := sendAsync(t, ft, func() (any, error) { return p.Initialize(t.Context()) })
			ft.deliver(t, successResponse(requestID(t, out), payload))
			r := await(t, done)
			if r.err != nil {
				t.Fatalf("Initialize: %v", r.err)
			}
			if got := r.value.(*InitializeResponse); len(got.SupportedCommands) != 0 {
				t.Fatalf("SupportedCommands = %v, want none", got.SupportedCommands)
			}
		})
	}
}

func TestInitializeTimeout(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t, WithInitTimeout(time.Millisecond))
	resp, err := p.Initialize(t.Context())
	if resp != nil {
		t.Fatalf("resp = %v, want nil", resp)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "initialize failed: ") {
		t.Fatalf("err = %v", err)
	}
	ft.nextWrite(t)

	// A failed handshake is not cached: the next call sends a fresh request.
	p.initTimeout = guard
	out, done := sendAsync(t, ft, func() (any, error) { return p.Initialize(t.Context()) })
	ft.deliver(t, successResponse(requestID(t, out), map[string]any{"supported_commands": []any{"interrupt"}}))
	r := await(t, done)
	if r.err != nil {
		t.Fatalf("retry: %v", r.err)
	}
	if got := r.value.(*InitializeResponse).SupportedCommands; !reflect.DeepEqual(got, []string{"interrupt"}) {
		t.Fatalf("SupportedCommands = %v", got)
	}
}

func TestInitializeErrorResponse(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	out, done := sendAsync(t, ft, func() (any, error) { return p.Initialize(t.Context()) })
	ft.deliver(t, errorResponse(requestID(t, out), "unsupported"))
	r := await(t, done)
	if r.err == nil || r.err.Error() != "initialize failed: control request error: unsupported" {
		t.Fatalf("err = %v", r.err)
	}
	if r.value.(*InitializeResponse) != nil {
		t.Fatalf("resp = %v, want nil", r.value)
	}
}

func TestDefaultInitTimeout(t *testing.T) {
	t.Parallel()
	if p := NewProtocol(newFakeTransport()); p.initTimeout != DefaultInitTimeout || DefaultInitTimeout != 60*time.Second {
		t.Fatalf("initTimeout = %v, DefaultInitTimeout = %v", p.initTimeout, DefaultInitTimeout)
	}
}

func TestSimpleControlRequests(t *testing.T) {
	t.Parallel()
	model := "claude-sonnet-4-5"
	tests := []struct {
		name string
		call func(context.Context, *Protocol) error
		want map[string]any
	}{
		{"interrupt", func(ctx context.Context, p *Protocol) error { return p.Interrupt(ctx) },
			map[string]any{"subtype": "interrupt"}},
		{"set model", func(ctx context.Context, p *Protocol) error { return p.SetModel(ctx, &model) },
			map[string]any{"subtype": "set_model", "model": "claude-sonnet-4-5"}},
		{"reset model", func(ctx context.Context, p *Protocol) error { return p.SetModel(ctx, nil) },
			map[string]any{"subtype": "set_model", "model": nil}},
		{"set permission mode", func(ctx context.Context, p *Protocol) error { return p.SetPermissionMode(ctx, "plan") },
			map[string]any{"subtype": "set_permission_mode", "mode": "plan"}},
		{"rewind files", func(ctx context.Context, p *Protocol) error { return p.RewindFiles(ctx, "msg-uuid-1") },
			map[string]any{"subtype": "rewind_files", "user_message_id": "msg-uuid-1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, ft := newStarted(t)

			out, done := sendAsync(t, ft, func() (any, error) { return nil, tc.call(t.Context(), p) })
			if !reflect.DeepEqual(out["request"], any(tc.want)) {
				t.Fatalf("request = %#v, want %#v", out["request"], tc.want)
			}
			ft.deliver(t, successResponse(requestID(t, out), map[string]any{}))
			if r := await(t, done); r.err != nil {
				t.Fatalf("success: err = %v", r.err)
			}

			out, done = sendAsync(t, ft, func() (any, error) { return nil, tc.call(t.Context(), p) })
			ft.deliver(t, errorResponse(requestID(t, out), "rejected"))
			if r := await(t, done); r.err == nil || r.err.Error() != "control request error: rejected" {
				t.Fatalf("error: err = %v", r.err)
			}
		})
	}
}

func TestIncomingControlRequestMissingRequestField(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	for _, msg := range []map[string]any{
		{"type": "control_request", "request_id": "c1"},
		{"type": "control_request", "request_id": "c1", "request": "nope"},
	} {
		err := p.HandleIncomingMessage(t.Context(), msg)
		if err == nil || err.Error() != "invalid control request: missing request field" {
			t.Fatalf("err = %v", err)
		}
	}
	ft.assertNoWrites(t)
}

func TestIncomingControlRequestUnknownSubtype(t *testing.T) {
	t.Parallel()
	p, ft := newStarted(t)
	ft.deliver(t, controlRequest("c1", map[string]any{"subtype": "from_the_future"}))
	ft.deliver(t, controlRequest("c2", map[string]any{}))
	syncLoop(t, p, ft)

	// The loop keeps serving known subtypes afterwards.
	ft.deliver(t, controlRequest("c3", map[string]any{"subtype": "can_use_tool", "tool_name": "Read"}))
	wantSuccessPayload(t, ft.nextWrite(t), "c3", map[string]any{
		"behavior": "deny", "message": "no permission callback registered",
	})
}

func TestSendErrorResponseWriteFailure(t *testing.T) {
	t.Parallel()
	ft := newFakeTransport()
	p := NewProtocol(ft)
	boom := errors.New("stdin gone")
	ft.failWrites(boom)
	err := p.HandleIncomingMessage(t.Context(), controlRequest("c1", map[string]any{"subtype": "can_use_tool"}))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}
