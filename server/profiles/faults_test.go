package profiles

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/store"
)

var errInjected = errors.New("injected fault")

// faultDB fails one named sqlc query and passes everything else through to
// the real database, so a test can reach the error branch behind a statement
// that only runs after several others have succeeded.
//
// Statements issued inside a transaction bypass it: Queries.WithTx swaps the
// handle for the pgx.Tx.
type faultDB struct {
	inner  store.DBTX
	marker string
	err    error
	skip   atomic.Int32
}

// failOn fails `query` (the sqlc name) with err after letting the first
// `skip` executions of it through.
func failOn(inner store.DBTX, query string, skip int, err error) *faultDB {
	f := &faultDB{inner: inner, marker: "-- name: " + query + " ", err: err}
	f.skip.Store(int32(skip))
	return f
}

func (f *faultDB) hit(sql string) bool {
	if !strings.Contains(sql, f.marker) {
		return false
	}
	return f.skip.Add(-1) < 0
}

func (f *faultDB) Exec(ctx context.Context, sql string, args ...interface{}) (pgconn.CommandTag, error) {
	if f.hit(sql) {
		return pgconn.CommandTag{}, f.err
	}
	return f.inner.Exec(ctx, sql, args...)
}

func (f *faultDB) Query(ctx context.Context, sql string, args ...interface{}) (pgx.Rows, error) {
	if f.hit(sql) {
		return nil, f.err
	}
	return f.inner.Query(ctx, sql, args...)
}

func (f *faultDB) QueryRow(ctx context.Context, sql string, args ...interface{}) pgx.Row {
	if f.hit(sql) {
		return errRow{f.err}
	}
	return f.inner.QueryRow(ctx, sql, args...)
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// faultSvc is a Service whose non-transactional queries go through a faultDB.
func faultSvc(pool *pgxpool.Pool, query string, skip int) *Service {
	return NewService(store.New(failOn(pool, query, skip, errInjected)), pool, crypto.Nop{})
}

// assertInjected checks that the injected fault is what surfaced, so a
// misspelled query name cannot pass as coverage of the branch.
func assertInjected(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errInjected) {
		t.Fatalf("want the injected fault, got %v", err)
	}
}

// closedPool returns a pool on the same database that refuses every Begin.
func closedPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.NewWithConfig(context.Background(), pool.Config())
	if err != nil {
		t.Fatalf("second pool: %v", err)
	}
	p.Close()
	return p
}

var errCipher = errors.New("cipher unavailable")

// brokenCipher fails the selected direction and is the identity otherwise.
type brokenCipher struct{ encrypt, decrypt bool }

func (c brokenCipher) Encrypt(p []byte) ([]byte, error) {
	if c.encrypt {
		return nil, errCipher
	}
	return p, nil
}

func (c brokenCipher) Decrypt(p []byte) ([]byte, error) {
	if c.decrypt {
		return nil, errCipher
	}
	return p, nil
}

var sealPrefix = []byte("sealed:")

// markingCipher makes ciphertext visibly different from plaintext, so a test
// can tell a sealed column from one that was written in the clear.
type markingCipher struct{}

func (markingCipher) Encrypt(p []byte) ([]byte, error) {
	return append(append([]byte{}, sealPrefix...), p...), nil
}

func (markingCipher) Decrypt(c []byte) ([]byte, error) {
	if !bytes.HasPrefix(c, sealPrefix) {
		return nil, errors.New("not sealed by markingCipher")
	}
	return c[len(sealPrefix):], nil
}
