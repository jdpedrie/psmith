package claudesdk

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestQueryWithTransport_RequiresATransport(t *testing.T) {
	t.Parallel()
	it, err := QueryWithTransport(context.Background(), "hi", nil)
	if it != nil || err == nil || err.Error() != "transport is required" {
		t.Errorf("got %v, %v", it, err)
	}
	it, err = queryWithTransportAndOptions(context.Background(), "hi", nil, NewOptions())
	if it != nil || err == nil || err.Error() != "transport is required" {
		t.Errorf("got %v, %v", it, err)
	}
}

func TestQueryIterator_ConnectsLazilyAndStreams(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMock()
	it, err := QueryWithTransport(ctx, "what is 2+2", m, WithModel("opus"))
	if err != nil {
		t.Fatal(err)
	}
	if connects, _, _ := m.counts(); connects != 0 {
		t.Fatal("transport connected before the first Next")
	}

	first := &AssistantMessage{Model: "m"}
	m.msgs <- first
	m.msgs <- &ResultMessage{SessionID: "s"}
	close(m.msgs)

	msg, err := it.Next(ctx)
	if err != nil || msg != Message(first) {
		t.Fatalf("Next=%v, %v", msg, err)
	}
	want := []StreamMessage{{Type: "request", Message: &UserMessage{Content: "what is 2+2"}}}
	if got := m.sentMessages(); !reflect.DeepEqual(got, want) {
		t.Errorf("sent=%+v\nwant %+v", got, want)
	}

	msg, err = it.Next(ctx)
	if r, ok := msg.(*ResultMessage); err != nil || !ok || r.SessionID != "s" {
		t.Fatalf("Next=%v, %v", msg, err)
	}
	for i := 0; i < 2; i++ {
		if msg, err := it.Next(ctx); msg != nil || !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("Next at end of stream=%v, %v", msg, err)
		}
	}
	if connects, _, _ := m.counts(); connects != 1 || len(m.sentMessages()) != 1 {
		t.Errorf("connects=%d sends=%d, want one of each", connects, len(m.sentMessages()))
	}
}

func TestQueryIterator_StartFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	m := newMock()
	m.connectErr = errors.New("spawn failed")
	it, _ := QueryWithTransport(ctx, "hi", m)
	_, err := it.Next(ctx)
	if !errors.Is(err, m.connectErr) {
		t.Errorf("err=%v", err)
	}
	wantErr(t, "Next", err, "failed to connect transport")
	if len(m.sentMessages()) != 0 {
		t.Error("prompt sent over a transport that failed to connect")
	}

	m = newMock()
	m.sendErr = errors.New("pipe closed")
	it, _ = QueryWithTransport(ctx, "hi", m)
	_, err = it.Next(ctx)
	if !errors.Is(err, m.sendErr) {
		t.Errorf("err=%v", err)
	}
	wantErr(t, "Next", err, "failed to send message")
}

