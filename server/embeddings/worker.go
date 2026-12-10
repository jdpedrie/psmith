package embeddings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/pgvector/pgvector-go"
)

// Resolver returns the Embedder configured for a given user, or
// ErrNoEmbedderForUser if the user hasn't configured one. The Worker
// uses it to pick the right embedder per message batch; the Searcher
// uses it for per-query embedding. Caching is the resolver's
// responsibility — Worker calls Resolve repeatedly during steady
// state, so a non-cached implementation will hammer the DB.
type Resolver interface {
	Resolve(ctx context.Context, userID uuid.UUID) (Embedder, error)
}

// ErrNoEmbedderForUser is the sentinel a Resolver returns when the
// user hasn't configured an embedder (no user_embedder_config row,
// or the row has enabled=false). The worker treats these messages
// as "skip for now" — they get picked up the next time around if
// the user configures one.
var ErrNoEmbedderForUser = errors.New("embeddings: no embedder configured for user")

// Worker runs an embedding loop: it polls `messages` for unembedded
// rows, groups them by owner, asks the Resolver for that owner's
// Embedder, and writes the resulting vectors back.
//
// Polling-not-pushed by design — the partial
// `messages_unembedded_created_at` index makes the lookup query free
// even on a million-row catalogue. The Resolver layer means each
// user can choose their own embedder (real OpenAI for one,
// nomic-embed-text via Ollama for another) and the worker still
// fans out from a single goroutine.
type Worker struct {
	pool     *pgxpool.Pool
	q        *store.Queries
	resolver Resolver
	cfg      WorkerConfig
	log      *slog.Logger

	// Rows the next polls leave out, each until its time. Only the
	// loop's goroutine touches these.
	skipUsers    map[uuid.UUID]time.Time
	skipMessages map[uuid.UUID]time.Time
}

// WorkerConfig is the tunable shape. Zero values pick sensible
// defaults so callers can NewWorker with `WorkerConfig{}` and get a
// working loop.
type WorkerConfig struct {
	// BatchSize is the number of messages fetched per poll. The
	// worker groups them by user; each user-group is then handed
	// to that user's embedder as one batched Embed call. Default
	// 32. Larger batches give better throughput but worse
	// cancellation latency; 32 is a good compromise on CPU.
	BatchSize int

	// IdleInterval is how long the loop sleeps when there are no
	// unembedded rows to process. Default 10s.
	IdleInterval time.Duration

	// BusyInterval is the tiny sleep between back-to-back full
	// batches — lets a Run() loop yield CPU when racing against
	// a heavy ingest. Default 100ms.
	BusyInterval time.Duration

	// NoEmbedderRetry is how long a user with no embedder, or one whose
	// embedder returns vectors of the wrong dimension, is left out of
	// the poll before the worker asks again. Default 1m.
	NoEmbedderRetry time.Duration

	// RefusedRetry is how long a message an embedder refused is left
	// out of the poll. Default 1h.
	RefusedRetry time.Duration
}

// NewWorker wires the dependencies. Doesn't start the loop — call
// Run(ctx) from a goroutine when you want it running.
func NewWorker(pool *pgxpool.Pool, resolver Resolver, cfg WorkerConfig, log *slog.Logger) *Worker {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 32
	}
	if cfg.IdleInterval <= 0 {
		cfg.IdleInterval = 10 * time.Second
	}
	if cfg.BusyInterval < 0 {
		cfg.BusyInterval = 0
	}
	if cfg.BusyInterval == 0 {
		cfg.BusyInterval = 100 * time.Millisecond
	}
	if cfg.NoEmbedderRetry <= 0 {
		cfg.NoEmbedderRetry = time.Minute
	}
	if cfg.RefusedRetry <= 0 {
		cfg.RefusedRetry = time.Hour
	}
	if log == nil {
		log = slog.Default()
	}
	return &Worker{
		pool:         pool,
		q:            store.New(pool),
		resolver:     resolver,
		cfg:          cfg,
		log:          log.With("component", "embeddings.worker"),
		skipUsers:    map[uuid.UUID]time.Time{},
		skipMessages: map[uuid.UUID]time.Time{},
	}
}

