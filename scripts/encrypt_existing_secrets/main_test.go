package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/testutil"
)

type seeded struct {
	userID, plainProvider, doneProvider, profileID uuid.UUID
}

// seed writes one plaintext row into each of the three tables, plus a
// provider that is already encrypted and a plugin row with no config at all.
func seed(t *testing.T, pool *pgxpool.Pool) seeded {
	t.Helper()
	ctx := t.Context()
	s := seeded{userID: uuid.New(), plainProvider: uuid.New(), doneProvider: uuid.New(), profileID: uuid.New()}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, username, password_hash) VALUES ($1, 'ada', 'x')`, []any{s.userID}},
		{`INSERT INTO user_model_providers (id, user_id, type, label, config) VALUES ($1, $2, 'openai', 'Plain', '{"api_key": "sk-plain"}')`,
			[]any{s.plainProvider, s.userID}},
		{`INSERT INTO user_model_providers (id, user_id, type, label, config, config_encrypted) VALUES ($1, $2, 'openai', 'Done', NULL, 'already')`,
			[]any{s.doneProvider, s.userID}},
		{`INSERT INTO profiles (id, user_id, name) VALUES ($1, $2, 'P')`, []any{s.profileID, s.userID}},
		{`INSERT INTO profile_plugins (profile_id, ordinal, plugin_name, config) VALUES ($1, 0, 'brave_search', '{"api_key": "brave"}')`,
			[]any{s.profileID}},
		{`INSERT INTO profile_plugins (profile_id, ordinal, plugin_name, config) VALUES ($1, 1, 'no_config', NULL)`,
			[]any{s.profileID}},
		{`INSERT INTO user_plugin_settings (user_id, plugin_name, config) VALUES ($1, 'brave_search', '{"api_key": "global"}')`,
			[]any{s.userID}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed %q: %v", stmt.sql, err)
		}
	}
	return s
}

func testKey(t *testing.T) (string, *crypto.AESGCM) {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	c, err := crypto.NewAESGCM(key)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(key), c
}

// decrypted reads one row's two config columns and returns the plaintext
// column (nil when NULL) and the decrypted ciphertext.
func decrypted(t *testing.T, pool *pgxpool.Pool, c crypto.Cipher, query string, args ...any) (plain *string, dec string) {
	t.Helper()
	var enc []byte
	if err := pool.QueryRow(t.Context(), query, args...).Scan(&plain, &enc); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if enc == nil {
		return plain, ""
	}
	out, err := c.Decrypt(enc)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	return plain, string(out)
}

func TestRun_EncryptsPlaintextRowsAndIsIdempotent(t *testing.T) {
	pool := testutil.Pool(t)
	s := seed(t, pool)
	keyB64, cipher := testKey(t)
	t.Setenv("PSMITH_DSN", pool.Config().ConnString())
	t.Setenv(crypto.EnvKeyVar, keyB64)
	t.Setenv(crypto.EnvDevAutoKey, "")

	var stdout bytes.Buffer
	if err := run(t.Context(), &stdout); err != nil {
		t.Fatalf("run: %v", err)
	}
	const first = "user_model_providers: encrypted 1 rows\nprofile_plugins: encrypted 1 rows\nuser_plugin_settings: encrypted 1 rows\n"
	if stdout.String() != first {
		t.Errorf("stdout = %q, want %q", stdout.String(), first)
	}

	for _, c := range []struct {
		name, query string
		args        []any
		want        string
	}{
		{"provider", `SELECT config::text, config_encrypted FROM user_model_providers WHERE id = $1`, []any{s.plainProvider}, `{"api_key": "sk-plain"}`},
		{"profile plugin", `SELECT config::text, config_encrypted FROM profile_plugins WHERE profile_id = $1 AND ordinal = 0`, []any{s.profileID}, `{"api_key": "brave"}`},
		{"user plugin", `SELECT config::text, config_encrypted FROM user_plugin_settings WHERE user_id = $1`, []any{s.userID}, `{"api_key": "global"}`},
	} {
		plain, dec := decrypted(t, pool, cipher, c.query, c.args...)
		if plain != nil {
			t.Errorf("%s: plaintext column still holds %q", c.name, *plain)
		}
		if dec != c.want {
			t.Errorf("%s: decrypts to %q, want %q", c.name, dec, c.want)
		}
	}

	// Rows that were not plaintext are left exactly as they were.
	var done []byte
	if err := pool.QueryRow(t.Context(), `SELECT config_encrypted FROM user_model_providers WHERE id = $1`, s.doneProvider).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if string(done) != "already" {
		t.Errorf("already-encrypted row was rewritten to %q", done)
	}
	var untouched int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM profile_plugins WHERE ordinal = 1 AND config IS NULL AND config_encrypted IS NULL`).Scan(&untouched); err != nil {
		t.Fatal(err)
	}
	if untouched != 1 {
		t.Error("the plugin row with no config should stay NULL in both columns")
	}

	stdout.Reset()
	if err := run(t.Context(), &stdout); err != nil {
		t.Fatalf("second run: %v", err)
	}
	const second = "user_model_providers: encrypted 0 rows\nprofile_plugins: encrypted 0 rows\nuser_plugin_settings: encrypted 0 rows\n"
	if stdout.String() != second {
		t.Errorf("second run stdout = %q, want %q", stdout.String(), second)
	}
}

