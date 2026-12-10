package embeddings_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jdpedrie/psmith/server/embeddings"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

// stubEmbedder is a deterministic Embedder: returns a 3-d unit vector
// padded with zeros to 768 dims (matching the messages column). Tracks
// each call so tests can assert batching/order.
type stubEmbedder struct {
	mu    sync.Mutex
	model string
	dim   int
	// returnDim, when set, is the length of the vectors Embed returns,
	// as a model does when the configured dimension is not its own.
	returnDim int
	calls     [][]string
	failNext  atomic.Bool
	// failAll fails every call, as an embedder that is down does.
	failAll atomic.Bool
	// refuse fails any call whose inputs include this text, as an
	// embedder does with an input past its context.
	refuse string
}

func newStub(model string) *stubEmbedder {
	return &stubEmbedder{model: model, dim: 768}
}

func (s *stubEmbedder) Model() string   { return s.model }
func (s *stubEmbedder) Dimensions() int { return s.dim }

func (s *stubEmbedder) Embed(_ context.Context, inputs []string) ([][]float32, error) {
	if s.failNext.Swap(false) || s.failAll.Load() {
		return nil, errors.New("induced embed failure")
	}
	if s.refuse != "" {
		for _, in := range inputs {
			if strings.HasPrefix(in, s.refuse) {
				return nil, errors.New("input too long")
			}
		}
	}
	s.mu.Lock()
	s.calls = append(s.calls, append([]string(nil), inputs...))
	s.mu.Unlock()
	out := make([][]float32, len(inputs))
	n := s.dim
	if s.returnDim > 0 {
		n = s.returnDim
	}
	for i, in := range inputs {
		v := make([]float32, n)
		// Reproducible per-input pattern.
		v[0] = float32(len(in))
		out[i] = v
	}
	return out, nil
}

// workerFixture is the worker-specific counterpart to the integration
// fixture in store_integration_test.go. Embedding tests need messages
// in the DB; this builds them via the same minimal seeding flow.
type workerFixture struct {
	pool   *pgxpool.Pool
	q      *store.Queries
	userID uuid.UUID
	cxID   uuid.UUID
	msgs   []store.Message
}

