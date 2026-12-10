package devicetools

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
)

type invokeResult struct {
	out json.RawMessage
	err error
}

// startInvoke runs Invoke in the background and returns the emitted request
// once the call is registered, so the test can answer it as the client would.
func startInvoke(t *testing.T, b *Broker, ctx context.Context, conv uuid.UUID, tool, input string, timeout time.Duration) (Request, <-chan invokeResult) {
	t.Helper()
	emitted := make(chan Request, 1)
	done := make(chan invokeResult, 1)
	go func() {
		out, err := b.Invoke(ctx, conv, tool, json.RawMessage(input), timeout, func(r Request) { emitted <- r })
		done <- invokeResult{out, err}
	}()
	select {
	case req := <-emitted:
		return req, done
	case <-time.After(5 * time.Second):
		t.Fatal("Invoke never emitted its request")
		return Request{}, nil
	}
}

func TestCompletionHook_ReceivesSuccess(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	events := make(chan CompletionEvent, 1)
	b.SetCompletionHook(func(ev CompletionEvent) { events <- ev })
	conv := uuid.New()

	req, done := startInvoke(t, b, context.Background(), conv, "reminders_list", `{"list":"Home"}`, time.Minute)
	if err := b.Respond(conv, req.CallID, Response{Output: json.RawMessage(`{"reminders":[]}`)}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if r := <-done; r.err != nil || string(r.out) != `{"reminders":[]}` {
		t.Fatalf("Invoke = (%s, %v)", r.out, r.err)
	}

	ev := <-events
	if ev.CallID != req.CallID || ev.ConversationID != conv || ev.ToolName != "reminders_list" {
		t.Errorf("event identifies the wrong call: %+v", ev)
	}
	if ev.Status != "ok" || ev.ErrorMessage != "" || string(ev.Input) != `{"list":"Home"}` || string(ev.Output) != `{"reminders":[]}` {
		t.Errorf("event payload = %+v", ev)
	}
	if !ev.InvokedAt.Equal(req.IssuedAt) || ev.CompletedAt.Before(ev.InvokedAt) {
		t.Errorf("timestamps: invoked %v (issued %v), completed %v", ev.InvokedAt, req.IssuedAt, ev.CompletedAt)
	}
}

func TestCompletionHook_ReceivesClientError(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	events := make(chan CompletionEvent, 1)
	b.SetCompletionHook(func(ev CompletionEvent) { events <- ev })
	conv := uuid.New()

	req, done := startInvoke(t, b, context.Background(), conv, "calendar_list_events", `{}`, time.Minute)
	if err := b.Respond(conv, req.CallID, Response{Error: "calendar access denied"}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if r := <-done; r.err == nil {
		t.Fatal("a client-reported failure must come back as an error")
	}
	if ev := <-events; ev.Status != "error" || ev.ErrorMessage != "calendar access denied" || ev.Output != nil {
		t.Errorf("event = %+v", ev)
	}
}

func TestCompletionHook_ReceivesTimeout(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	events := make(chan CompletionEvent, 1)
	b.SetCompletionHook(func(ev CompletionEvent) { events <- ev })
	ctx, cancel := context.WithCancel(context.Background())
	conv := uuid.New()

	req, done := startInvoke(t, b, ctx, conv, "health_query", `{}`, time.Minute)
	cancel()
	if r := <-done; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("Invoke err = %v, want context.Canceled", r.err)
	}
	if ev := <-events; ev.Status != "timeout" || ev.ErrorMessage == "" || ev.CallID != req.CallID {
		t.Errorf("event = %+v", ev)
	}
	// The abandoned call is gone: a late client answer has nowhere to land.
	if err := b.Respond(conv, req.CallID, Response{Output: json.RawMessage(`{}`)}); !errors.Is(err, ErrCallNotFound) {
		t.Errorf("late Respond: err = %v, want ErrCallNotFound", err)
	}
	if _, ok := b.Snapshot(req.CallID); ok {
		t.Error("an abandoned call is still listed as pending")
	}
}

// Audit logging is best-effort: a hook that panics must not fail the tool call.
func TestCompletionHook_PanicDoesNotBreakTheCall(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	b.SetCompletionHook(func(CompletionEvent) { panic("audit table missing") })
	conv := uuid.New()

	req, done := startInvoke(t, b, context.Background(), conv, "reminders_list", `{}`, time.Minute)
	if err := b.Respond(conv, req.CallID, Response{Output: json.RawMessage(`"fine"`)}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if r := <-done; r.err != nil || string(r.out) != `"fine"` {
		t.Errorf("Invoke = (%s, %v), want the client's output despite the panicking hook", r.out, r.err)
	}
}

func TestCompletionHook_NilDropsTheHook(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	calls := make(chan CompletionEvent, 2)
	b.SetCompletionHook(func(ev CompletionEvent) { calls <- ev })
	b.SetCompletionHook(nil)
	conv := uuid.New()

	req, done := startInvoke(t, b, context.Background(), conv, "reminders_list", `{}`, time.Minute)
	if err := b.Respond(conv, req.CallID, Response{Output: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	<-done
	if len(calls) != 0 {
		t.Error("a hook replaced with nil was still called")
	}
}

func TestRespond_SecondAnswerIsNotFound(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	conv := uuid.New()
	req, done := startInvoke(t, b, context.Background(), conv, "reminders_list", `{}`, time.Minute)

	if err := b.Respond(conv, req.CallID, Response{Output: json.RawMessage(`1`)}); err != nil {
		t.Fatalf("first Respond: %v", err)
	}
	if err := b.Respond(conv, req.CallID, Response{Output: json.RawMessage(`2`)}); !errors.Is(err, ErrCallNotFound) {
		t.Errorf("second Respond: err = %v, want ErrCallNotFound", err)
	}
	if r := <-done; string(r.out) != `1` {
		t.Errorf("Invoke returned %s, want the first answer", r.out)
	}
}

func TestSnapshot_UnknownCall(t *testing.T) {
	t.Parallel()
	if snap, ok := NewBroker().Snapshot(uuid.New()); ok || snap != (PendingSnapshot{}) {
		t.Errorf("unknown call returned (%+v, %v)", snap, ok)
	}
}

func TestCatalog_NamesSortedAndComplete(t *testing.T) {
	t.Parallel()
	names := Names()
	if len(names) != len(catalog) {
		t.Fatalf("Names() returned %d of %d catalog tools", len(names), len(catalog))
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("Names() not sorted: %v", names)
	}
	for _, n := range names {
		if Find(n) == nil {
			t.Errorf("Names() lists %q, which Find can't resolve", n)
		}
	}
}

func TestCatalog_FindReturnsACopy(t *testing.T) {
	t.Parallel()
	first := Find("calendar_list_events")
	if first == nil {
		t.Fatal("calendar_list_events missing from the catalog")
	}
	original := first.Description
	first.Description = "mutated by a caller"
	if got := Find("calendar_list_events").Description; got != original {
		t.Errorf("mutating a Find result changed the catalog: %q", got)
	}
}

func TestRegistry_AttributesAreCopiedAndClearForgets(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	user, conv := uuid.New(), uuid.New()

	if got := r.Attributes(user, conv); got != nil {
		t.Errorf("unregistered Attributes = %v, want nil", got)
	}

	r.Register(user, conv, []string{"reminders_list"}, map[string]string{"os": "macOS"})
	r.Attributes(user, conv)["os"] = "tampered"
	r.SupportedSet(user, conv)["injected_tool"] = struct{}{}
	if got := r.Attributes(user, conv)["os"]; got != "macOS" {
		t.Errorf("caller mutation leaked into the registry: os = %q", got)
	}
	if r.Supports(user, conv, "injected_tool") {
		t.Error("caller mutation of SupportedSet leaked into the registry")
	}

	other := uuid.New()
	r.Register(user, other, []string{"reminders_list"}, nil)
	r.Clear(user, conv)
	if r.Supports(user, conv, "reminders_list") || r.Attributes(user, conv) != nil {
		t.Error("Clear left the entry behind")
	}
	if !r.Supports(user, other, "reminders_list") {
		t.Error("Clear removed another conversation's registration")
	}
}
