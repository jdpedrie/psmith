package claudesdk

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/claudesdk/internal/shared"
)

func connected(t *testing.T, m *mockTransport, opts ...Option) Client {
	t.Helper()
	c := NewClientWithTransport(m, opts...)
	if err := c.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return c
}

func wantErr(t *testing.T, name string, err error, substr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Errorf("%s: err=%v, want it to contain %q", name, err, substr)
	}
}

func TestClient_NotConnected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMock()
	c := NewClientWithTransport(m)
	model := "opus"

	wantErr(t, "Query", c.Query(ctx, "hi"), "client not connected")
	wantErr(t, "QueryWithSession", c.QueryWithSession(ctx, "hi", "s"), "client not connected")
	wantErr(t, "QueryStream", c.QueryStream(ctx, make(chan StreamMessage)), "client not connected")
	wantErr(t, "Interrupt", c.Interrupt(ctx), "client not connected")
	wantErr(t, "SetModel", c.SetModel(ctx, &model), "client not connected")
	wantErr(t, "SetPermissionMode", c.SetPermissionMode(ctx, PermissionModePlan), "client not connected")
	wantErr(t, "RewindFiles", c.RewindFiles(ctx, "u1"), "client not connected")
	_, err := c.GetServerInfo(ctx)
	wantErr(t, "GetServerInfo", err, "client not connected")

	if _, ok := <-c.ReceiveMessages(ctx); ok {
		t.Error("ReceiveMessages returned an open channel")
	}
	if it := c.ReceiveResponse(ctx); it != nil {
		t.Errorf("ReceiveResponse=%v, want nil", it)
	}
	if issues := c.GetStreamIssues(); issues != nil {
		t.Errorf("issues=%v", issues)
	}
	if stats := c.GetStreamStats(); !reflect.DeepEqual(stats, StreamStats{}) {
		t.Errorf("stats=%+v", stats)
	}
	if err := c.Disconnect(); err != nil {
		t.Errorf("Disconnect: %v", err)
	}
	if connects, closes, _ := m.counts(); connects != 0 || closes != 0 || len(m.sentMessages()) != 0 {
		t.Errorf("transport touched before Connect: connects=%d closes=%d", connects, closes)
	}
}

func TestClient_CancelledContext(t *testing.T) {
	t.Parallel()
	ctx := cancelledContext()
	model := "opus"

	m := newMock()
	if err := NewClientWithTransport(m).Connect(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Connect: %v", err)
	}
	if connects, _, _ := m.counts(); connects != 0 {
		t.Error("transport connected under a cancelled context")
	}

	c := connected(t, m)
	for name, err := range map[string]error{
		"Query":             c.Query(ctx, "hi"),
		"Interrupt":         c.Interrupt(ctx),
		"SetModel":          c.SetModel(ctx, &model),
		"SetPermissionMode": c.SetPermissionMode(ctx, PermissionModePlan),
		"RewindFiles":       c.RewindFiles(ctx, "u1"),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err=%v, want context.Canceled", name, err)
		}
	}
	if _, _, interrupts := m.counts(); interrupts != 0 || len(m.sentMessages()) != 0 || m.model != nil || m.mode != "" || m.rewound != "" {
		t.Error("a cancelled call reached the transport")
	}

	ran := false
	fn := func(Client) error { ran = true; return nil }
	if err := WithClient(ctx, fn); !errors.Is(err, context.Canceled) {
		t.Errorf("WithClient: %v", err)
	}
	if err := WithClientTransport(ctx, newMock(), fn); !errors.Is(err, context.Canceled) {
		t.Errorf("WithClientTransport: %v", err)
	}
	if ran {
		t.Error("callback ran under a cancelled context")
	}
}

