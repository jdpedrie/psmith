package embeddings_test

import (
	"context"
	"io/fs"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/jdpedrie/psmith/db"
	"github.com/jdpedrie/psmith/server/store"
)

// The Down of 00058 has to put vector(768) back over a table that may hold
// other lengths: it keeps the 768 rows, clears the rest whole (the triple
// CHECK refuses a partial clear), and restores the HNSW index. Up then
// takes any length again.
func TestMigration_EmbeddingAnyDimension_DownAndUp(t *testing.T) {
	t.Parallel()
	f := newEmbedFixture(t)
	ctx := context.Background()
	model := "m"
	now := time.Now().UTC()
	set := func(id uuid.UUID, dims int) error {
		v := vecN(dims, 1, 0, 0)
		return f.q.SetMessageEmbedding(ctx, store.SetMessageEmbeddingParams{
			ID: id, Embedding: &v, EmbeddingModel: &model, EmbeddingAt: &now,
		})
	}
	if err := set(f.msgs[0].ID, 768); err != nil {
		t.Fatalf("seed 768: %v", err)
	}
	if err := set(f.msgs[1].ID, 1536); err != nil {
		t.Fatalf("seed 1536: %v", err)
	}

	sqlDB := stdlib.OpenDBFromPool(f.pool)
	defer sqlDB.Close()
	dir, err := fs.Sub(db.Migrations, "migrations")
	if err != nil {
		t.Fatalf("migrations dir: %v", err)
	}
	migrations, err := goose.NewProvider(goose.DialectPostgres, sqlDB, dir)
	if err != nil {
		t.Fatalf("goose provider: %v", err)
	}
	if _, err := migrations.DownTo(ctx, 57); err != nil {
		t.Fatalf("down to 57: %v", err)
	}
	// Each connection caches the row shape of the statements it prepared,
	// and a column type change invalidates that. A server restart does
	// the same job in production.
	f.pool.Reset()

	kept, err := f.q.GetMessageByID(ctx, f.msgs[0].ID)
	if err != nil || kept.Embedding == nil {
		t.Errorf("the 768-dimension vector did not survive Down (err %v)", err)
	}
	cleared, err := f.q.GetMessageByID(ctx, f.msgs[1].ID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if cleared.Embedding != nil || cleared.EmbeddingModel != nil || cleared.EmbeddingAt != nil {
		t.Error("the 1536-dimension row kept part of its embedding triple after Down")
	}
	if err := set(f.msgs[2].ID, 1536); err == nil {
		t.Error("vector(768) accepted a 1536-dimension vector after Down")
	}
	var indexes int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_indexes WHERE tablename = 'messages' AND indexname = 'messages_embedding_hnsw'`).Scan(&indexes); err != nil || indexes != 1 {
		t.Errorf("HNSW index after Down: count %d, err %v", indexes, err)
	}

	if _, err := migrations.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	f.pool.Reset()
	if err := set(f.msgs[2].ID, 1536); err != nil {
		t.Errorf("a 1536-dimension vector after Up: %v", err)
	}
	if kept, err := f.q.GetMessageByID(ctx, f.msgs[0].ID); err != nil || kept.Embedding == nil {
		t.Errorf("the 768-dimension vector did not survive Up (err %v)", err)
	}
}
