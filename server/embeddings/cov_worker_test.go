package embeddings_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jdpedrie/psmith/server/embeddings"
	"github.com/jdpedrie/psmith/server/store"
)

// signalLog is a log sink that closes a channel the first time a line
// containing each watched phrase is written.
type signalLog struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	watch map[string]chan struct{}
}

func newSignalLog(phrases ...string) *signalLog {
	s := &signalLog{watch: map[string]chan struct{}{}}
	for _, p := range phrases {
		s.watch[p] = make(chan struct{})
	}
	return s
}

func (s *signalLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Write(p)
	for phrase, ch := range s.watch {
		if ch != nil && bytes.Contains(p, []byte(phrase)) {
			close(ch)
			s.watch[phrase] = nil
		}
	}
	return len(p), nil
}

func (s *signalLog) seen(phrase string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ch := s.watch[phrase]; ch != nil {
		return ch
	}
	done := make(chan struct{})
	close(done)
	return done
}

func (s *signalLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *signalLog) logger() *slog.Logger { return slog.New(slog.NewTextHandler(s, nil)) }

func pending(t *testing.T, ctx context.Context, q *store.Queries) []store.ListUnembeddedMessagesRow {
	t.Helper()
	rows, err := q.ListUnembeddedMessages(ctx, store.ListUnembeddedMessagesParams{MaxRows: 1000})
	if err != nil {
		t.Fatalf("ListUnembeddedMessages: %v", err)
	}
	return rows
}

// notifyEmbedder wraps the stub and reports each completed Embed call.
type notifyEmbedder struct {
	*stubEmbedder
	done chan int
}

func (n notifyEmbedder) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	out, err := n.stubEmbedder.Embed(ctx, inputs)
	n.done <- len(inputs)
	return out, err
}

// Run drains a backlog larger than one batch without waiting out an idle
// interval between batches, then idles until cancelled.
func TestWorker_RunDrainsBacklogThenStopsOnCancel(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"a", "b", "c"})
	emb := notifyEmbedder{stubEmbedder: stub, done: make(chan int, 16)}
	logs := newSignalLog("embedding worker stopped")
	// An hour-long idle interval: if a full batch were followed by an
	// idle sleep the second batch would never arrive.
	w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: emb}, embeddings.WorkerConfig{
		BatchSize: 2, IdleInterval: time.Hour, BusyInterval: time.Millisecond,
	}, logs.logger())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(finished)
	}()

	if got := <-emb.done; got != 2 {
		t.Errorf("first batch size=%d want 2", got)
	}
	if got := <-emb.done; got != 1 {
		t.Errorf("second batch size=%d want 1", got)
	}
	// Each row's write follows its Embed call, so wait for the last one
	// to land before stopping the loop.
	for len(pending(t, ctx, f.q)) > 0 {
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-finished
	<-logs.seen("embedding worker stopped")

	out := logs.String()
	if !strings.Contains(out, "embedding worker started") || !strings.Contains(out, "batch_size=2") || !strings.Contains(out, "component=embeddings.worker") {
		t.Errorf("startup log missing fields: %s", out)
	}
}

func TestWorker_RunReturnsAtOnceWhenAlreadyCancelled(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"a"})
	w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: stub}, embeddings.WorkerConfig{}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.Run(ctx)
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.calls) != 0 {
		t.Errorf("embedder called %d times under a cancelled context", len(stub.calls))
	}
}

// A failing poll is logged and the loop survives it, waiting out the idle
// interval instead of spinning.
func TestWorker_RunSurvivesAFailedPoll(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"a"})
	logs := newSignalLog("embedding batch failed")
	w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: stub}, embeddings.WorkerConfig{IdleInterval: time.Hour}, logs.logger())
	f.pool.Close()

	if _, err := w.RunOnce(t.Context()); err == nil || !strings.Contains(err.Error(), "list unembedded") {
		t.Fatalf("RunOnce on a closed pool: err=%v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(finished)
	}()
	<-logs.seen("embedding batch failed")
	select {
	case <-finished:
		t.Fatal("Run exited after a failed poll")
	default:
	}
	cancel()
	<-finished
	if n := strings.Count(logs.String(), "embedding batch failed"); n != 1 {
		t.Errorf("failed poll logged %d times; the loop should be parked in its idle sleep", n)
	}
}

