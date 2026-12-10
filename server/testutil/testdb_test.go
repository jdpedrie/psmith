package testutil

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPool_GivesEachCallItsOwnMigratedDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, b := Pool(t), Pool(t)

	var nameA, nameB string
	if err := a.QueryRow(ctx, `SELECT current_database()`).Scan(&nameA); err != nil {
		t.Fatalf("query a: %v", err)
	}
	if err := b.QueryRow(ctx, `SELECT current_database()`).Scan(&nameB); err != nil {
		t.Fatalf("query b: %v", err)
	}
	if nameA == nameB {
		t.Fatalf("both pools point at %q", nameA)
	}

	// Migrated: the schema is there and empty.
	var users int
	if err := a.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&users); err != nil {
		t.Fatalf("users table missing from a fresh database: %v", err)
	}
	if users != 0 {
		t.Errorf("fresh database has %d users", users)
	}

	// Isolated: a write through one pool is invisible through the other.
	if _, err := a.Exec(ctx, `CREATE TABLE only_in_a (id int)`); err != nil {
		t.Fatalf("create table in a: %v", err)
	}
	var visible bool
	if err := b.QueryRow(ctx, `SELECT to_regclass('only_in_a') IS NOT NULL`).Scan(&visible); err != nil {
		t.Fatalf("probe b: %v", err)
	}
	if visible {
		t.Error("a table created in one test database shows up in the other")
	}

	// pgvector comes from template1; without it the embeddings migrations fail.
	var hasVector bool
	if err := a.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector')`).Scan(&hasVector); err != nil {
		t.Fatalf("probe extension: %v", err)
	}
	if !hasVector {
		t.Error("vector extension missing from the test database")
	}
}

func TestMigrationsDir_PointsAtTheGooseMigrations(t *testing.T) {
	t.Parallel()
	dir := migrationsDir()
	if !filepath.IsAbs(dir) {
		t.Errorf("migrationsDir() = %q, want an absolute path", dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "00001_initial.sql")); err != nil {
		t.Errorf("first migration not found under %q: %v", dir, err)
	}
}

func TestEnvOr(t *testing.T) {
	t.Setenv("TESTUTIL_ENVOR_SET", "from-env")
	t.Setenv("TESTUTIL_ENVOR_EMPTY", "")
	if got := envOr("TESTUTIL_ENVOR_SET", "fallback"); got != "from-env" {
		t.Errorf("set variable: got %q", got)
	}
	if got := envOr("TESTUTIL_ENVOR_EMPTY", "fallback"); got != "fallback" {
		t.Errorf("empty variable: got %q, want the fallback", got)
	}
	if got := envOr("TESTUTIL_ENVOR_UNSET_"+t.Name(), "fallback"); got != "fallback" {
		t.Errorf("unset variable: got %q, want the fallback", got)
	}
}
