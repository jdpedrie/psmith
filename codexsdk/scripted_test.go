package codexsdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as a scripted app-server: New runs
// `<CLIPath> app-server`, so pointing CLIPath at os.Args[0] lands here.
// Scenarios are selected by the model passed to thread/start, which becomes
// part of the thread id that later requests carry.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "app-server" {
		runScriptedServer()
		os.Exit(0)
	}
	// Under -race every child would otherwise sleep a second at exit
	// waiting for late race reports, which eats into the transport's
	// timeouts. Only children read this; the parent's runtime is already up.
	_ = os.Setenv("GORACE", "atexit_sleep_ms=0")
	os.Exit(m.Run())
}

func runScriptedServer() {
	var interrupts []string
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
			Params struct {
				Model    string `json:"model"`
				ThreadID string `json:"threadId"`
				TurnID   string `json:"turnId"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		reply := func(result string) { fmt.Printf("{\"id\":%d,\"result\":%s}\n", req.ID, result) }
		fail := func(msg string) { fmt.Printf("{\"id\":%d,\"error\":{\"code\":-1,\"message\":%q}}\n", req.ID, msg) }
		note := func(method, params string) { fmt.Printf("{\"method\":%q,\"params\":%s}\n", method, params) }
		tid := req.Params.ThreadID
		delta := func(thread, text string) {
			note("item/agentMessage/delta", fmt.Sprintf(`{"delta":%q,"threadId":%q,"turnId":"turn-1"}`, text, thread))
		}
		completed := func() {
			note("turn/completed", fmt.Sprintf(`{"threadId":%q,"turn":{"id":"turn-1","status":"completed"}}`, tid))
		}

		switch req.Method {
		case "initialize":
			fmt.Fprintln(os.Stderr, "fake codex ready")
			fmt.Println()
			fmt.Println("warming up, this line is not JSON")
			reply("{}")
		case "thread/start":
			switch req.Params.Model {
			case "refuse":
				fail("model not available")
			case "garbled":
				reply("5")
			case "anonymous":
				reply(`{"thread":{}}`)
			case "hang":
			case "die":
				os.Exit(0)
			case "report":
				reply(fmt.Sprintf(`{"thread":{"id":%q}}`, "interrupts="+strings.Join(interrupts, ",")))
			default:
				reply(fmt.Sprintf(`{"thread":{"id":%q}}`, "th-"+req.Params.Model))
			}
		case "thread/resume", "thread/fork":
			if tid == "th-gone" {
				fail("no such thread")
			} else {
				reply(fmt.Sprintf(`{"thread":{"id":%q}}`, tid))
			}
		case "turn/interrupt":
			interrupts = append(interrupts, tid+"/"+req.Params.TurnID)
			if tid == "th-finish-on-interrupt" {
				completed()
			}
			reply("{}")
		case "turn/start":
			if tid == "th-refuse-turn" {
				fail("turn rejected")
				continue
			}
			if tid == "th-die-on-turn" {
				os.Exit(0)
			}
			reply(`{"turn":{"id":"turn-1","status":"running"}}`)
			switch tid {
			case "th-stall", "th-finish-on-interrupt":
				delta(tid, "partial")
			case "th-malformed":
				for _, method := range []string{
					"item/agentMessage/delta", "item/reasoning/summaryTextDelta",
					"thread/tokenUsage/updated", "turn/completed", "error",
				} {
					note(method, `"params should be an object"`)
				}
				delta("th-nobody-listening", "lost")
				delta(tid, "good")
				completed()
			case "th-retry":
				note("error", fmt.Sprintf(`{"error":{"message":"rate limited"},"threadId":%q,"turnId":"turn-1","willRetry":true}`, tid))
				delta(tid, "recovered")
				note("error", fmt.Sprintf(`{"error":{"message":"gave up"},"threadId":%q,"turnId":"turn-1","willRetry":false}`, tid))
				delta(tid, "after the end")
			case "th-flood":
				for i := 0; i < 200; i++ {
					delta(tid, fmt.Sprint(i))
				}
				completed()
			default:
				delta(tid, "hi")
				completed()
			}
		}
	}
}

func scripted(t *testing.T, opts Options) *Client {
	t.Helper()
	opts.CLIPath = os.Args[0]
	c, err := New(context.Background(), opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func startThread(t *testing.T, c *Client, model string) *Thread {
	t.Helper()
	th, err := c.StartThread(context.Background(), ThreadOptions{Model: model})
	if err != nil {
		t.Fatalf("StartThread(%s): %v", model, err)
	}
	return th
}

func (c *Client) bookkeeping() (pending, subs int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending), len(c.subs)
}

func TestScripted_StderrIsForwardedAndStdoutNoiseIgnored(t *testing.T) {
	t.Parallel()
	lines := make(chan string, 4)
	// New only returns once initialize was answered, and the fake prints a
	// blank line and a non-JSON line before that answer.
	c := scripted(t, Options{OnStderr: func(s string) { lines <- s }})
	select {
	case got := <-lines:
		if got != "fake codex ready" {
			t.Errorf("stderr line=%q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stderr line never forwarded")
	}
	if th := startThread(t, c, "m"); th.ID() != "th-m" || th.ForkedFrom() != "" {
		t.Errorf("thread=%+v", th)
	}
}

func TestScripted_ThreadErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := scripted(t, Options{})

	cases := []struct {
		name string
		call func() (*Thread, error)
		want string
	}{
		{"start refused", func() (*Thread, error) { return c.StartThread(ctx, ThreadOptions{Model: "refuse"}) }, "codexsdk: thread/start: model not available"},
		{"result is not an object", func() (*Thread, error) { return c.StartThread(ctx, ThreadOptions{Model: "garbled"}) }, "codexsdk: decode thread"},
		{"result has no thread id", func() (*Thread, error) { return c.StartThread(ctx, ThreadOptions{Model: "anonymous"}) }, "response carried no thread id"},
		{"resume refused", func() (*Thread, error) { return c.ResumeThread(ctx, "th-gone", ThreadOptions{}) }, "codexsdk: thread/resume: no such thread"},
		{"fork refused", func() (*Thread, error) { return c.ForkThread(ctx, "th-gone", "turn-1", ThreadOptions{}) }, "codexsdk: thread/fork: no such thread"},
	}
	for _, tc := range cases {
		th, err := tc.call()
		if th != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, %v; want error containing %q", tc.name, th, err, tc.want)
		}
	}
	// The connection survives every one of those.
	if th := startThread(t, c, "ok"); th.ID() != "th-ok" {
		t.Errorf("thread id=%q", th.ID())
	}
	if pending, _ := c.bookkeeping(); pending != 0 {
		t.Errorf("%d calls still pending", pending)
	}
}

func TestScripted_CallHonoursContext(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// The fake never answers this one, so cancellation is the only way out.
	th, err := c.StartThread(ctx, ThreadOptions{Model: "hang"})
	if th != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, %v", th, err)
	}
	if pending, _ := c.bookkeeping(); pending != 0 {
		t.Errorf("abandoned call left %d pending entries", pending)
	}
}

func TestScripted_ServerExit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := scripted(t, Options{})
	stalled := startThread(t, c, "stall")
	events, err := stalled.Send(ctx, "hi", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	_, err = c.StartThread(ctx, ThreadOptions{Model: "die"})
	if err == nil || !strings.Contains(err.Error(), "app-server exited") {
		t.Fatalf("in-flight call when the server died: %v", err)
	}
	// A turn in flight must end rather than leave its consumer waiting.
	if evs := drain(t, events); len(evs) != 1 || evs[0].Text != "partial" {
		t.Errorf("events=%+v", evs)
	}
	_, err = c.StartThread(ctx, ThreadOptions{Model: "m"})
	if err == nil || !strings.Contains(err.Error(), "codexsdk: write thread/start") {
		t.Errorf("call after the server died: %v", err)
	}
	if pending, subs := c.bookkeeping(); pending != 0 || subs != 0 {
		t.Errorf("pending=%d subs=%d after exit", pending, subs)
	}
}

func TestScripted_Close(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	select {
	case <-c.exited:
	default:
		t.Error("Close returned before the process was reaped")
	}
	_, err := c.StartThread(context.Background(), ThreadOptions{})
	if err == nil || err.Error() != "codexsdk: client is closed" {
		t.Errorf("call on a closed client: %v", err)
	}
}

func TestScripted_TurnRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := scripted(t, Options{})
	th := startThread(t, c, "refuse-turn")
	events, err := th.Send(ctx, "hi", ThreadOptions{})
	if events != nil || err == nil || !strings.Contains(err.Error(), "turn/start: turn rejected") {
		t.Fatalf("got %v, %v", events, err)
	}
	// The failed turn must not leave the thread marked busy.
	if _, subs := c.bookkeeping(); subs != 0 {
		t.Errorf("subs=%d after a refused turn", subs)
	}
	_, err = th.Send(ctx, "again", ThreadOptions{})
	if err == nil || strings.Contains(err.Error(), "already has a turn in flight") {
		t.Errorf("second attempt: %v, want the server's refusal again", err)
	}
}

func interruptsSeen(t *testing.T, c *Client) string {
	t.Helper()
	return strings.TrimPrefix(startThread(t, c, "report").ID(), "interrupts=")
}

func TestScripted_CancelInterruptsTheTurn(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	th := startThread(t, c, "stall")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := th.Send(ctx, "hi", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ev := <-events; ev.Kind != EventText || ev.Text != "partial" || ev.TurnID != "turn-1" {
		t.Errorf("first event=%+v", ev)
	}
	cancel()
	if rest := drain(t, events); len(rest) != 0 {
		t.Errorf("events after cancel=%+v", rest)
	}
	// The channel closes only after the interrupt was answered.
	if got := interruptsSeen(t, c); got != "th-stall/turn-1" {
		t.Errorf("server saw interrupts %q", got)
	}
	if _, subs := c.bookkeeping(); subs != 0 {
		t.Errorf("subs=%d after an interrupted turn", subs)
	}
}

func TestScripted_CancelAfterCompletionSendsNoInterrupt(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	th := startThread(t, c, "plain")
	ctx, cancel := context.WithCancel(context.Background())
	events, err := th.Send(ctx, "hi", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{{Kind: EventText, Text: "hi", TurnID: "turn-1"}, {Kind: EventDone, TurnID: "turn-1"}}
	if got := drain(t, events); !reflect.DeepEqual(got, want) {
		t.Errorf("events=%+v", got)
	}
	cancel()

	// A second turn on the same thread proves the first one released it.
	events, err = th.Send(context.Background(), "again", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := drain(t, events); !reflect.DeepEqual(got, want) {
		t.Errorf("second turn events=%+v", got)
	}
	if got := interruptsSeen(t, c); got != "" {
		t.Errorf("server saw interrupts %q for a turn that had already finished", got)
	}
}

// The real app-server ends an interrupted turn with turn/completed, which can
// reach the client before the interrupt's own response does. Both paths then
// want to end the stream; only one may close it.
func TestScripted_TurnCompletesWhileBeingInterrupted(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	th := startThread(t, c, "finish-on-interrupt")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := th.Send(ctx, "hi", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ev := <-events; ev.Text != "partial" {
		t.Errorf("first event=%+v", ev)
	}
	cancel()
	want := []Event{{Kind: EventDone, TurnID: "turn-1"}}
	if got := drain(t, events); !reflect.DeepEqual(got, want) {
		t.Errorf("events after cancel=%+v, want %+v", got, want)
	}
	// Reported only once the interrupt has been answered, by which time the
	// cancellation goroutine has had its chance to close the stream again.
	if got := interruptsSeen(t, c); got != "th-finish-on-interrupt/turn-1" {
		t.Errorf("server saw interrupts %q", got)
	}
	if th := startThread(t, c, "after"); th.ID() != "th-after" {
		t.Errorf("client unusable afterwards: %q", th.ID())
	}
}

func TestScripted_ServerDiesDuringTurnStart(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	th := startThread(t, c, "die-on-turn")
	events, err := th.Send(context.Background(), "hi", ThreadOptions{})
	if events != nil || err == nil || !strings.Contains(err.Error(), "app-server exited") {
		t.Fatalf("got %v, %v", events, err)
	}
	if _, subs := c.bookkeeping(); subs != 0 {
		t.Errorf("subs=%d", subs)
	}
}

func TestScripted_MalformedAndMisaddressedNotifications(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	th := startThread(t, c, "malformed")
	events, err := th.Send(context.Background(), "hi", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{{Kind: EventText, Text: "good", TurnID: "turn-1"}, {Kind: EventDone, TurnID: "turn-1"}}
	if got := drain(t, events); !reflect.DeepEqual(got, want) {
		t.Errorf("events=%+v\nwant %+v", got, want)
	}
}

func TestScripted_RetryableErrorKeepsTheTurnOpen(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	th := startThread(t, c, "retry")
	events, err := th.Send(context.Background(), "hi", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{Kind: EventError, TurnID: "turn-1", Err: "rate limited", WillRetry: true},
		{Kind: EventText, Text: "recovered", TurnID: "turn-1"},
		// The non-retryable error is terminal: the delta sent after it is
		// not delivered.
		{Kind: EventError, TurnID: "turn-1", Err: "gave up"},
	}
	if got := drain(t, events); !reflect.DeepEqual(got, want) {
		t.Errorf("events=%+v\nwant %+v", got, want)
	}
}

// One consumer that stops reading must not stall the reader that serves
// every other thread on the connection.
func TestScripted_SlowConsumerDoesNotBlockTheConnection(t *testing.T) {
	t.Parallel()
	c := scripted(t, Options{})
	th := startThread(t, c, "flood")
	events, err := th.Send(context.Background(), "hi", ThreadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Answered after all 200 deltas on the same pipe, so the reader has
	// been through every one of them by the time this returns.
	if other := startThread(t, c, "other"); other.ID() != "th-other" {
		t.Errorf("thread id=%q", other.ID())
	}
	got := drain(t, events)
	if len(got) == 0 || len(got) > cap(events) {
		t.Fatalf("%d events delivered with a %d-slot buffer", len(got), cap(events))
	}
	for i, ev := range got {
		if ev.Kind != EventText || ev.Text != fmt.Sprint(i) {
			t.Fatalf("event %d=%+v, want the deltas that fit, in order", i, ev)
		}
	}
}

func TestNew_DefaultsToCodexOnPath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	c, err := New(context.Background(), Options{})
	if c != nil || err == nil || !strings.Contains(err.Error(), `codexsdk: start "codex"`) {
		t.Errorf("got %v, %v", c, err)
	}
}
