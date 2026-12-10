package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/testutil"
)

// Every variable run reads. Each test starts from all of them empty so the
// developer's own shell cannot leak a key or a DSN into a boot.
var serverEnv = []string{
	"PSMITH_ADDR", "PSMITH_DSN", "PSMITH_DB_MAX_CONNS", "PSMITH_BOOTSTRAP_ADMIN_USERNAME",
	"PSMITH_BOOTSTRAP_ADMIN_PASSWORD", "PSMITH_EMBEDDER", "PSMITH_EMBEDDER_CONFIG", "PSMITH_DATA_DIR",
	"PSMITH_ATTACHMENT_CACHE_MB", "PSMITH_PUBLIC_BASE_URL", "PSMITH_PROVIDER_AUTH_BASE",
	"PSMITH_PRICE_REFRESH_INTERVAL",
	crypto.EnvKeyVar, crypto.EnvDevAutoKey,
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// setEnv clears the server's environment, applies env over it, and routes
// slog into the returned buffer.
func setEnv(t *testing.T, env map[string]string) *syncBuffer {
	t.Helper()
	for _, k := range serverEnv {
		t.Setenv(k, "")
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	logs := &syncBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return logs
}

type server struct {
	base string
	pool *pgxpool.Pool
	logs *syncBuffer
	// shutdown cancels the server's context and returns what run returned.
	shutdown func() error
}

// boot runs the server on an ephemeral port against a fresh database, with
// an admin (admin / hunter2) bootstrapped.
func boot(t *testing.T, env map[string]string, seed ...func(*pgxpool.Pool)) server {
	t.Helper()
	pool := testutil.Pool(t)
	for _, fn := range seed {
		fn(pool)
	}
	full := map[string]string{
		"PSMITH_DSN":                      pool.Config().ConnString(),
		"PSMITH_ADDR":                     "127.0.0.1:0",
		"PSMITH_DATA_DIR":                 filepath.Join(t.TempDir(), "data"),
		"PSMITH_BOOTSTRAP_ADMIN_USERNAME": "admin",
		"PSMITH_BOOTSTRAP_ADMIN_PASSWORD": "hunter2",
	}
	for k, v := range env {
		full[k] = v
	}
	logs := setEnv(t, full)

	ctx, cancel := context.WithCancel(t.Context())
	addrCh := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, func(a net.Addr) { addrCh <- a }) }()

	var once sync.Once
	var runErr error
	shutdown := func() error {
		once.Do(func() {
			cancel()
			runErr = <-done
		})
		return runErr
	}
	t.Cleanup(func() { shutdown() })

	select {
	case a := <-addrCh:
		return server{base: "http://" + a.String(), pool: pool, logs: logs, shutdown: shutdown}
	case err := <-done:
		done <- err
		t.Fatalf("server exited before listening: %v", err)
		return server{}
	}
}

func (s server) login(t *testing.T, user, pass string) (token string, err error) {
	t.Helper()
	resp, err := psmithv1connect.NewAuthServiceClient(http.DefaultClient, s.base).Login(t.Context(),
		connect.NewRequest(&psmithv1.LoginRequest{Username: user, Password: pass}))
	if err != nil {
		return "", err
	}
	return resp.Msg.SessionToken, nil
}