// With a single pending row there is nothing to split: the failure leaves
// the row in the poll rather than setting it aside for an hour.
func TestWorker_SingleRowFailureIsRetriedNextPass(t *testing.T) {
	t.Parallel()
	f, w, stub := newWorkerFixture(t, []string{"only"})
	ctx := t.Context()
	stub.failNext.Store(true)
	if n, err := w.RunOnce(ctx); n != 0 || err != nil {
		t.Fatalf("failing pass: n=%d err=%v", n, err)
	}
	if n, err := w.RunOnce(ctx); n != 1 || err != nil {
		t.Fatalf("next pass: n=%d err=%v; a lone failed row must not be set aside", n, err)
	}
	if left := pending(t, ctx, f.q); len(left) != 0 {
		t.Errorf("%d rows pending", len(left))
	}
}

// shortEmbedder drops the last vector, as a backend that truncates a batch does.
type shortEmbedder struct{ *stubEmbedder }

func (s shortEmbedder) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	out, err := s.stubEmbedder.Embed(ctx, inputs)
	if err != nil || len(out) == 0 {
		return out, err
	}
	return out[:len(out)-1], nil
}

func TestWorker_VectorCountMismatchWritesNothing(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"a", "b", "c"})
	logs := newSignalLog()
	w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: shortEmbedder{stub}}, embeddings.WorkerConfig{}, logs.logger())
	ctx := t.Context()
	if n, err := w.RunOnce(ctx); n != 0 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if left := pending(t, ctx, f.q); len(left) != 3 {
		t.Errorf("%d rows pending want 3: a short result can't be matched to rows", len(left))
	}
	if !strings.Contains(logs.String(), "embedder returned 2 vectors for 3 inputs") {
		t.Errorf("mismatch not logged: %s", logs.String())
	}
}

// nanEmbedder returns a vector Postgres refuses to store for one input.
type nanEmbedder struct {
	*stubEmbedder
	poison string
}

func (n nanEmbedder) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	out, err := n.stubEmbedder.Embed(ctx, inputs)
	for i, in := range inputs {
		if err == nil && in == n.poison {
			out[i][1] = float32(math.NaN())
		}
	}
	return out, err
}

// One row whose vector the database rejects doesn't cost the rest of its
// batch their embeddings.
func TestWorker_UnstorableVectorSkipsOnlyThatRow(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"good one", "poison", "good two"})
	logs := newSignalLog()
	w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: nanEmbedder{stub, "poison"}}, embeddings.WorkerConfig{}, logs.logger())
	ctx := t.Context()
	n, err := w.RunOnce(ctx)
	if n != 2 || err != nil {
		t.Fatalf("n=%d err=%v want 2 written", n, err)
	}
	left := pending(t, ctx, f.q)
	if len(left) != 1 || left[0].Content != "poison" {
		t.Errorf("pending=%+v want only the poisoned row", left)
	}
	if !strings.Contains(logs.String(), "embedding write failed") || !strings.Contains(logs.String(), f.msgs[1].ID.String()) {
		t.Errorf("write failure not logged against the row: %s", logs.String())
	}
}

type countingNoEmbedder struct {
	mu    sync.Mutex
	users map[uuid.UUID]int
}

func (c *countingNoEmbedder) Resolve(_ context.Context, id uuid.UUID) (embeddings.Embedder, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.users[id]++
	return nil, embeddings.ErrNoEmbedderForUser
}

// A pass that only sets users aside re-polls a bounded number of times, and
// a user set aside is not asked about again inside the retry window.
func TestWorker_RunOnceBoundsSetAsideRounds(t *testing.T) {
	t.Parallel()
	f, _, _ := newWorkerFixture(t, []string{"u0"})
	for i := 0; i < 9; i++ {
		f.addUser(t, []string{"m"})
	}
	res := &countingNoEmbedder{users: map[uuid.UUID]int{}}
	w := embeddings.NewWorker(f.pool, res, embeddings.WorkerConfig{BatchSize: 1, NoEmbedderRetry: time.Hour}, nil)
	ctx := t.Context()

	if n, err := w.RunOnce(ctx); n != 0 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if len(res.users) != 8 {
		t.Errorf("first pass asked about %d users, want 8 (one per bounded round)", len(res.users))
	}
	if n, err := w.RunOnce(ctx); n != 0 || err != nil {
		t.Fatalf("second pass: n=%d err=%v", n, err)
	}
	if len(res.users) != 10 {
		t.Errorf("after the second pass %d users were asked about, want all 10", len(res.users))
	}
	for id, calls := range res.users {
		if calls != 1 {
			t.Errorf("user %s resolved %d times inside the retry window", id, calls)
		}
	}
	if left := pending(t, ctx, f.q); len(left) != 10 {
		t.Errorf("%d rows pending want 10", len(left))
	}
}