func newWorkerFixture(t *testing.T, contents []string) (*workerFixture, *embeddings.Worker, *stubEmbedder) {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	ctx := context.Background()

	u, err := q.CreateUser(ctx, store.CreateUserParams{
		ID: uuid.New(), Username: "worker-test-" + uuid.NewString()[:8], PasswordHash: "x",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	p, err := q.CreateProfile(ctx, store.CreateProfileParams{
		ID: uuid.New(), UserID: u.ID, Name: "worker",
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	tt := "worker"
	c, err := q.CreateConversation(ctx, store.CreateConversationParams{
		ID: uuid.New(), UserID: u.ID, ProfileID: p.ID, Title: &tt,
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	cx, err := q.CreateContext(ctx, store.CreateContextParams{
		ID: uuid.New(), ConversationID: c.ID, ContextActivationTime: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateContext: %v", err)
	}

	msgs := make([]store.Message, 0, len(contents))
	var parent *uuid.UUID
	for _, body := range contents {
		m, err := q.CreateMessage(ctx, store.CreateMessageParams{
			ID: uuid.New(), ContextID: cx.ID, ParentID: parent,
			Role: "user", Content: body,
		})
		if err != nil {
			t.Fatalf("CreateMessage: %v", err)
		}
		msgs = append(msgs, m)
		id := m.ID
		parent = &id
	}

	stub := newStub("stub-v1")
	w := embeddings.NewWorker(pool, embeddings.StaticResolver{Embedder: stub}, embeddings.WorkerConfig{
		BatchSize:    16,
		IdleInterval: 20 * time.Millisecond,
		BusyInterval: 1 * time.Millisecond,
	}, nil)
	return &workerFixture{pool: pool, q: q, userID: u.ID, cxID: cx.ID, msgs: msgs}, w, stub
}

func TestWorker_RunOnceEmbedsPendingRows(t *testing.T) {
	t.Parallel()
	f, w, stub := newWorkerFixture(t, []string{
		"hello", "world", "this is a test message",
	})

	got, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if got != len(f.msgs) {
		t.Errorf("embedded count=%d want %d", got, len(f.msgs))
	}

	// Stub should have been called once with all three inputs.
	if len(stub.calls) != 1 {
		t.Fatalf("stub call count=%d, want 1", len(stub.calls))
	}
	if len(stub.calls[0]) != len(f.msgs) {
		t.Errorf("first batch size=%d, want %d", len(stub.calls[0]), len(f.msgs))
	}

	// After the run, ListUnembeddedMessages should be empty.
	remaining, err := f.q.ListUnembeddedMessages(context.Background(), store.ListUnembeddedMessagesParams{MaxRows: 100})
	if err != nil {
		t.Fatalf("ListUnembedded: %v", err)
	}
	if len(remaining) != 0 {
		t.Errorf("worker left %d rows unembedded", len(remaining))
	}
}

func TestWorker_RunOnceNoopWhenEmpty(t *testing.T) {
	t.Parallel()
	_, w, stub := newWorkerFixture(t, nil)
	n, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if n != 0 {
		t.Errorf("empty queue returned n=%d", n)
	}
	if len(stub.calls) != 0 {
		t.Errorf("stub called on empty queue")
	}
}

func TestWorker_EmbedderErrorRecovers_RowsStayUnembedded(t *testing.T) {
	t.Parallel()
	f, w, stub := newWorkerFixture(t, []string{"alpha", "beta"})

	// The embedder is down: the batch fails and so does every row on
	// its own. Nothing is set aside, so the rows come back next loop.
	stub.failAll.Store(true)
	if n, err := w.RunOnce(context.Background()); err != nil || n != 0 {
		t.Errorf("RunOnce with the embedder down: n=%d err=%v, want 0 and nil", n, err)
	}
	remaining, err := f.q.ListUnembeddedMessages(context.Background(), store.ListUnembeddedMessagesParams{MaxRows: 100})
	if err != nil {
		t.Fatalf("ListUnembedded: %v", err)
	}
	if len(remaining) != 2 {
		t.Errorf("failed embed left %d rows; want 2 (both still pending)", len(remaining))
	}

	stub.failAll.Store(false)
	if got, err := w.RunOnce(context.Background()); err != nil || got != 2 {
		t.Errorf("recovery RunOnce got=%d err=%v want got=2 err=nil", got, err)
	}
	remaining, _ = f.q.ListUnembeddedMessages(context.Background(), store.ListUnembeddedMessagesParams{MaxRows: 100})
	if len(remaining) != 0 {
		t.Errorf("retry left %d unembedded", len(remaining))
	}
}

// One message the embedder refuses must not hold up the rest: the batch
// is retried a row at a time, the refused row is set aside, and the next
// poll reaches the rows behind it.
func TestWorker_ARefusedMessageDoesNotBlockTheRest(t *testing.T) {
	t.Parallel()
	// Two refused rows among the oldest: once both are pending they fill
	// a batch of 2 on their own unless the first was set aside.
	contents := []string{"far too long 1", "fine a", "far too long 2", "fine b", "fine c"}
	f, w, stub := newWorkerFixture(t, contents)
	stub.refuse = "far too long"

	// Batches of 2: the refused row is in the first, with one good row.
	_ = w
	w2 := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: stub}, embeddings.WorkerConfig{BatchSize: 2}, nil)
	total := 0
	for i := 0; i < 6; i++ {
		n, err := w2.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		total += n
	}
	if total != 3 {
		t.Errorf("embedded %d, want the 3 good rows", total)
	}
	remaining, err := f.q.ListUnembeddedMessages(context.Background(), store.ListUnembeddedMessagesParams{MaxRows: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 {
		t.Errorf("still pending: %+v, want only the two refused rows", remaining)
	}
}

// perUser resolves an embedder for some users and none for the rest.
type perUser map[uuid.UUID]embeddings.Embedder

func (p perUser) Resolve(_ context.Context, id uuid.UUID) (embeddings.Embedder, error) {
	if e, ok := p[id]; ok {
		return e, nil
	}
	return nil, embeddings.ErrNoEmbedderForUser
}

// A user with no embedder and a full batch of pending messages must not
// starve everyone who sorts after them.
func TestWorker_AUserWithNoEmbedderDoesNotStarveOthers(t *testing.T) {
	t.Parallel()
	f, _, stub := newWorkerFixture(t, []string{"one", "two", "three"})
	ctx := context.Background()

	// Whichever of the two users sorts first is the one without an
	// embedder, with more pending rows than a batch holds.
	other := f.addUser(t, []string{"x1", "x2", "x3"})
	has, hasNot := f.userID, other
	if bytesLess(has, hasNot) {
		has, hasNot = hasNot, has
	}
	w := embeddings.NewWorker(f.pool, perUser{has: stub}, embeddings.WorkerConfig{BatchSize: 2}, nil)
	total := 0
	for i := 0; i < 4; i++ {
		n, err := w.RunOnce(ctx)
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		total += n
	}
	if total != 3 {
		t.Errorf("embedded %d of the configured user's 3 messages", total)
	}
	remaining, err := f.q.ListUnembeddedMessages(ctx, store.ListUnembeddedMessagesParams{MaxRows: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range remaining {
		if r.UserID != hasNot {
			t.Errorf("message %s of the configured user is still pending", r.ID)
		}
	}
	if len(remaining) != 3 {
		t.Errorf("%d rows pending, want the other user's 3", len(remaining))
	}
}

func bytesLess(a, b uuid.UUID) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// addUser seeds a second user with a conversation holding these messages.
func (f *workerFixture) addUser(t *testing.T, contents []string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	u, err := f.q.CreateUser(ctx, store.CreateUserParams{
		ID: uuid.New(), Username: "worker-test-" + uuid.NewString()[:8], PasswordHash: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.q.CreateProfile(ctx, store.CreateProfileParams{ID: uuid.New(), UserID: u.ID, Name: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	tt := "worker"
	c, err := f.q.CreateConversation(ctx, store.CreateConversationParams{ID: uuid.New(), UserID: u.ID, ProfileID: p.ID, Title: &tt})
	if err != nil {
		t.Fatal(err)
	}
	cx, err := f.q.CreateContext(ctx, store.CreateContextParams{ID: uuid.New(), ConversationID: c.ID, ContextActivationTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	var parent *uuid.UUID
	for _, body := range contents {
		m, err := f.q.CreateMessage(ctx, store.CreateMessageParams{ID: uuid.New(), ContextID: cx.ID, ParentID: parent, Role: "user", Content: body})
		if err != nil {
			t.Fatal(err)
		}
		id := m.ID
		parent = &id
	}
	return u.ID
}

func TestWorker_RunLoopTerminatesOnContextCancel(t *testing.T) {
	t.Parallel()
	_, w, _ := newWorkerFixture(t, []string{"a", "b"})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()
	// Give Run a tick to start, then cancel. Should return promptly.
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s of cancel")
	}
}

func TestWorker_BatchSizeRespected(t *testing.T) {
	t.Parallel()
	// Five messages, batch size 2 → first batch is 2.
	f, _, stub := newWorkerFixture(t, []string{"m1", "m2", "m3", "m4", "m5"})

	// Re-construct the worker with batch 2 against the SAME pool so it
	// sees the fixture's seeded rows. (Each testutil.Pool(t) is a
	// fresh isolated DB — passing the fixture's pool keeps the data
	// visible to both workers.)
	w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: stub},
		embeddings.WorkerConfig{BatchSize: 2}, nil)

	// First RunOnce → 2 embedded.
	n, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if n != 2 {
		t.Errorf("first batch n=%d want 2", n)
	}
}

// The dimension is whatever the embedder is configured for; the column
// takes any length.
func TestWorker_StoresTheConfiguredDimension(t *testing.T) {
	t.Parallel()
	for _, dim := range []int{384, 1536, 3072} {
		f, _, _ := newWorkerFixture(t, []string{"one", "two"})
		stub := &stubEmbedder{model: "wide", dim: dim}
		w := embeddings.NewWorker(f.pool, embeddings.StaticResolver{Embedder: stub}, embeddings.WorkerConfig{}, nil)
		if n, err := w.RunOnce(context.Background()); err != nil || n != 2 {
			t.Fatalf("RunOnce at %d dimensions = %d, %v; want 2", dim, n, err)
		}
		m, err := f.q.GetMessageByID(context.Background(), f.msgs[0].ID)
		if err != nil || m.Embedding == nil {
			t.Fatalf("GetMessageByID: %v, embedding %v", err, m.Embedding)
		}
		if got := len(m.Embedding.Slice()); got != dim {
			t.Errorf("stored %d dimensions, want %d", got, dim)
		}
	}
}

// An embedder that returns the wrong length writes nothing, and its user
// steps aside so the owners sorted behind still get embedded.
func TestWorker_RejectsVectorsOfTheWrongDimension(t *testing.T) {
	t.Parallel()
	f, _, good := newWorkerFixture(t, []string{"one", "two", "three"})
	ctx := context.Background()
	other := f.addUser(t, []string{"x1", "x2", "x3"})
	ok, wrong := f.userID, other
	if bytesLess(ok, wrong) {
		ok, wrong = wrong, ok
	}
	bad := &stubEmbedder{model: "stub-v1", dim: 768, returnDim: 1536}
	w := embeddings.NewWorker(f.pool, perUser{ok: good, wrong: bad}, embeddings.WorkerConfig{BatchSize: 2}, nil)
	total := 0
	for i := 0; i < 4; i++ {
		n, err := w.RunOnce(ctx)
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		total += n
	}
	if total != 3 {
		t.Errorf("embedded %d rows, want the well-configured user's 3", total)
	}
	remaining, err := f.q.ListUnembeddedMessages(ctx, store.ListUnembeddedMessagesParams{MaxRows: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 3 {
		t.Errorf("%d rows pending, want the mismatched user's 3", len(remaining))
	}
	for _, r := range remaining {
		if r.UserID != wrong {
			t.Errorf("message %s of the well-configured user is still pending", r.ID)
		}
	}
	bad.mu.Lock()
	calls := len(bad.calls)
	bad.mu.Unlock()
	if calls != 1 {
		t.Errorf("the mismatched embedder was called %d times, want 1: every row fails the same way", calls)
	}
}

// A hidden expiring block is the model's scratch text. It never reaches the
// chat, so it must not be what a search finds.
func TestWorker_HiddenExpiringBlocksAreNotEmbedded(t *testing.T) {
	t.Parallel()
	_, w, stub := newWorkerFixture(t, []string{
		"<expires after=\"2\">Status: day 3.</expires>\n\n<expires after=\"2\" hidden>SECRET plan</expires>\n\nThe door opens.",
	})
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(stub.calls) != 1 || len(stub.calls[0]) != 1 {
		t.Fatalf("calls = %v", stub.calls)
	}
	if got, want := stub.calls[0][0], "Status: day 3.\n\nThe door opens."; got != want {
		t.Errorf("embedded %q, want %q", got, want)
	}
}
