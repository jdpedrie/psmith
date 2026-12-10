package stream

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

const settle = 10 * time.Second

// waitGone blocks until the supervisor goroutine for runID has finished and
// dropped its live state.
func waitGone(t *testing.T, f *fixture, runID uuid.UUID) {
	t.Helper()
	waitFor(t, func() bool {
		_, live := f.sup.runs.Load(runID)
		return !live
	}, settle, "supervisor goroutine finished")
}

func liveState(t *testing.T, f *fixture, runID uuid.UUID) *runState {
	t.Helper()
	rsAny, ok := f.sup.runs.Load(runID)
	if !ok {
		t.Fatal("run is not live")
	}
	return rsAny.(*runState)
}

func waitFanned(t *testing.T, rs *runState, seq int64) {
	t.Helper()
	waitFor(t, func() bool {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		return rs.fanoutCursor >= seq
	}, settle, "chunks fanned out")
}

func waitSubscribers(t *testing.T, rs *runState, n int) {
	t.Helper()
	waitFor(t, func() bool {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		return len(rs.subscribers) == n
	}, settle, "subscriber count")
}

func cancelledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestNew_NilLoggerUsesDefault(t *testing.T) {
	t.Parallel()
	if got := New(nil, nil).logger; got != slog.Default() {
		t.Errorf("logger = %v, want slog.Default()", got)
	}
}