// Once the retry window passes, a user set aside for having no embedder is
// polled again and embedded if they have configured one since.
func TestWorker_SetAsideUserReturnsAfterRetryWindow(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"a", "b"})
	res := perUser{}
	w := embeddings.NewWorker(f.pool, res, embeddings.WorkerConfig{NoEmbedderRetry: time.Nanosecond}, nil)
	ctx := t.Context()
	if n, err := w.RunOnce(ctx); n != 0 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	res[f.userID] = stub
	// The nanosecond window has certainly elapsed by the next poll.
	if n, err := w.RunOnce(ctx); n != 2 || err != nil {
		t.Fatalf("after configuring: n=%d err=%v want 2", n, err)
	}
}

func TestStaticResolver_NilEmbedderMeansNotConfigured(t *testing.T) {
	t.Parallel()
	_, err := embeddings.StaticResolver{}.Resolve(t.Context(), uuid.New())
	if !errors.Is(err, embeddings.ErrNoEmbedderForUser) {
		t.Errorf("err=%v", err)
	}
	stub := newStub("m")
	got, err := embeddings.StaticResolver{Embedder: stub}.Resolve(t.Context(), uuid.New())
	if err != nil || got != embeddings.Embedder(stub) {
		t.Errorf("got=%v err=%v", got, err)
	}
}

func TestCachingResolver_BuildsOncePerUserUntilInvalidated(t *testing.T) {
	t.Parallel()
	alice, bob, nobody := uuid.New(), uuid.New(), uuid.New()
	builds := map[uuid.UUID]int{}
	r := &embeddings.CachingResolver{Build: func(_ context.Context, id uuid.UUID) (embeddings.Embedder, error) {
		builds[id]++
		if id == nobody {
			return nil, embeddings.ErrNoEmbedderForUser
		}
		return newStub(id.String()), nil
	}}
	ctx := t.Context()

	// Invalidate before anything is cached is a no-op, not a panic.
	r.Invalidate(alice)

	a1, err := r.Resolve(ctx, alice)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	a2, _ := r.Resolve(ctx, alice)
	if a1 != a2 || builds[alice] != 1 {
		t.Errorf("alice built %d times; second Resolve must hit the cache", builds[alice])
	}
	b1, _ := r.Resolve(ctx, bob)
	if b1 == a1 || b1.Model() != bob.String() {
		t.Error("bob received alice's embedder")
	}

	// Errors are not cached: the user may configure an embedder later.
	for i := 0; i < 2; i++ {
		if _, err := r.Resolve(ctx, nobody); !errors.Is(err, embeddings.ErrNoEmbedderForUser) {
			t.Errorf("nobody: err=%v", err)
		}
	}
	if builds[nobody] != 2 {
		t.Errorf("failed build cached: %d builds", builds[nobody])
	}

	r.Invalidate(alice)
	a3, _ := r.Resolve(ctx, alice)
	if a3 == a1 || builds[alice] != 2 {
		t.Errorf("Invalidate did not force a rebuild (builds=%d)", builds[alice])
	}
	if b2, _ := r.Resolve(ctx, bob); b2 != b1 || builds[bob] != 1 {
		t.Error("invalidating alice evicted bob")
	}
}

type errResolver struct{ err error }

func (e errResolver) Resolve(context.Context, uuid.UUID) (embeddings.Embedder, error) {
	return nil, e.err
}

// manyVectors answers one query with two vectors.
type manyVectors struct{ directionalStub }

func (manyVectors) Embed(context.Context, []string) ([][]float32, error) {
	return [][]float32{make([]float32, 768), make([]float32, 768)}, nil
}

