package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

// stubQuerier answers GetUserMCPServer and nothing else; any other call
// panics on the nil embedded interface, which is the point.
type stubQuerier struct {
	store.Querier
	row store.UserMcpServer
	err error
}

func (s stubQuerier) GetUserMCPServer(context.Context, uuid.UUID) (store.UserMcpServer, error) {
	return s.row, s.err
}

type brokenCipher struct{ crypto.Nop }

func (brokenCipher) Decrypt([]byte) ([]byte, error) { return nil, errors.New("wrong master key") }

func TestLoad_ReturnsRowAndSpecForOwner(t *testing.T) {
	t.Parallel()
	q, user, row := seed(t)
	got, spec, err := Load(context.Background(), q, crypto.Nop{}, user.ID, row.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.ID != row.ID || got.Name != "Firecrawl" {
		t.Errorf("row = %+v", got)
	}
	if spec.Transport != "http" || spec.URL != "https://mcp.example.test/rpc" ||
		spec.Headers != "Authorization: Bearer secret-token" || spec.ToolPrefix != "fc" {
		t.Errorf("spec = %+v", spec)
	}
}

func TestLoad_NotFoundCases(t *testing.T) {
	t.Parallel()
	q, user, row := seed(t)
	ctx := context.Background()

	if _, _, err := Load(ctx, q, crypto.Nop{}, user.ID, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing row: err = %v, want ErrNotFound", err)
	}
	// A foreign row must be indistinguishable from a missing one, and must
	// not hand back the decrypted spec.
	_, spec, err := Load(ctx, q, crypto.Nop{}, uuid.New(), row.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign row: err = %v, want ErrNotFound", err)
	}
	if spec != (SpecConfig{}) {
		t.Errorf("foreign row leaked its spec: %+v", spec)
	}
}

func TestLoad_DatabaseErrorIsNotMaskedAsNotFound(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	pool.Close()

	_, _, err := Load(context.Background(), q, crypto.Nop{}, uuid.New(), uuid.New())
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want the underlying database failure", err)
	}
}

func TestLoad_DecryptAndDecodeFailures(t *testing.T) {
	t.Parallel()
	owner, id := uuid.New(), uuid.New()
	ctx := context.Background()

	encrypted := stubQuerier{row: store.UserMcpServer{ID: id, UserID: owner, ConfigEncrypted: []byte("ciphertext")}}
	_, _, err := Load(ctx, encrypted, brokenCipher{}, owner, id)
	if err == nil || !strings.Contains(err.Error(), "decrypt user_mcp_servers."+id.String()) || !strings.Contains(err.Error(), "wrong master key") {
		t.Errorf("decrypt failure: err = %v", err)
	}

	garbled := stubQuerier{row: store.UserMcpServer{ID: id, UserID: owner, ConfigEncrypted: []byte("{not json")}}
	_, _, err = Load(ctx, garbled, crypto.Nop{}, owner, id)
	if err == nil || !strings.Contains(err.Error(), "decode user_mcp_servers."+id.String()) {
		t.Errorf("decode failure: err = %v", err)
	}

	// A row with no stored config is a valid, empty spec.
	empty := stubQuerier{row: store.UserMcpServer{ID: id, UserID: owner, Name: "Bare"}}
	row, spec, err := Load(ctx, empty, crypto.Nop{}, owner, id)
	if err != nil || spec != (SpecConfig{}) || row.Name != "Bare" {
		t.Errorf("empty config: row=%+v spec=%+v err=%v", row, spec, err)
	}
}

func TestResolve_MalformedReference(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// No query should run for an id that doesn't parse.
	q := stubQuerier{err: errors.New("must not be called")}

	_, _, err := Resolve(ctx, q, crypto.Nop{}, uuid.New(), "mcp:not-a-uuid", nil, true)
	if err == nil || !strings.Contains(err.Error(), `malformed MCP server reference "mcp:not-a-uuid"`) {
		t.Errorf("strict: err = %v", err)
	}

	name, cfg, err := Resolve(ctx, q, crypto.Nop{}, uuid.New(), "mcp:not-a-uuid", json.RawMessage(`{"url":"https://x"}`), false)
	if err != nil || name != BaseName || string(cfg) != `{}` {
		t.Errorf("lenient: (%q, %s, %v), want the inert mcp config", name, cfg, err)
	}
}

func TestResolve_LoadFailurePropagatesEvenWhenLenient(t *testing.T) {
	t.Parallel()
	boom := errors.New("connection refused")
	q := stubQuerier{err: boom}
	for _, strict := range []bool{true, false} {
		_, cfg, err := Resolve(context.Background(), q, crypto.Nop{}, uuid.New(), RefName(uuid.New()), nil, strict)
		if !errors.Is(err, boom) {
			t.Errorf("strict=%v: err = %v, want the database failure (only a dangling ref degrades)", strict, err)
		}
		if cfg != nil {
			t.Errorf("strict=%v: config returned alongside an error: %s", strict, cfg)
		}
	}
	// pgx.ErrNoRows is the one failure that reads as dangling.
	name, cfg, err := Resolve(context.Background(), stubQuerier{err: pgx.ErrNoRows}, crypto.Nop{}, uuid.New(), RefName(uuid.New()), nil, false)
	if err != nil || name != BaseName || string(cfg) != `{}` {
		t.Errorf("dangling lenient: (%q, %s, %v)", name, cfg, err)
	}
}

func TestResolve_MalformedAttachConfigFallsBackToSpec(t *testing.T) {
	t.Parallel()
	q, user, row := seed(t)
	name, cfg, err := Resolve(context.Background(), q, crypto.Nop{}, user.ID, RefName(row.ID), json.RawMessage(`{broken`), true)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(cfg, &got); err != nil {
		t.Fatalf("merged config is not JSON: %v", err)
	}
	if name != BaseName || got["url"] != "https://mcp.example.test/rpc" || got["tool_prefix"] != "fc" || got["label"] != "Firecrawl" {
		t.Errorf("a malformed attach blob should leave the registry spec intact, got %v", got)
	}
}

func TestResolve_NonStringOverridesApply(t *testing.T) {
	t.Parallel()
	q, user, row := seed(t)
	_, cfg, err := Resolve(context.Background(), q, crypto.Nop{}, user.ID, RefName(row.ID),
		json.RawMessage(`{"timeout_seconds":30,"label":"spoofed","url":""}`), true)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(cfg, &got); err != nil {
		t.Fatalf("merged config: %v", err)
	}
	if got["timeout_seconds"] != float64(30) {
		t.Errorf("non-string attach values should pass through: %v", got)
	}
	if got["url"] != "https://mcp.example.test/rpc" {
		t.Errorf("an empty attach string cleared the registry default: %v", got["url"])
	}
	// The label always comes from the registry row, whatever the attach config says.
	if got["label"] != "Firecrawl" {
		t.Errorf("label = %v, want the server's registered name", got["label"])
	}
}