func TestRun_RefusesBadConfiguration(t *testing.T) {
	keyB64, _ := testKey(t)
	for _, c := range []struct {
		name, dsn, key, auto, want string
	}{
		{"no dsn", "", keyB64, "", "PSMITH_DSN is required"},
		{"no key", "postgres://x", "", "", "PSMITH_MASTER_KEY is required"},
		{"ephemeral key", "postgres://x", "", "1", "refusing to encrypt under an ephemeral dev-auto key"},
		{"malformed key", "postgres://x", "not base64!", "", "load master key: "},
		{"malformed dsn", "postgres://user:pw@host:notaport/db", keyB64, "", "connect: "},
		// Nothing listens on port 1, so the first query is what fails.
		{"unreachable database", "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=2", keyB64, "", "encrypt user_model_providers: select: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PSMITH_DSN", c.dsn)
			t.Setenv(crypto.EnvKeyVar, c.key)
			t.Setenv(crypto.EnvDevAutoKey, c.auto)
			var stdout bytes.Buffer
			err := run(t.Context(), &stdout)
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("err = %v, want prefix %q", err, c.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
		})
	}
}

type failingCipher struct{ crypto.Nop }

func (failingCipher) Encrypt([]byte) ([]byte, error) { return nil, errors.New("hsm offline") }

func TestEncryptTable_Errors(t *testing.T) {
	pool := testutil.Pool(t)
	s := seed(t, pool)
	providers := tableSpec{name: "user_model_providers", keyCols: []string{"id"}}

	n, err := encryptTable(t.Context(), pool, failingCipher{}, providers)
	if n != 0 || err == nil || !strings.Contains(err.Error(), "hsm offline") || !strings.HasPrefix(err.Error(), "encrypt row") {
		t.Errorf("failing cipher: n=%d err=%v", n, err)
	}
	plain, _ := decrypted(t, pool, crypto.Nop{}, `SELECT config::text, config_encrypted FROM user_model_providers WHERE id = $1`, s.plainProvider)
	if plain == nil {
		t.Error("a row whose encryption failed must keep its plaintext")
	}

	if _, err := encryptTable(t.Context(), pool, crypto.Nop{}, tableSpec{name: "no_such_table", keyCols: []string{"id"}}); err == nil || !strings.HasPrefix(err.Error(), "select: ") {
		t.Errorf("missing table: err = %v, want a select error", err)
	}

	// A key that does not identify the row: the UPDATE matches every provider
	// of the user, and the count check refuses to call that one row.
	_, err = encryptTable(t.Context(), pool, crypto.Nop{}, tableSpec{name: "user_model_providers", keyCols: []string{"user_id"}})
	if err == nil || !strings.Contains(err.Error(), "2 rows affected, want 1") {
		t.Errorf("non-unique key: err = %v, want the rows-affected check to fire", err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := encryptTable(cancelled, pool, crypto.Nop{}, providers); err == nil {
		t.Error("cancelled context: want an error")
	}
}

func TestKeyWhereClause(t *testing.T) {
	t.Parallel()
	clause, holders := keyWhereClause([]string{"profile_id", "ordinal"}, 2)
	if clause != "profile_id = $2 AND ordinal = $3" {
		t.Errorf("clause = %q", clause)
	}
	if len(holders) != 2 || holders[0] != "$2" || holders[1] != "$3" {
		t.Errorf("holders = %v", holders)
	}
	if clause, holders := keyWhereClause(nil, 2); clause != "" || len(holders) != 0 {
		t.Errorf("no columns: clause %q holders %v", clause, holders)
	}
	if got := joinCols([]string{"a", "b", "c"}, ", "); got != "a, b, c" {
		t.Errorf("joinCols = %q", got)
	}
	if got := joinCols(nil, ", "); got != "" {
		t.Errorf("joinCols(nil) = %q", got)
	}
}
