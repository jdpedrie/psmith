package embeddings

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNewWorker_Defaults(t *testing.T) {
	t.Parallel()
	w := NewWorker(nil, StaticResolver{}, WorkerConfig{BusyInterval: -time.Second}, nil)
	want := WorkerConfig{
		BatchSize: 32, IdleInterval: 10 * time.Second, BusyInterval: 100 * time.Millisecond,
		NoEmbedderRetry: time.Minute, RefusedRetry: time.Hour,
	}
	if w.cfg != want {
		t.Errorf("cfg=%+v want %+v", w.cfg, want)
	}
	if w.log == nil {
		t.Error("nil logger not replaced")
	}

	set := WorkerConfig{BatchSize: 5, IdleInterval: time.Second, BusyInterval: time.Millisecond, NoEmbedderRetry: 2 * time.Second, RefusedRetry: 3 * time.Second}
	if got := NewWorker(nil, StaticResolver{}, set, nil).cfg; got != set {
		t.Errorf("explicit config overridden: %+v", got)
	}
}

func TestLive_DropsExpiredEntries(t *testing.T) {
	t.Parallel()
	now := time.Now()
	expired, current := uuid.New(), uuid.New()
	skip := map[uuid.UUID]time.Time{expired: now.Add(-time.Second), current: now.Add(time.Second)}
	got := live(skip, now)
	if len(got) != 1 || got[0] != current {
		t.Errorf("live=%v want [%s]", got, current)
	}
	if _, ok := skip[expired]; ok {
		t.Error("expired entry left in the map")
	}
	if got := live(map[uuid.UUID]time.Time{}, now); got == nil || len(got) != 0 {
		t.Errorf("empty skip list must be a non-nil empty slice (it binds as a SQL array); got %#v", got)
	}
}

func TestSleep(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	if !sleep(ctx, 0) || !sleep(ctx, -time.Second) || !sleep(ctx, time.Millisecond) {
		t.Error("sleep on a live context must report true")
	}
	cancel()
	if sleep(ctx, 0) {
		t.Error("zero sleep on a dead context must report false")
	}
	start := time.Now()
	if sleep(ctx, time.Hour) {
		t.Error("sleep on a dead context must report false")
	}
	if time.Since(start) > time.Minute {
		t.Error("sleep did not return on cancellation")
	}
}