func authed[T any](token string, msg *T) *connect.Request[T] {
	req := connect.NewRequest(msg)
	req.Header().Set("Authorization", "Bearer "+token)
	return req
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestRun_ServesUntilItsContextEnds(t *testing.T) {
	s := boot(t, nil)

	status, body := get(t, s.base+"/healthz")
	if status != http.StatusOK || body != `{"ok":true}` {
		t.Errorf("/healthz = %d %q", status, body)
	}

	// The bootstrap admin exists and can sign in; nobody else can.
	token, err := s.login(t, "admin", "hunter2")
	if err != nil || token == "" {
		t.Fatalf("bootstrap admin login: token %q, err %v", token, err)
	}
	if _, err := s.login(t, "admin", "wrong"); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("wrong password: err = %v, want unauthenticated", err)
	}
	var admin bool
	if err := s.pool.QueryRow(t.Context(), `SELECT is_admin FROM users WHERE username = 'admin'`).Scan(&admin); err != nil || !admin {
		t.Errorf("bootstrap user: is_admin %v, err %v", admin, err)
	}

	// The interceptor guards every service but the two public auth calls.
	profiles := psmithv1connect.NewProfilesServiceClient(http.DefaultClient, s.base)
	if _, err := profiles.ListProfiles(t.Context(), connect.NewRequest(&psmithv1.ListProfilesRequest{})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("ListProfiles without a token: err = %v, want unauthenticated", err)
	}
	probe, err := psmithv1connect.NewAuthServiceClient(http.DefaultClient, s.base).Probe(t.Context(), connect.NewRequest(&psmithv1.ProbeRequest{}))
	if err != nil || probe.Msg.Server != "psmithd" {
		t.Errorf("Probe without a token: %v, err %v", probe, err)
	}

	// Logging in ran the post-login hook, which seeds the system profiles.
	list, err := profiles.ListProfiles(t.Context(), authed(token, &psmithv1.ListProfilesRequest{}))
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}
	if len(list.Msg.Profiles) == 0 {
		t.Error("no profiles after first login; the system templates should have been seeded")
	}

	// No embedder configured anywhere, so the worker has nothing to do.
	stats, err := psmithv1connect.NewEmbedderServiceClient(http.DefaultClient, s.base).GetEmbedderStats(t.Context(), authed(token, &psmithv1.GetEmbedderStatsRequest{}))
	if err != nil || stats.Msg.WorkerActive {
		t.Errorf("embedder stats = %v, err %v; want an idle worker", stats, err)
	}

	// The non-RPC routes are mounted and still behind auth.
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/login", http.StatusOK},
		{http.MethodPost, "/mcp", http.StatusUnauthorized},
		{http.MethodPost, "/tts", http.StatusUnauthorized},
		{http.MethodPost, "/conversations/00000000-0000-0000-0000-000000000000/elicitations/e1/respond", http.StatusUnauthorized},
		{http.MethodPost, "/conversations/00000000-0000-0000-0000-000000000000/device-tools/c1/respond", http.StatusUnauthorized},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), c.method, s.base+c.path, strings.NewReader("{}"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s %s: %v", c.method, c.path, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, resp.StatusCode, c.want)
		}
	}
	if status, _ := get(t, s.base+"/files/00000000-0000-0000-0000-000000000000"); status < 400 || status >= 500 {
		t.Errorf("unsigned /files URL = %d, want a 4xx", status)
	}

	if !strings.Contains(s.logs.String(), "no encryption key configured") {
		t.Error("booting without a master key should warn that configs are stored in plaintext")
	}

	if err := s.shutdown(); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
	if !strings.Contains(s.logs.String(), "shutting down") {
		t.Error("no shutdown log line")
	}
	if conn, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://")); err == nil {
		conn.Close()
		t.Error("still listening after shutdown")
	}
	info, err := os.Stat(os.Getenv("PSMITH_DATA_DIR"))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("data dir: %v, err %v; want a 0700 directory", info, err)
	}
}

// With a master key, a provider's config never reaches the plaintext column.
func TestRun_MasterKeyEncryptsProviderConfig(t *testing.T) {
	key := bytes.Repeat([]byte{5}, 32)
	s := boot(t, map[string]string{
		crypto.EnvKeyVar:             base64.StdEncoding.EncodeToString(key),
		"PSMITH_ATTACHMENT_CACHE_MB": "0",
		"PSMITH_DB_MAX_CONNS":        "7",
	})
	token, err := s.login(t, "admin", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	created, err := psmithv1connect.NewModelProvidersServiceClient(http.DefaultClient, s.base).CreateUserModelProvider(t.Context(),
		authed(token, &psmithv1.CreateUserModelProviderRequest{Type: "anthropic", Label: "Mine", Config: []byte(`{"api_key":"sk-very-secret"}`)}))
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}

	var plain, enc []byte
	if err := s.pool.QueryRow(t.Context(), `SELECT config, config_encrypted FROM user_model_providers WHERE id = $1`,
		created.Msg.Provider.Id).Scan(&plain, &enc); err != nil {
		t.Fatal(err)
	}
	if plain != nil || bytes.Contains(enc, []byte("sk-very-secret")) {
		t.Fatalf("stored config: plaintext %q, encrypted column readable: %v", plain, bytes.Contains(enc, []byte("sk-very-secret")))
	}
	cipher, err := crypto.NewAESGCM(key)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := cipher.Decrypt(enc)
	if err != nil || !bytes.Contains(dec, []byte("sk-very-secret")) {
		t.Errorf("config_encrypted does not decrypt under PSMITH_MASTER_KEY: %q, %v", dec, err)
	}
	if strings.Contains(s.logs.String(), "no encryption key configured") {
		t.Error("warned about plaintext storage although a key is set")
	}
}