func TestQueryIterator_Errors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("buffered messages are delivered before an error", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		boom := errors.New("decode failed")
		first := &AssistantMessage{}
		m.msgs <- first
		m.errs <- boom
		it, _ := QueryWithTransport(ctx, "hi", m)
		if msg, err := it.Next(ctx); err != nil || msg != Message(first) {
			t.Fatalf("Next=%v, %v", msg, err)
		}
		if _, err := it.Next(ctx); !errors.Is(err, boom) {
			t.Errorf("err=%v", err)
		}
		m.msgs <- &AssistantMessage{}
		if _, err := it.Next(ctx); !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("iterator reopened after an error: %v", err)
		}
	})

	// The transport closes its error channel when the process ends; that
	// must not be mistaken for an error or cut off the remaining messages.
	t.Run("closed error channel", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		close(m.errs)
		it, _ := QueryWithTransport(ctx, "hi", m)
		done := make(chan struct{})
		var msg Message
		var err error
		go func() {
			defer close(done)
			msg, err = it.Next(ctx)
		}()
		m.waitSend(t)
		last := &ResultMessage{SessionID: "late"}
		m.msgs <- last
		<-done
		if err != nil || msg != Message(last) {
			t.Fatalf("Next=%v, %v", msg, err)
		}
		close(m.msgs)
		if _, err := it.Next(ctx); !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("err=%v", err)
		}
	})

	t.Run("transport without an error channel", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		m.nilErrs = true
		it, _ := QueryWithTransport(ctx, "hi", m)
		done := make(chan struct{})
		var msg Message
		var err error
		go func() {
			defer close(done)
			msg, err = it.Next(ctx)
		}()
		m.waitSend(t)
		only := &AssistantMessage{Model: "m"}
		m.msgs <- only
		<-done
		if err != nil || msg != Message(only) {
			t.Fatalf("Next=%v, %v", msg, err)
		}
		close(m.msgs)
		if _, err := it.Next(ctx); !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("err=%v", err)
		}
	})

	for name, nilErrs := range map[string]bool{"stream ends while waiting": false, "stream ends while waiting, no error channel": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMock()
			m.nilErrs = nilErrs
			it, _ := QueryWithTransport(ctx, "hi", m)
			done := make(chan error, 1)
			go func() {
				_, err := it.Next(ctx)
				done <- err
			}()
			m.waitSend(t)
			close(m.msgs)
			if err := <-done; !errors.Is(err, ErrNoMoreMessages) {
				t.Errorf("err=%v", err)
			}
		})
	}

	// The iterator is bound to the context the query was created with.
	t.Run("query context cancelled", func(t *testing.T) {
		t.Parallel()
		qctx, cancel := context.WithCancel(ctx)
		m := newMock()
		it, _ := QueryWithTransport(qctx, "hi", m)
		cancel()
		if _, err := it.Next(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("err=%v", err)
		}
		if _, err := it.Next(ctx); !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("err=%v", err)
		}
	})
}

func TestQueryIterator_Close(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMock()
	m.closeErr = errors.New("kill failed")
	m.msgs <- &AssistantMessage{}
	it, _ := QueryWithTransport(ctx, "hi", m)

	if err := it.Close(); !errors.Is(err, m.closeErr) {
		t.Errorf("Close err=%v, want the transport's", err)
	}
	if err := it.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, closes, _ := m.counts(); closes != 1 {
		t.Errorf("transport closed %d times", closes)
	}
	if msg, err := it.Next(ctx); msg != nil || !errors.Is(err, ErrNoMoreMessages) {
		t.Errorf("Next after Close=%v, %v", msg, err)
	}
	if connects, _, _ := m.counts(); connects != 0 {
		t.Error("Next after Close connected the transport")
	}
}

func TestResolveCLIPath(t *testing.T) {
	explicit := "/opt/custom/claude"
	got, err := resolveCLIPath(NewOptions(WithCLIPath(explicit)))
	if err != nil || got != explicit {
		t.Errorf("explicit path: %q, %v", got, err)
	}

	orig := findCLI
	t.Cleanup(func() { findCLI = orig })

	findCLI = func() (string, error) { return "/discovered/claude", nil }
	for name, opts := range map[string]*Options{
		"nil options": nil,
		"no path":     NewOptions(),
		"empty path":  NewOptions(WithCLIPath("")),
	} {
		got, err := resolveCLIPath(opts)
		if err != nil || got != "/discovered/claude" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}

	findCLI = func() (string, error) { return "", NewCLINotFoundError("", "Claude Code not found") }
	it, err := Query(context.Background(), "hi")
	if it != nil || !IsCLINotFoundError(err) {
		t.Errorf("Query without a CLI: %v, %v", it, err)
	}
	wantErr(t, "Query", err, "failed to create query transport")

	err = NewClient().Connect(context.Background())
	if !IsCLINotFoundError(err) {
		t.Errorf("Connect without a CLI: %v", err)
	}
	wantErr(t, "Connect", err, "claude CLI not found")

	err = WithClient(context.Background(), func(Client) error {
		t.Error("callback ran without a CLI")
		return nil
	})
	wantErr(t, "WithClient", err, "failed to connect client")
}