func TestSearch_ErrorPaths(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"a"})
	ctx := t.Context()
	opts := embeddings.SearchOptions{UserID: f.userID}

	s := embeddings.NewSearcher(f.pool, errResolver{embeddings.ErrNoEmbedderForUser})
	if _, err := s.Search(ctx, "q", opts); !errors.Is(err, embeddings.ErrNoEmbedderForUser) || !strings.HasPrefix(err.Error(), "search: resolve embedder: ") {
		t.Errorf("resolve failure: err=%v", err)
	}

	stub.failNext.Store(true)
	s = embeddings.NewSearcher(f.pool, embeddings.StaticResolver{Embedder: stub})
	if _, err := s.Search(ctx, "q", opts); err == nil || err.Error() != "search: embed query: induced embed failure" {
		t.Errorf("embed failure: err=%v", err)
	}

	s = embeddings.NewSearcher(f.pool, embeddings.StaticResolver{Embedder: manyVectors{}})
	if _, err := s.Search(ctx, "q", opts); err == nil || err.Error() != "search: embedder returned 2 vectors" {
		t.Errorf("vector count: err=%v", err)
	}

	s = embeddings.NewSearcher(f.pool, embeddings.StaticResolver{Embedder: stub})
	// The query is trimmed before it reaches the embedder.
	if _, err := s.Search(ctx, "  padded  ", opts); err != nil {
		t.Fatalf("Search: %v", err)
	}
	stub.mu.Lock()
	last := stub.calls[len(stub.calls)-1]
	stub.mu.Unlock()
	if len(last) != 1 || last[0] != "padded" {
		t.Errorf("embedder received %q", last)
	}

	f.pool.Close()
	if _, err := s.Search(ctx, "q", opts); err == nil || !strings.HasPrefix(err.Error(), "search: ") {
		t.Errorf("query failure: err=%v", err)
	}
}

// lineCounter sends once per log line containing its phrase.
type lineCounter struct {
	phrase string
	hits   chan struct{}
}

func (l lineCounter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(l.phrase)) {
		select {
		case l.hits <- struct{}{}:
		default:
		}
	}
	return len(p), nil
}

// After the idle interval the loop polls again: a failing database is
// retried, and rows that arrive while idle are picked up.
func TestWorker_RunPollsAgainAfterIdleInterval(t *testing.T) {
	t.Parallel()

	t.Run("after a failed poll", func(t *testing.T) {
		t.Parallel()
		f, _, stub := newWorkerFixture(t, []string{"a"})
		lc := lineCounter{phrase: "embedding batch failed", hits: make(chan struct{}, 64)}
		w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: stub},
			embeddings.WorkerConfig{IdleInterval: time.Millisecond}, slog.New(slog.NewTextHandler(lc, nil)))
		f.pool.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		finished := make(chan struct{})
		go func() {
			w.Run(ctx)
			close(finished)
		}()
		<-lc.hits
		<-lc.hits
		cancel()
		<-finished
	})

	t.Run("after an empty poll", func(t *testing.T) {
		t.Parallel()
		f, _, stub := newWorkerFixture(t, nil)
		emb := notifyEmbedder{stubEmbedder: stub, done: make(chan int, 16)}
		w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: emb},
			embeddings.WorkerConfig{IdleInterval: time.Millisecond}, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		finished := make(chan struct{})
		go func() {
			w.Run(ctx)
			close(finished)
		}()
		// Let the loop idle through some empty polls first. The assertions
		// hold whether or not it has.
		time.Sleep(20 * time.Millisecond)
		if _, err := f.q.CreateMessage(ctx, store.CreateMessageParams{
			ID: uuid.New(), ContextID: f.cxID, Role: "user", Content: "arrived later",
		}); err != nil {
			t.Fatalf("CreateMessage: %v", err)
		}
		if got := <-emb.done; got != 1 {
			t.Errorf("batch size=%d want 1", got)
		}
		for len(pending(t, ctx, f.q)) > 0 {
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
		<-finished
		stub.mu.Lock()
		defer stub.mu.Unlock()
		if len(stub.calls) != 1 || stub.calls[0][0] != "arrived later" {
			t.Errorf("calls=%q", stub.calls)
		}
	})
}