func TestClient_ValidateOptions(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	allow := func(context.Context, string, map[string]any, ToolPermissionContext) (PermissionResult, error) {
		return NewPermissionResultAllow(), nil
	}

	cases := []struct {
		name    string
		opts    []Option
		wantErr string
	}{
		{"defaults", nil, ""},
		{"existing cwd", []Option{WithCwd(t.TempDir())}, ""},
		{"missing cwd", []Option{WithCwd(missing)}, "invalid configuration: working directory does not exist: " + missing},
		{"negative max turns", []Option{WithMaxTurns(-1)}, "max_turns must be non-negative, got: -1"},
		{"zero max turns", []Option{WithMaxTurns(0)}, ""},
		{"unknown permission mode", []Option{WithPermissionMode("yolo")}, "invalid permission mode: yolo"},
		{"default mode", []Option{WithPermissionMode(PermissionModeDefault)}, ""},
		{"acceptEdits mode", []Option{WithPermissionMode(PermissionModeAcceptEdits)}, ""},
		{"plan mode", []Option{WithPermissionMode(PermissionModePlan)}, ""},
		{"bypass mode", []Option{WithPermissionMode(PermissionModeBypassPermissions)}, ""},
		{"permission callback", []Option{WithCanUseTool(allow)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newMock()
			err := NewClientWithTransport(m, tc.opts...).Connect(context.Background())
			connects, _, _ := m.counts()
			if tc.wantErr == "" {
				if err != nil || connects != 1 {
					t.Errorf("err=%v connects=%d", err, connects)
				}
				return
			}
			wantErr(t, "Connect", err, tc.wantErr)
			if connects != 0 {
				t.Error("transport connected despite invalid options")
			}
		})
	}

	// A permission callback only works when the CLI routes prompts over the
	// control protocol, so the prompt tool defaults to stdio.
	t.Run("permission callback selects the stdio prompt tool", func(t *testing.T) {
		t.Parallel()
		c := connected(t, newMock(), WithCanUseTool(allow)).(*ClientImpl)
		if got := c.options.PermissionPromptToolName; got == nil || *got != "stdio" {
			t.Errorf("PermissionPromptToolName=%v", got)
		}
		c = connected(t, newMock(), WithCanUseTool(allow), WithPermissionPromptToolName("mcp__mine")).(*ClientImpl)
		if got := *c.options.PermissionPromptToolName; got != "mcp__mine" {
			t.Errorf("explicit prompt tool overwritten with %q", got)
		}
		c = connected(t, newMock()).(*ClientImpl)
		if c.options.PermissionPromptToolName != nil {
			t.Error("prompt tool set without a permission callback")
		}
	})

	t.Run("nil options", func(t *testing.T) {
		t.Parallel()
		c := &ClientImpl{customTransport: newMock()}
		if err := c.Connect(context.Background()); err != nil {
			t.Errorf("Connect with nil options: %v", err)
		}
	})
}

func TestClient_ConnectFailure(t *testing.T) {
	t.Parallel()
	m := newMock()
	m.connectErr = errors.New("spawn failed")
	c := NewClientWithTransport(m)
	err := c.Connect(context.Background())
	if !errors.Is(err, m.connectErr) {
		t.Fatalf("err=%v", err)
	}
	wantErr(t, "Connect", err, "failed to connect transport")
	wantErr(t, "Query after failed Connect", c.Query(context.Background(), "x"), "client not connected")
	if err := c.Disconnect(); err != nil {
		t.Errorf("Disconnect after failed Connect: %v", err)
	}
	if _, closes, _ := m.counts(); closes != 0 {
		t.Error("Disconnect closed a transport that never connected")
	}

	err = WithClientTransport(context.Background(), m, func(Client) error {
		t.Error("callback ran although Connect failed")
		return nil
	})
	wantErr(t, "WithClientTransport", err, "failed to connect client")
	if _, closes, _ := m.counts(); closes != 0 {
		t.Error("a transport that never connected was closed")
	}
}

func TestClient_Query(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMock()
	c := connected(t, m)

	if err := c.Query(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	if err := c.QueryWithSession(ctx, "second", "sess-9"); err != nil {
		t.Fatal(err)
	}
	if err := c.QueryWithSession(ctx, "third", ""); err != nil {
		t.Fatal(err)
	}
	want := []StreamMessage{
		{Type: "user", Message: map[string]interface{}{"role": "user", "content": "first"}, SessionID: "default"},
		{Type: "user", Message: map[string]interface{}{"role": "user", "content": "second"}, SessionID: "sess-9"},
		{Type: "user", Message: map[string]interface{}{"role": "user", "content": "third"}, SessionID: "default"},
	}
	if got := m.sentMessages(); !reflect.DeepEqual(got, want) {
		t.Errorf("sent=%+v\nwant %+v", got, want)
	}

	m.sendErr = errors.New("pipe closed")
	if err := c.Query(ctx, "x"); !errors.Is(err, m.sendErr) {
		t.Errorf("send error not returned: %v", err)
	}
}

func TestClient_QueryStream(t *testing.T) {
	t.Parallel()

	t.Run("forwards in order until the channel closes", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		c := connected(t, m)
		in := make(chan StreamMessage)
		if err := c.QueryStream(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"a", "b", "c"} {
			in <- StreamMessage{Type: "user", SessionID: id}
			m.waitSend(t)
		}
		close(in)
		var ids []string
		for _, msg := range m.sentMessages() {
			ids = append(ids, msg.SessionID)
		}
		if !reflect.DeepEqual(ids, []string{"a", "b", "c"}) {
			t.Errorf("sent=%v", ids)
		}
	})

	t.Run("stops at the first send error", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		m.sendErr = errors.New("pipe closed")
		c := connected(t, m)
		in := make(chan StreamMessage)
		if err := c.QueryStream(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		in <- StreamMessage{SessionID: "a"}
		m.waitSend(t)
		// The forwarder has gone, so nothing receives a second message.
		select {
		case in <- StreamMessage{SessionID: "b"}:
			t.Error("forwarder still consuming after a send error")
		case <-time.After(50 * time.Millisecond):
		}
		if got := len(m.sentMessages()); got != 1 {
			t.Errorf("%d messages sent, want 1", got)
		}
	})

	t.Run("stops when the context ends", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		c := connected(t, m)
		ctx, cancel := context.WithCancel(context.Background())
		in := make(chan StreamMessage)
		if err := c.QueryStream(ctx, in); err != nil {
			t.Fatal(err)
		}
		in <- StreamMessage{SessionID: "a"}
		m.waitSend(t)
		cancel()
		select {
		case in <- StreamMessage{SessionID: "b"}:
			// The forwarder may take one message in the instant before it
			// observes the cancellation; it must not take a second.
			select {
			case in <- StreamMessage{SessionID: "c"}:
				t.Error("forwarder still consuming after cancellation")
			case <-time.After(50 * time.Millisecond):
			}
		case <-time.After(50 * time.Millisecond):
		}
	})
}