func TestStart_RejectsBadParams(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	noSource := f.startParams(nil, PurposeAssistantResponse)
	if _, err := f.sup.Start(context.Background(), noSource); err == nil || !strings.Contains(err.Error(), "Source or SendFunc") {
		t.Errorf("no source: err = %v", err)
	}

	src := newFakeSource(1)
	if _, err := f.sup.Start(context.Background(), f.startParams(src.recv(), StreamPurpose("poetry"))); err == nil || !strings.Contains(err.Error(), `unknown purpose "poetry"`) {
		t.Errorf("unknown purpose: err = %v", err)
	}

	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM stream_runs`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("rejected Start calls left %d stream_runs rows", n)
	}
}

func TestStart_CreateRunFailureLeavesNoLiveState(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	src := newFakeSource(1)
	p := f.startParams(src.recv(), PurposeAssistantResponse)
	p.ConversationID = mustUUID(t)

	id, err := f.sup.Start(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), "create run") {
		t.Fatalf("err = %v, want a create-run failure", err)
	}
	if id != uuid.Nil {
		t.Errorf("id = %s, want nil", id)
	}
	live := 0
	f.sup.runs.Range(func(_, _ any) bool { live++; return true })
	if live != 0 {
		t.Errorf("%d live runs after a failed Start", live)
	}
}

// SendFunc mode: the supervisor opens the stream itself, and the run context
// it hands the SendFunc carries the caller's identity but not its
// cancellation.
func TestStart_SendFunc_CarriesUserAndOutlivesCaller(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	gotUser := make(chan auth.User, 1)
	p := f.startParams(nil, PurposeAssistantResponse)
	p.SendFunc = func(ctx context.Context) (<-chan providers.Chunk, error) {
		u, _ := auth.FromContext(ctx)
		gotUser <- u
		return makeStreamWithChunks(textChunk("hello "), textChunk("there")), nil
	}

	callerCtx, cancelCaller := context.WithCancel(auth.ContextWithUser(context.Background(), auth.User{ID: f.user.ID, Username: "caller"}))
	runID, err := f.sup.Start(callerCtx, p)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	cancelCaller()

	select {
	case u := <-gotUser:
		if u.ID != f.user.ID || u.Username != "caller" {
			t.Errorf("SendFunc saw user %+v, want the caller", u)
		}
	case <-time.After(settle):
		t.Fatal("SendFunc never called")
	}

	waitGone(t, f, runID)
	r, err := f.sup.Get(context.Background(), runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if r.Status != statusCompleted {
		t.Fatalf("status = %q, want completed despite the caller's context being cancelled", r.Status)
	}
	msg, err := f.q.GetMessageByID(context.Background(), *r.ResultMessageID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if msg.Content != "hello there" {
		t.Errorf("content = %q", msg.Content)
	}
}

// A SendFunc that never opens a stream still produces an assistant row, with
// the failure inline, so the turn is visible in history.
func TestStart_SendFunc_FailureMaterializesErroredTurn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	called := make(chan struct{}, 8)
	p := f.startParams(nil, PurposeAssistantResponse)
	p.SendFunc = func(context.Context) (<-chan providers.Chunk, error) {
		called <- struct{}{}
		return nil, errors.New("upstream refused")
	}
	runID, err := f.sup.Start(context.Background(), p)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-called:
	case <-time.After(settle):
		t.Fatal("SendFunc never called")
	}
	// Stop the run while it backs off before the next attempt.
	if err := f.sup.Cancel(context.Background(), runID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	waitGone(t, f, runID)
	r, err := f.sup.Get(context.Background(), runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if r.Status != statusErrored {
		t.Fatalf("status = %q, want errored", r.Status)
	}
	if r.ResultMessageID == nil {
		t.Fatal("no assistant row for the failed turn")
	}
	msg, err := f.q.GetMessageByID(context.Background(), *r.ResultMessageID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if msg.Content != "" {
		t.Errorf("content = %q, want empty", msg.Content)
	}
	if !strings.Contains(string(msg.ErrorPayload), "context canceled") {
		t.Errorf("error payload = %s, want the open failure", msg.ErrorPayload)
	}
}

func TestSubscribe_LiveReplayThenTail(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	src := newFakeSource(8)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	rs := liveState(t, f, runID)
	src.push(textChunk("a"))
	src.push(textChunk("b"))
	src.push(textChunk("c"))
	waitFanned(t, rs, 2)

	sub, err := f.sup.Subscribe(context.Background(), runID, 1)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	waitSubscribers(t, rs, 1)
	src.push(textChunk("d"))
	src.close()

	chunks, terminal := drainAll(t, sub, settle)
	var seqs []int64
	for _, c := range chunks {
		seqs = append(seqs, c.Sequence)
	}
	if len(seqs) != 3 || seqs[0] != 1 || seqs[1] != 2 || seqs[2] != 3 {
		t.Fatalf("sequences = %v, want [1 2 3]: replay from 1, then the live chunk, no duplicates", seqs)
	}
	if terminal == nil || terminal.Status != statusCompleted {
		t.Fatalf("terminal = %+v, want completed", terminal)
	}
}

// A subscriber whose buffer can't hold the replay is closed without a
// terminal and never joins the broker.
func TestSubscribe_LiveReplay_SlowConsumerClosedWithoutTerminal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	total := subscriberBuffer + 6
	src := newFakeSource(total)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	rs := liveState(t, f, runID)
	for i := 0; i < total; i++ {
		src.push(textChunk("x"))
	}
	waitFanned(t, rs, int64(total-1))

	sub, err := f.sup.Subscribe(context.Background(), runID, 0)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	// Don't read until the replay has given up and closed the channel.
	waitFor(t, func() bool { return len(sub) == subscriberBuffer }, settle, "buffer filled")
	chunks, terminal := drainAll(t, sub, settle)
	if len(chunks) != subscriberBuffer {
		t.Errorf("got %d chunks, want the %d that fit the buffer", len(chunks), subscriberBuffer)
	}
	if terminal != nil {
		t.Error("slow consumer got a terminal event; close-without-terminal is the resubscribe signal")
	}
	rs.mu.Lock()
	n := len(rs.subscribers)
	rs.mu.Unlock()
	if n != 0 {
		t.Errorf("slow consumer was registered with the broker (%d subscribers)", n)
	}

	src.close()
	waitGone(t, f, runID)
}

func TestBroker_DropsSlowLiveSubscriberAndKeepsRunning(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	total := subscriberBuffer + 6
	src := newFakeSource(total)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	rs := liveState(t, f, runID)

	slow, err := f.sup.Subscribe(context.Background(), runID, 0)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	waitSubscribers(t, rs, 1)
	for i := 0; i < total; i++ {
		src.push(textChunk("x"))
	}
	waitFanned(t, rs, int64(total-1))
	waitSubscribers(t, rs, 0)

	chunks, terminal := drainAll(t, slow, settle)
	if len(chunks) != subscriberBuffer {
		t.Errorf("slow subscriber got %d chunks, want %d", len(chunks), subscriberBuffer)
	}
	if terminal != nil {
		t.Error("dropped subscriber got a terminal event")
	}

	// The run itself is unaffected, and a resubscribe from where the slow
	// consumer stopped picks up the rest.
	resub, err := f.sup.Subscribe(context.Background(), runID, int64(subscriberBuffer))
	if err != nil {
		t.Fatalf("resubscribe: %v", err)
	}
	waitSubscribers(t, rs, 1)
	src.close()
	rest, terminal := drainAll(t, resub, settle)
	if len(rest) != total-subscriberBuffer {
		t.Errorf("resubscribe got %d chunks, want %d", len(rest), total-subscriberBuffer)
	}
	if terminal == nil || terminal.Status != statusCompleted {
		t.Errorf("terminal = %+v, want completed", terminal)
	}
}

// A subscriber sitting on a full buffer at the end of the run is closed
// without a terminal rather than blocking finalization.
func TestBroker_TerminalSkipsFullSubscriber(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	src := newFakeSource(subscriberBuffer)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	rs := liveState(t, f, runID)
	sub, err := f.sup.Subscribe(context.Background(), runID, 0)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	waitSubscribers(t, rs, 1)
	for i := 0; i < subscriberBuffer; i++ {
		src.push(textChunk("x"))
	}
	src.close()
	waitGone(t, f, runID)

	chunks, terminal := drainAll(t, sub, settle)
	if len(chunks) != subscriberBuffer {
		t.Errorf("got %d chunks, want %d", len(chunks), subscriberBuffer)
	}
	if terminal != nil {
		t.Error("got a terminal event through a full buffer")
	}
	r, err := f.sup.Get(context.Background(), runID)
	if err != nil || r.Status != statusCompleted {
		t.Errorf("run = %q, %v; want completed", r.Status, err)
	}
}

func TestSubscribe_ClientDisconnectDeregisters(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	src := newFakeSource(4)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	rs := liveState(t, f, runID)

	ctx, cancel := context.WithCancel(context.Background())
	sub, err := f.sup.Subscribe(ctx, runID, 0)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	other, err := f.sup.Subscribe(context.Background(), runID, 0)
	if err != nil {
		t.Fatalf("Subscribe other: %v", err)
	}
	waitSubscribers(t, rs, 2)
	cancel()

	chunks, terminal := drainAll(t, sub, settle)
	if len(chunks) != 0 || terminal != nil {
		t.Errorf("disconnected subscriber got %d chunks, terminal=%v", len(chunks), terminal != nil)
	}
	waitSubscribers(t, rs, 1)

	// The remaining subscriber is unaffected.
	src.push(textChunk("still here"))
	src.close()
	chunks, terminal = drainAll(t, other, settle)
	if len(chunks) != 1 || terminal == nil {
		t.Errorf("other subscriber got %d chunks, terminal=%v; want 1 and a terminal", len(chunks), terminal != nil)
	}
}

// Between the supervisor marking a run terminated and dropping its live
// state, a subscriber gets the replay plus the in-memory terminal row.
func TestSubscribe_TerminatedButStillLive(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	runID := mustCreateRun(t, f)
	mustInsertChunks(t, f, runID, 3)
	mustFinalize(t, f, runID)

	inMemory := store.StreamRun{ID: runID, Status: statusCancelled}
	f.sup.runs.Store(uuid.UUID(runID), &runState{terminated: true, terminal: &inMemory, cancel: func() {}})

	sub, err := f.sup.Subscribe(context.Background(), runID, 1)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	chunks, terminal := drainAll(t, sub, settle)
	if len(chunks) != 2 || chunks[0].Sequence != 1 || chunks[1].Sequence != 2 {
		t.Errorf("chunks = %+v, want sequences 1 and 2", chunks)
	}
	if terminal == nil || terminal.Status != statusCancelled {
		t.Fatalf("terminal = %+v, want the supervisor's in-memory row (cancelled)", terminal)
	}

	// With no in-memory row yet, the persisted one stands in.
	f.sup.runs.Store(uuid.UUID(runID), &runState{terminated: true, cancel: func() {}})
	sub, err = f.sup.Subscribe(context.Background(), runID, 3)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	chunks, terminal = drainAll(t, sub, settle)
	if len(chunks) != 0 {
		t.Errorf("chunks = %d, want none past the end", len(chunks))
	}
	if terminal == nil || terminal.Status != statusCompleted {
		t.Fatalf("terminal = %+v, want the persisted row (completed)", terminal)
	}
}

func TestSubscribeGoroutine_ReplayFailures(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	runID := mustCreateRun(t, f)
	mustInsertChunks(t, f, runID, 3)

	t.Run("live run: a failed replay closes without registering", func(t *testing.T) {
		rs := &runState{fanoutCursor: 2, cancel: func() {}}
		f.sup.runs.Store(uuid.UUID(runID), rs)
		t.Cleanup(func() { f.sup.runs.Delete(uuid.UUID(runID)) })

		out := make(chan SubscribeEvent, subscriberBuffer)
		f.sup.subscribe(cancelledCtx(), runID, 0, store.StreamRun{ID: runID}, out)
		if ev, open := <-out; open {
			t.Errorf("got event %+v, want a closed channel", ev)
		}
		if len(rs.subscribers) != 0 {
			t.Errorf("registered %d subscribers after a failed replay", len(rs.subscribers))
		}
	})

	t.Run("finished run: a disconnected client gets a closed channel", func(t *testing.T) {
		// Unbuffered, so the terminal send can only lose to the cancelled context.
		out := make(chan SubscribeEvent)
		f.sup.subscribe(cancelledCtx(), runID, 0, store.StreamRun{ID: runID, Status: statusCompleted}, out)
		if ev, open := <-out; open {
			t.Errorf("got event %+v, want a closed channel", ev)
		}
	})

	t.Run("a panic still closes the channel", func(t *testing.T) {
		// A runs entry of the wrong type makes the type assertion panic.
		f.sup.runs.Store(uuid.UUID(runID), "not a runState")
		t.Cleanup(func() { f.sup.runs.Delete(uuid.UUID(runID)) })
		out := make(chan SubscribeEvent, 1)
		f.sup.subscribe(context.Background(), runID, 0, store.StreamRun{ID: runID}, out)
		if ev, open := <-out; open {
			t.Errorf("got event %+v, want a closed channel", ev)
		}
	})
}

func TestSendOrCancel(t *testing.T) {
	t.Parallel()
	if sendOrCancel(cancelledCtx(), make(chan SubscribeEvent), SubscribeEvent{}) {
		t.Error("send to a channel nobody reads reported success under a cancelled context")
	}
	out := make(chan SubscribeEvent, 1)
	if !sendOrCancel(context.Background(), out, SubscribeEvent{Chunk: &Chunk{Sequence: 9}}) {
		t.Fatal("send into free buffer failed")
	}
	if ev := <-out; ev.Chunk == nil || ev.Chunk.Sequence != 9 {
		t.Errorf("event = %+v", ev)
	}
}

func TestSafeClose_Idempotent(t *testing.T) {
	t.Parallel()
	ch := make(chan SubscribeEvent)
	safeClose(ch)
	safeClose(ch)
	if _, open := <-ch; open {
		t.Error("channel still open")
	}
}

func TestRemoveSubscriber(t *testing.T) {
	t.Parallel()
	a, b, c := make(chan SubscribeEvent), make(chan SubscribeEvent), make(chan SubscribeEvent)
	rs := &runState{subscribers: []chan SubscribeEvent{a, b, c}}
	rs.removeSubscriber(b)
	if len(rs.subscribers) != 2 || rs.subscribers[0] != a || rs.subscribers[1] != c {
		t.Fatalf("after removing b: %v", rs.subscribers)
	}
	rs.removeSubscriber(b)
	if len(rs.subscribers) != 2 {
		t.Errorf("second removal changed the list: %v", rs.subscribers)
	}
}

// Database failures that aren't "no such run" must not be reported as
// ErrNotFound: callers map that to a 404.
func TestDatabaseErrorsAreNotNotFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	runID := mustCreateRun(t, f)
	ctx := cancelledCtx()

	if _, err := f.sup.Subscribe(ctx, runID, 0); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Subscribe err = %v", err)
	}
	if err := f.sup.Cancel(ctx, runID); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Cancel err = %v", err)
	}
	if _, err := f.sup.Get(ctx, runID); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Get err = %v", err)
	}
	if err := f.sup.RecoverInterrupted(ctx); err == nil || !strings.Contains(err.Error(), "recover interrupted runs") {
		t.Errorf("RecoverInterrupted err = %v", err)
	}
	r, err := f.sup.Get(context.Background(), runID)
	if err != nil || r.Status != statusRunning {
		t.Errorf("run = %q, %v; the failed calls must not have touched it", r.Status, err)
	}
}

func TestExtractDeltaText(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, payload, want string }{
		{"empty", ``, ""},
		{"object", `{"text":"hi","index":2}`, "hi"},
		{"bare string", `"plain"`, "plain"},
		{"object without text", `{"other":1}`, ""},
		{"not json", `{{`, ""},
		{"number", `12`, ""},
	}
	for _, tc := range cases {
		if got := extractDeltaText([]byte(tc.payload)); got != tc.want {
			t.Errorf("%s: extractDeltaText(%s) = %q, want %q", tc.name, tc.payload, got, tc.want)
		}
	}
}

func TestExtractErrorMessage(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, payload, want string }{
		{"empty", ``, ""},
		{"message", `{"message":"rate limited","code":429}`, "rate limited"},
		{"message wins over text", `{"message":"m","text":"t"}`, "m"},
		{"text fallback", `{"text":"t"}`, "t"},
		{"bare string", `"boom"`, "boom"},
		{"empty string", `""`, ""},
		{"object with neither", `{"code":1}`, ""},
		{"not json", `<html>`, ""},
	}
	for _, tc := range cases {
		if got := extractErrorMessage([]byte(tc.payload)); got != tc.want {
			t.Errorf("%s: extractErrorMessage(%s) = %q, want %q", tc.name, tc.payload, got, tc.want)
		}
	}
}

func TestExtractChunkErrorMessage(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, payload, want string }{
		{"message", `{"message":"bad key"}`, "bad key"},
		{"raw payload", `gateway timeout`, "gateway timeout"},
		{"object without message", `{"code":500}`, `{"code":500}`},
		{"empty", ``, "upstream returned error chunk"},
	}
	for _, tc := range cases {
		got := extractChunkErrorMessage(providers.Chunk{Type: providers.ChunkError, Payload: []byte(tc.payload)})
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOpenOnce_ClosedBeforeFirstChunk(t *testing.T) {
	t.Parallel()
	var sendCtx context.Context
	res, err := openOnce(context.Background(), func(ctx context.Context) (<-chan providers.Chunk, error) {
		sendCtx = ctx
		ch := make(chan providers.Chunk)
		close(ch)
		return ch, nil
	})
	if res != nil || err == nil || !strings.Contains(err.Error(), "closed before first chunk") {
		t.Fatalf("res = %v, err = %v", res, err)
	}
	if sendCtx.Err() == nil {
		t.Error("upstream context left open after a failed attempt")
	}
}

func TestOpenOnce_ParentCancelledWhileWaiting(t *testing.T) {
	t.Parallel()
	var sendCtx context.Context
	stalled := make(chan providers.Chunk)
	defer close(stalled)
	res, err := openOnce(cancelledCtx(), func(ctx context.Context) (<-chan providers.Chunk, error) {
		sendCtx = ctx
		return stalled, nil
	})
	if res != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("res = %v, err = %v; want context.Canceled", res, err)
	}
	if sendCtx.Err() == nil {
		t.Error("upstream context left open")
	}
}

func TestOpenOnce_SuccessHandsOverCancel(t *testing.T) {
	t.Parallel()
	var sendCtx context.Context
	res, err := openOnce(context.Background(), func(ctx context.Context) (<-chan providers.Chunk, error) {
		sendCtx = ctx
		return makeStreamWithChunks(textChunk("first")), nil
	})
	if err != nil {
		t.Fatalf("openOnce: %v", err)
	}
	if extractDeltaText(res.first.Payload) != "first" {
		t.Errorf("first chunk = %s", res.first.Payload)
	}
	if sendCtx.Err() != nil {
		t.Fatal("upstream context cancelled before the caller released it")
	}
	res.cancel()
	if sendCtx.Err() == nil {
		t.Error("result's cancel does not control the upstream context")
	}
}