// Run loops forever, terminating only when ctx is cancelled. Errors
// during a single batch are logged and the loop continues — a flaky
// embedder shouldn't be able to kill the worker. (A persistent error
// will spam logs; if that becomes painful add exponential backoff.)
func (w *Worker) Run(ctx context.Context) {
	w.log.Info("embedding worker started",
		"batch_size", w.cfg.BatchSize,
		"idle_interval", w.cfg.IdleInterval)
	defer w.log.Info("embedding worker stopped")

	for {
		if ctx.Err() != nil {
			return
		}
		n, err := w.RunOnce(ctx)
		if err != nil {
			w.log.Warn("embedding batch failed", "error", err)
			if !sleep(ctx, w.cfg.IdleInterval) {
				return
			}
			continue
		}
		if n == 0 {
			if !sleep(ctx, w.cfg.IdleInterval) {
				return
			}
			continue
		}
		if !sleep(ctx, w.cfg.BusyInterval) {
			return
		}
	}
}

// RunOnce processes a single batch and returns the count embedded.
// Returns (0, nil) when there's nothing to do. Exported so tests can
// drive the worker deterministically without managing the loop.
//
// A poll that embeds nothing but sets rows aside polls again at once:
// the rows behind them shouldn't wait out an idle sleep.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	// Bounded so a pass can't spin: each round sets aside at least one
	// user or message, and the idle sleep picks up whatever is left.
	for round := 0; ; round++ {
		written, setAside, err := w.poll(ctx)
		if err != nil || written > 0 || !setAside || round == 7 || ctx.Err() != nil {
			return written, err
		}
	}
}

// poll fetches one batch and embeds it. setAside reports that it added
// to the skip lists, so the next poll will see different rows.
func (w *Worker) poll(ctx context.Context) (written int, setAside bool, err error) {
	now := time.Now()
	rows, err := w.q.ListUnembeddedMessages(ctx, store.ListUnembeddedMessagesParams{
		SkipUsers:    live(w.skipUsers, now),
		SkipMessages: live(w.skipMessages, now),
		MaxRows:      int32(w.cfg.BatchSize),
	})
	if err != nil {
		return 0, false, fmt.Errorf("list unembedded: %w", err)
	}

	// The query orders by user, so one owner's rows are adjacent.
	for start := 0; start < len(rows); {
		end := start + 1
		for end < len(rows) && rows[end].UserID == rows[start].UserID {
			end++
		}
		got, aside := w.embedGroup(ctx, rows[start].UserID, rows[start:end])
		written += got
		setAside = setAside || aside
		start = end
	}
	return written, setAside, nil
}

// embedGroup embeds one owner's rows. A batch the embedder refuses is
// retried a row at a time: one oversized message must not hold up the
// rest. Rows refused on their own are set aside; if every row fails the
// embedder itself is down, and nothing is set aside.
func (w *Worker) embedGroup(ctx context.Context, userID uuid.UUID, rows []store.ListUnembeddedMessagesRow) (written int, setAside bool) {
	got, err := w.embedUserBatch(ctx, userID, rows)
	if err == nil {
		return got, false
	}
	if errors.Is(err, ErrNoEmbedderForUser) {
		// The steady state for users who haven't opted in.
		w.skipUsers[userID] = time.Now().Add(w.cfg.NoEmbedderRetry)
		return 0, true
	}
	if errors.Is(err, ErrDimensionMismatch) {
		// Every row fails the same way until the user fixes the setting,
		// so a row-at-a-time retry is wasted calls, and leaving the user
		// in the poll would starve the owners sorted behind them.
		w.skipUsers[userID] = time.Now().Add(w.cfg.NoEmbedderRetry)
		w.log.Warn("embedder dimension does not match its config; setting the user aside",
			"user_id", userID, "retry_in", w.cfg.NoEmbedderRetry, "error", err)
		return 0, true
	}
	if len(rows) == 1 || ctx.Err() != nil {
		w.log.Warn("embed batch for user failed; will retry next loop",
			"user_id", userID, "size", len(rows), "error", err)
		return 0, false
	}

	var refused []uuid.UUID
	var lastErr error
	for i := range rows {
		got, err := w.embedUserBatch(ctx, userID, rows[i:i+1])
		if err != nil {
			refused = append(refused, rows[i].ID)
			lastErr = err
			continue
		}
		written += got
	}
	if written == 0 {
		w.log.Warn("embed batch for user failed; will retry next loop",
			"user_id", userID, "size", len(rows), "error", err)
		return 0, false
	}
	until := time.Now().Add(w.cfg.RefusedRetry)
	for _, id := range refused {
		w.skipMessages[id] = until
		w.log.Warn("embedder refused a message; setting it aside",
			"user_id", userID, "message_id", id, "retry_in", w.cfg.RefusedRetry, "error", lastErr)
	}
	return written, len(refused) > 0
}