func TestRun_ProviderAuthBasePointsSignInAtTheStandIn(t *testing.T) {
	s := boot(t, map[string]string{"PSMITH_PROVIDER_AUTH_BASE": "http://127.0.0.1:19200"})
	token, err := s.login(t, "admin", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	start, err := psmithv1connect.NewModelProvidersServiceClient(http.DefaultClient, s.base).StartProviderSignIn(t.Context(),
		authed(token, &psmithv1.StartProviderSignInRequest{Kind: "openrouter"}))
	if err != nil {
		t.Fatalf("StartProviderSignIn: %v", err)
	}
	if !strings.HasPrefix(start.Msg.AuthorizeUrl, "http://127.0.0.1:19200/") {
		t.Errorf("authorize URL = %q, want it under the stand-in", start.Msg.AuthorizeUrl)
	}
	if !strings.Contains(s.logs.String(), "provider sign-in is pointed at a stand-in") {
		t.Error("pointing sign-in away from the real providers should be logged")
	}
}

// PSMITH_EMBEDDER covers every user who has not configured an embedder of
// their own: the worker embeds their backlog through it as soon as the
// server is up.
func TestRun_ServerWideEmbedderEmbedsTheBacklog(t *testing.T) {
	type embedCall struct {
		auth  string
		model string
		input []string
	}
	calls := make(chan embedCall, 4)
	embedAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float32{1, 0, 0, 0, 0, 0, 0, 0}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		calls <- embedCall{auth: r.Header.Get("Authorization"), model: req.Model, input: req.Input}
	}))
	t.Cleanup(embedAPI.Close)

	hash, err := bcrypt.GenerateFromPassword([]byte("pw"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	messageID := uuid.New()
	backlog := func(pool *pgxpool.Pool) {
		userID, profileID, convID, ctxID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO users (id, username, password_hash) VALUES ($1, 'writer', $2)`, []any{userID, string(hash)}},
			{`INSERT INTO profiles (id, user_id, name) VALUES ($1, $2, 'P')`, []any{profileID, userID}},
			{`INSERT INTO conversations (id, user_id, profile_id) VALUES ($1, $2, $3)`, []any{convID, userID, profileID}},
			{`INSERT INTO contexts (id, conversation_id, context_activation_time) VALUES ($1, $2, now())`, []any{ctxID, convID}},
			{`INSERT INTO messages (id, context_id, role, content) VALUES ($1, $2, 'user', 'the otter crossed the river')`, []any{messageID, ctxID}},
		} {
			if _, err := pool.Exec(t.Context(), stmt.sql, stmt.args...); err != nil {
				t.Fatalf("seed %q: %v", stmt.sql, err)
			}
		}
	}

	s := boot(t, map[string]string{
		"PSMITH_EMBEDDER":        "openai",
		"PSMITH_EMBEDDER_CONFIG": `{"base_url":"` + embedAPI.URL + `","model":"embed-m","dimensions":8,"api_key":"embed-key"}`,
		crypto.EnvDevAutoKey:     "1",
	}, backlog)

	select {
	case call := <-calls:
		if call.model != "embed-m" || call.auth != "Bearer embed-key" || len(call.input) != 1 || call.input[0] != "the otter crossed the river" {
			t.Errorf("embed request = %+v, want the backlog message sent with the PSMITH_EMBEDDER_CONFIG settings", call)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the worker never called the server-wide embedder")
	}
	// The response is written before the worker stores the vector.
	stored := false
	for deadline := time.Now().Add(30 * time.Second); !stored && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := s.pool.QueryRow(t.Context(), `SELECT embedding IS NOT NULL FROM messages WHERE id = $1`, messageID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
	}
	if !stored {
		t.Error("the message was embedded but its vector never reached the database")
	}

	// The settings screen is told the worker is live for a user with no
	// embedder row of their own.
	token, err := s.login(t, "writer", "pw")
	if err != nil {
		t.Fatal(err)
	}
	stats, err := psmithv1connect.NewEmbedderServiceClient(http.DefaultClient, s.base).GetEmbedderStats(t.Context(), authed(token, &psmithv1.GetEmbedderStatsRequest{}))
	if err != nil || !stats.Msg.WorkerActive || stats.Msg.EmbeddedCount != 1 {
		t.Errorf("embedder stats = %v, err %v; want an active worker and one embedded message", stats, err)
	}
	// Users already exist, so the bootstrap credentials create nobody.
	if _, err := s.login(t, "admin", "hunter2"); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("bootstrap admin on a populated database: err = %v, want unauthenticated", err)
	}
	if !strings.Contains(s.logs.String(), "PSMITH_DEV_AUTOKEY in use") {
		t.Error("an ephemeral key should be called out in the log")
	}
}

// Without bootstrap credentials the server still starts; it has no users
// and says so.
func TestRun_NoUsersStillBoots(t *testing.T) {
	s := boot(t, map[string]string{"PSMITH_BOOTSTRAP_ADMIN_USERNAME": "", "PSMITH_BOOTSTRAP_ADMIN_PASSWORD": ""})
	if _, err := s.login(t, "admin", "hunter2"); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("login with no users: err = %v, want unauthenticated", err)
	}
	var n int
	if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d users (err %v), want none", n, err)
	}
	if !strings.Contains(s.logs.String(), "no users in database") {
		t.Error("want the no-users warning")
	}
}

func TestRun_RefusesBadConfiguration(t *testing.T) {
	const nowhere = "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=2"
	for _, c := range []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"no dsn", nil, "PSMITH_DSN is required"},
		{"malformed dsn", map[string]string{"PSMITH_DSN": "postgres://u:p@host:notaport/db"}, "parse dsn: "},
		{"zero max conns", map[string]string{"PSMITH_DSN": nowhere, "PSMITH_DB_MAX_CONNS": "0"}, `PSMITH_DB_MAX_CONNS must be a positive integer, got "0"`},
		{"unreachable database", map[string]string{"PSMITH_DSN": nowhere}, "failed to connect"},
	} {
		t.Run(c.name, func(t *testing.T) {
			setEnv(t, c.env)
			err := run(t.Context(), func(net.Addr) { t.Error("listened despite bad configuration") })
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want it to contain %q", err, c.wantErr)
			}
		})
	}

	// These fail after the database is up, so they need a real one.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"malformed master key", map[string]string{crypto.EnvKeyVar: "not base64!"}, "load cipher: "},
		{"unknown embedder", map[string]string{"PSMITH_EMBEDDER": "abacus"}, `build fallback embedder "abacus": `},
		{"data dir under a file", map[string]string{"PSMITH_DATA_DIR": filepath.Join(blocker, "data")}, "create data dir: "},
		{"cache size not a number", map[string]string{"PSMITH_ATTACHMENT_CACHE_MB": "lots"}, "PSMITH_ATTACHMENT_CACHE_MB: "},
		{"refresh interval not a duration", map[string]string{"PSMITH_PRICE_REFRESH_INTERVAL": "often"}, "PSMITH_PRICE_REFRESH_INTERVAL: "},
		{"refresh interval negative", map[string]string{"PSMITH_PRICE_REFRESH_INTERVAL": "-1h"}, "PSMITH_PRICE_REFRESH_INTERVAL: "},
		{"address in use", map[string]string{"PSMITH_ADDR": occupied.Addr().String()}, "address already in use"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pool := testutil.Pool(t)
			env := map[string]string{"PSMITH_DSN": pool.Config().ConnString(), "PSMITH_ADDR": "127.0.0.1:0", "PSMITH_DATA_DIR": t.TempDir()}
			for k, v := range c.env {
				env[k] = v
			}
			setEnv(t, env)
			err := run(t.Context(), func(net.Addr) { t.Error("listened despite bad configuration") })
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want it to contain %q", err, c.wantErr)
			}
		})
	}
}

func TestPoolConfig(t *testing.T) {
	const dsn = "postgres://u:p@db.internal:5432/psmith"
	for _, c := range []struct {
		name, dsn, env string
		want           int32
		wantErr        string
	}{
		{"default", dsn, "", 25, ""},
		{"env override", dsn, "40", 40, ""},
		{"dsn wins over the default", dsn + "?pool_max_conns=3", "", 3, ""},
		{"dsn wins over the env", dsn + "?pool_max_conns=3", "40", 3, ""},
		// With the DSN in charge the env var is not even validated.
		{"dsn set, env garbage", dsn + "?pool_max_conns=3", "many", 3, ""},
		{"env not a number", dsn, "many", 0, `PSMITH_DB_MAX_CONNS must be a positive integer, got "many"`},
		{"env negative", dsn, "-2", 0, `PSMITH_DB_MAX_CONNS must be a positive integer, got "-2"`},
		{"env overflows int32", dsn, "4294967296", 0, "PSMITH_DB_MAX_CONNS must be a positive integer"},
		{"bad dsn", "postgres://u:p@host:notaport/db", "", 0, "parse dsn: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PSMITH_DB_MAX_CONNS", c.env)
			cfg, err := poolConfig(c.dsn)
			if c.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want prefix %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.MaxConns != c.want {
				t.Errorf("MaxConns = %d, want %d", cfg.MaxConns, c.want)
			}
			if cfg.ConnConfig.Host != "db.internal" || cfg.ConnConfig.Database != "psmith" {
				t.Errorf("parsed host %q database %q", cfg.ConnConfig.Host, cfg.ConnConfig.Database)
			}
		})
	}
}

func TestLoadCipher(t *testing.T) {
	logs := setEnv(t, nil)
	c, err := loadCipher()
	if _, isNop := c.(crypto.Nop); err != nil || !isNop {
		t.Fatalf("no key: got %T, %v; want the passthrough cipher", c, err)
	}
	if !strings.Contains(logs.String(), "provider config blobs will be stored in plaintext") {
		t.Error("the plaintext posture should be warned about")
	}

	t.Setenv(crypto.EnvDevAutoKey, "1")
	c, err = loadCipher()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := c.Encrypt([]byte("secret"))
	if err != nil || bytes.Contains(enc, []byte("secret")) {
		t.Errorf("dev auto-key should encrypt; got %q, %v", enc, err)
	}
	if !strings.Contains(logs.String(), "lost on restart") {
		t.Error("the ephemeral key should be warned about")
	}

	key := bytes.Repeat([]byte{3}, 32)
	t.Setenv(crypto.EnvKeyVar, base64.StdEncoding.EncodeToString(key))
	c, err = loadCipher()
	if err != nil {
		t.Fatal(err)
	}
	enc, _ = c.Encrypt([]byte("secret"))
	same, _ := crypto.NewAESGCM(key)
	if dec, err := same.Decrypt(enc); err != nil || string(dec) != "secret" {
		t.Errorf("PSMITH_MASTER_KEY should be the key in use: %q, %v", dec, err)
	}

	t.Setenv(crypto.EnvKeyVar, base64.StdEncoding.EncodeToString([]byte("too short")))
	if _, err := loadCipher(); err == nil {
		t.Error("a key of the wrong length should be an error")
	}
}

func TestEnvOr(t *testing.T) {
	t.Setenv("PSMITH_ADDR", "")
	if got := envOr("PSMITH_ADDR", ":8080"); got != ":8080" {
		t.Errorf("unset: got %q, want the default", got)
	}
	t.Setenv("PSMITH_ADDR", "127.0.0.1:9")
	if got := envOr("PSMITH_ADDR", ":8080"); got != "127.0.0.1:9" {
		t.Errorf("set: got %q", got)
	}
}

func TestPriceRefreshInterval(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"":    modelproviders.DefaultPriceRefreshInterval,
		"0":   0,
		"0s":  0,
		"6h":  6 * time.Hour,
		"90m": 90 * time.Minute,
	} {
		got, err := priceRefreshInterval(in)
		if err != nil || got != want {
			t.Errorf("priceRefreshInterval(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"often", "-1h", "12"} {
		if _, err := priceRefreshInterval(bad); err == nil {
			t.Errorf("priceRefreshInterval(%q) accepted", bad)
		}
	}
}