func TestClient_ReceiveResponse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("messages then end of stream", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		c := connected(t, m)
		first := &AssistantMessage{Model: "m1"}
		m.msgs <- first
		m.msgs <- &ResultMessage{SessionID: "s"}
		close(m.msgs)

		if got := <-c.ReceiveMessages(ctx); got != Message(first) {
			t.Errorf("ReceiveMessages yielded %+v", got)
		}
		it := c.ReceiveResponse(ctx)
		msg, err := it.Next(ctx)
		if r, ok := msg.(*ResultMessage); err != nil || !ok || r.SessionID != "s" {
			t.Errorf("Next=%+v, %v", msg, err)
		}
		for i := 0; i < 2; i++ {
			if msg, err := it.Next(ctx); msg != nil || !errors.Is(err, ErrNoMoreMessages) {
				t.Errorf("Next after the stream ended=%v, %v", msg, err)
			}
		}
	})

	t.Run("transport error ends the iterator", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		c := connected(t, m)
		boom := errors.New("decode failed")
		m.errs <- boom
		it := c.ReceiveResponse(ctx)
		if _, err := it.Next(ctx); !errors.Is(err, boom) {
			t.Errorf("err=%v", err)
		}
		m.msgs <- &AssistantMessage{}
		if _, err := it.Next(ctx); !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("iterator reopened after an error: %v", err)
		}
	})

	// The transport closes its error channel when the process ends. With
	// no message ready, a receive from it is the only ready case, so an
	// iterator that treats it as an error returns (nil, nil) here.
	t.Run("closed error channel is not an error", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		c := connected(t, m)
		close(m.errs)
		it := c.ReceiveResponse(ctx)
		type result struct {
			msg Message
			err error
		}
		got := make(chan result, 1)
		go func() {
			msg, err := it.Next(ctx)
			got <- result{msg, err}
		}()
		select {
		case r := <-got:
			t.Fatalf("Next returned %v, %v before any message existed", r.msg, r.err)
		case <-time.After(50 * time.Millisecond):
		}
		last := &ResultMessage{SessionID: "late"}
		m.msgs <- last
		if r := <-got; r.err != nil || r.msg != Message(last) {
			t.Errorf("Next=%v, %v", r.msg, r.err)
		}
		close(m.msgs)
		if msg, err := it.Next(ctx); msg != nil || !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("Next at end of stream=%v, %v", msg, err)
		}
	})

	t.Run("context cancellation", func(t *testing.T) {
		t.Parallel()
		c := connected(t, newMock())
		it := c.ReceiveResponse(ctx)
		if _, err := it.Next(cancelledContext()); !errors.Is(err, context.Canceled) {
			t.Errorf("err=%v", err)
		}
		if _, err := it.Next(ctx); !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("err=%v", err)
		}
	})

	t.Run("Close", func(t *testing.T) {
		t.Parallel()
		m := newMock()
		c := connected(t, m)
		m.msgs <- &AssistantMessage{}
		it := c.ReceiveResponse(ctx)
		if err := it.Close(); err != nil {
			t.Fatal(err)
		}
		if msg, err := it.Next(ctx); msg != nil || !errors.Is(err, ErrNoMoreMessages) {
			t.Errorf("Next after Close=%v, %v", msg, err)
		}
		// Closing an iterator leaves the session itself open.
		if _, closes, _ := m.counts(); closes != 0 {
			t.Error("closing a response iterator closed the transport")
		}
	})
}