// live drops entries whose time has passed and returns the rest.
func live(skip map[uuid.UUID]time.Time, now time.Time) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(skip))
	for id, until := range skip {
		if now.After(until) {
			delete(skip, id)
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

// embedUserBatch is the per-owner inner loop. Resolves the user's
// Embedder, calls it on the group's contents, writes results back.
func (w *Worker) embedUserBatch(ctx context.Context, userID uuid.UUID, rows []store.ListUnembeddedMessagesRow) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	embedder, err := w.resolver.Resolve(ctx, userID)
	if err != nil {
		return 0, err
	}
	inputs := make([]string, len(rows))
	for i, r := range rows {
		// Hidden expiring blocks never reach the chat, so they stay out of
		// what search can find. The worker has no pipeline, so it reads
		// the tag as written whether or not the conversation has it on.
		inputs[i] = pluginapi.UnwrapExpiringBlocks(r.Content, embeddedInlineTag)
	}
	vectors, err := embedder.Embed(ctx, inputs)
	if err != nil {
		return 0, fmt.Errorf("embed: %w", err)
	}
	if len(vectors) != len(rows) {
		return 0, fmt.Errorf("embedder returned %d vectors for %d inputs",
			len(vectors), len(rows))
	}
	if err := CheckDimensions(vectors, embedder.Dimensions()); err != nil {
		return 0, err
	}
	model := embedder.Model()
	now := time.Now().UTC()
	written := 0
	for i, r := range rows {
		v := pgvector.NewVector(vectors[i])
		if err := w.writeOne(ctx, r.ID, v, model, now); err != nil {
			w.log.Warn("embedding write failed; will retry on next pass",
				"message_id", r.ID, "error", err)
			continue
		}
		written++
	}
	return written, nil
}

func (w *Worker) writeOne(ctx context.Context, id uuid.UUID, v pgvector.Vector, model string, at time.Time) error {
	mdl := model
	t := at
	return w.q.SetMessageEmbedding(ctx, store.SetMessageEmbeddingParams{
		ID:             id,
		Embedding:      &v,
		EmbeddingModel: &mdl,
		EmbeddingAt:    &t,
	})
}

// sleep is context-aware. Returns false when ctx is done so the caller
// can break out of the loop without a stray Sleep on shutdown.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// --- StaticResolver: the simple cache that wraps a single Embedder ---

// StaticResolver returns the same Embedder for every user. Useful
// when PSMITH_EMBEDDER configures a server-wide default — every user
// shares one embedder instance and there's no per-user lookup.
// Tests use this too.
type StaticResolver struct {
	Embedder Embedder
}

func (s StaticResolver) Resolve(_ context.Context, _ uuid.UUID) (Embedder, error) {
	if s.Embedder == nil {
		return nil, ErrNoEmbedderForUser
	}
	return s.Embedder, nil
}

// --- CachingResolver: per-user with a build function + invalidation ---

// CachingResolver builds embedders on demand and caches them per
// user. Build is called once per user, and again only after a
// matching Invalidate call (e.g. the user updated their config). All
// the database / decrypt machinery lives in the Build closure;
// CachingResolver itself is sync-primitive housekeeping.
type CachingResolver struct {
	// Build constructs the user's Embedder. Return
	// (nil, ErrNoEmbedderForUser) when the user has no config —
	// the cache skips populating in that case.
	Build func(ctx context.Context, userID uuid.UUID) (Embedder, error)

	mu    sync.Mutex
	cache map[uuid.UUID]Embedder
}

func (c *CachingResolver) Resolve(ctx context.Context, userID uuid.UUID) (Embedder, error) {
	c.mu.Lock()
	if c.cache != nil {
		if e, ok := c.cache[userID]; ok {
			c.mu.Unlock()
			return e, nil
		}
	}
	c.mu.Unlock()

	// Build outside the lock so a slow upstream (Ollama down,
	// real OpenAI slow) doesn't block other users' Resolves.
	e, err := c.Build(ctx, userID)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = map[uuid.UUID]Embedder{}
	}
	c.cache[userID] = e
	return e, nil
}

// Invalidate drops the cached Embedder for a user — call from the
// SetEmbedderConfig RPC handler so the next batch picks up the new
// config without a process restart.
func (c *CachingResolver) Invalidate(userID uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.cache, userID)
}

var embeddedInlineTag = []pluginapi.ExpiringRule{{Inline: true, After: -1}}