func TestClient_ControlCallsDelegate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMock()
	c := connected(t, m)
	model := "sonnet"

	if err := c.Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.SetModel(ctx, &model); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPermissionMode(ctx, PermissionModeAcceptEdits); err != nil {
		t.Fatal(err)
	}
	if err := c.RewindFiles(ctx, "uuid-1"); err != nil {
		t.Fatal(err)
	}
	if _, _, interrupts := m.counts(); interrupts != 1 || m.model != &model || m.mode != "acceptEdits" || m.rewound != "uuid-1" {
		t.Errorf("transport saw interrupts=%d model=%v mode=%q rewound=%q", interrupts, m.model, m.mode, m.rewound)
	}

	m.controlErr = errors.New("control refused")
	for name, err := range map[string]error{
		"Interrupt":         c.Interrupt(ctx),
		"SetModel":          c.SetModel(ctx, nil),
		"SetPermissionMode": c.SetPermissionMode(ctx, PermissionModePlan),
		"RewindFiles":       c.RewindFiles(ctx, "u"),
	} {
		if !errors.Is(err, m.controlErr) {
			t.Errorf("%s: transport error not returned: %v", name, err)
		}
	}

	info, err := c.GetServerInfo(ctx)
	if err != nil || info["connected"] != true || info["transport_type"] != "subprocess" {
		t.Errorf("GetServerInfo=%v, %v", info, err)
	}
}

func TestClient_Disconnect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	m := newMock()
	c := connected(t, m)
	if err := c.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if _, closes, _ := m.counts(); closes != 1 {
		t.Errorf("closes=%d", closes)
	}
	wantErr(t, "Query after Disconnect", c.Query(ctx, "x"), "client not connected")
	if _, ok := <-c.ReceiveMessages(ctx); ok {
		t.Error("message channel still exposed after Disconnect")
	}
	if err := c.Disconnect(); err != nil {
		t.Errorf("second Disconnect: %v", err)
	}
	if _, closes, _ := m.counts(); closes != 1 {
		t.Errorf("transport closed %d times", closes)
	}

	// The same client can be connected again.
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Query(ctx, "again"); err != nil {
		t.Errorf("Query after reconnect: %v", err)
	}

	m.closeErr = errors.New("kill failed")
	err := c.Disconnect()
	if !errors.Is(err, m.closeErr) {
		t.Fatalf("err=%v", err)
	}
	wantErr(t, "Disconnect", err, "failed to close transport")
}

func TestClient_StreamDiagnostics(t *testing.T) {
	t.Parallel()
	m := newMock()
	c := connected(t, m)

	// A transport without a validator reports nothing rather than panicking.
	if c.GetStreamIssues() != nil || !reflect.DeepEqual(c.GetStreamStats(), StreamStats{}) {
		t.Error("diagnostics invented without a validator")
	}

	v := shared.NewStreamValidator()
	m.validator = v
	v.TrackMessage(&AssistantMessage{Content: []ContentBlock{&ToolUseBlock{ToolUseID: "toolu_1", Name: "Bash"}}})
	v.MarkStreamEnd()

	stats := c.GetStreamStats()
	if stats.ToolsRequested != 1 || stats.ToolsReceived != 0 || !stats.StreamEnded || !reflect.DeepEqual(stats.PendingTools, []string{"toolu_1"}) {
		t.Errorf("stats=%+v", stats)
	}
	issues := c.GetStreamIssues()
	if len(issues) == 0 {
		t.Fatal("no issue reported for a tool call that never got a result")
	}
	found := false
	for _, is := range issues {
		if is.ToolUseID == "toolu_1" {
			found = true
		}
	}
	if !found {
		t.Errorf("issues=%+v, none names toolu_1", issues)
	}
}

func TestWithClientTransport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMock()
	fnErr := errors.New("caller failed")

	err := WithClientTransport(ctx, m, func(c Client) error {
		if err := c.Query(ctx, "inside"); err != nil {
			t.Errorf("client not usable inside the callback: %v", err)
		}
		if _, closes, _ := m.counts(); closes != 0 {
			t.Error("transport closed before the callback returned")
		}
		return fnErr
	}, WithModel("opus"))
	if !errors.Is(err, fnErr) {
		t.Errorf("callback error not returned: %v", err)
	}
	if connects, closes, _ := m.counts(); connects != 1 || closes != 1 {
		t.Errorf("connects=%d closes=%d, want 1 and 1", connects, closes)
	}

	// A failing disconnect must not mask the callback's result.
	m2 := newMock()
	m2.closeErr = errors.New("kill failed")
	if err := WithClientTransport(ctx, m2, func(Client) error { return nil }); err != nil {
		t.Errorf("err=%v, want nil", err)
	}
}
