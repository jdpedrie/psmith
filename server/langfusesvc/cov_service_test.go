package langfusesvc

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/langfuse"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func sp(s string) *string { return &s }
func bp(b bool) *bool     { return &b }

func aesCipher(t *testing.T) crypto.Cipher {
	t.Helper()
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 7)
	}
	c, err := crypto.NewAESGCM(key)
	if err != nil {
		t.Fatalf("NewAESGCM: %v", err)
	}
	return c
}

type brokenCipher struct{}

func (brokenCipher) Encrypt([]byte) ([]byte, error) { return nil, errors.New("kms unavailable") }
func (brokenCipher) Decrypt([]byte) ([]byte, error) { return nil, errors.New("kms unavailable") }

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// ingest records the basic-auth pair of every ingestion POST.
type ingest struct {
	mu    sync.Mutex
	users []string
	srv   *httptest.Server
}

func newIngest(t *testing.T) *ingest {
	t.Helper()
	in := &ingest{}
	in.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		in.mu.Lock()
		in.users = append(in.users, u+":"+p)
		in.mu.Unlock()
	}))
	t.Cleanup(in.srv.Close)
	return in
}

func (in *ingest) seen() []string {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]string(nil), in.users...)
}

// quietEmitter flushes only when stopped, so a test controls when POSTs happen.
func quietEmitter() *langfuse.Emitter {
	return langfuse.NewEmitter(nil, langfuse.EmitterConfig{FlushInterval: time.Hour})
}

func TestGet_DefaultsWhenNoRow(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q, crypto.Nop{}, nil, nil)
	user := mustUser(t, q)
	resp, err := svc.GetLangfuseConfig(ctxAsUser(user), connect.NewRequest(&psmithv1.GetLangfuseConfigRequest{}))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	c := resp.Msg.Config
	if c.Host != "https://us.cloud.langfuse.com" || c.Enabled || c.SecretKeySet || c.PublicKey != "" || c.LastEmittedAt != nil {
		t.Errorf("default config=%+v", c)
	}
}

func TestRPCs_DatabaseFailureIsInternal(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	emitter := quietEmitter()
	defer emitter.Stop(t.Context())
	svc := NewService(q, crypto.Nop{}, emitter, nil)
	user := mustUser(t, q)
	ctx := ctxAsUser(user)
	pool.Close()

	if _, err := svc.GetLangfuseConfig(ctx, connect.NewRequest(&psmithv1.GetLangfuseConfigRequest{})); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Get: %v", err)
	}
	if _, err := svc.UpdateLangfuseConfig(ctx, connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{})); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Update: %v", err)
	}
	if _, err := svc.DeleteLangfuseConfig(ctx, connect.NewRequest(&psmithv1.DeleteLangfuseConfigRequest{})); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Delete: %v", err)
	}
	if _, err := svc.TestLangfuseConfig(ctx, connect.NewRequest(&psmithv1.TestLangfuseConfigRequest{})); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Test: %v", err)
	}
	if err := svc.LoadAllOnStartup(ctx); err == nil || !strings.HasPrefix(err.Error(), "list langfuse configs: ") {
		t.Errorf("LoadAllOnStartup: %v", err)
	}

	// With no emitter there is no cache to prime, so boot never reads
	// the table.
	if err := NewService(q, crypto.Nop{}, nil, nil).LoadAllOnStartup(ctx); err != nil {
		t.Errorf("LoadAllOnStartup without an emitter: %v", err)
	}
}

func TestUpdate_NormalizesHostAndPublicKey(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q, crypto.Nop{}, nil, nil)
	user := mustUser(t, q)
	ctx := ctxAsUser(user)

	resp, err := svc.UpdateLangfuseConfig(ctx, connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{
		Host: sp("  https://lf.example.com///  "), PublicKey: sp("  pk-1 "),
	}))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if c := resp.Msg.Config; c.Host != "https://lf.example.com" || c.PublicKey != "pk-1" || c.Enabled || c.SecretKeySet {
		t.Errorf("config=%+v", c)
	}
	if resp.Msg.Config.CreatedAt == nil || resp.Msg.Config.UpdatedAt == nil {
		t.Error("timestamps missing")
	}

	// A blank host falls back to the cloud default rather than storing "".
	resp, err = svc.UpdateLangfuseConfig(ctx, connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{Host: sp(" / ")}))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if c := resp.Msg.Config; c.Host != "https://us.cloud.langfuse.com" || c.PublicKey != "pk-1" {
		t.Errorf("after blank host: %+v", c)
	}

	// First write with nothing but a toggle off: defaults fill in.
	other := mustUser(t, q)
	resp, err = svc.UpdateLangfuseConfig(ctxAsUser(other), connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{Enabled: bp(false)}))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if c := resp.Msg.Config; c.Host != "https://us.cloud.langfuse.com" || c.PublicKey != "" {
		t.Errorf("first sparse write: %+v", c)
	}
}

func TestUpdate_EncryptFailure(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q, brokenCipher{}, nil, nil)
	user := mustUser(t, q)
	_, err := svc.UpdateLangfuseConfig(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{SecretKey: sp("sk")}))
	if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "encrypt secret_key") {
		t.Errorf("err=%v", err)
	}
	if _, err := q.GetUserLangfuseConfig(t.Context(), user.ID); err == nil {
		t.Error("row written despite the encrypt failure")
	}
}

// Saving a config makes the emitter send that user's next turn with the
// decrypted credentials, and Get then reports when it last got through.
func TestUpdate_PrimesEmitterWithDecryptedCredentials(t *testing.T) {
	t.Parallel()
	in := newIngest(t)
	q := store.New(testutil.Pool(t))
	emitter := quietEmitter()
	svc := NewService(q, aesCipher(t), emitter, nil)
	user := mustUser(t, q)
	ctx := ctxAsUser(user)

	if _, err := svc.UpdateLangfuseConfig(ctx, connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{
		Host: sp(in.srv.URL), PublicKey: sp("pk-live"), SecretKey: sp("  sk-live  "), Enabled: bp(true),
	})); err != nil {
		t.Fatalf("Update: %v", err)
	}
	before := time.Now().Add(-time.Second)
	emitter.EmitTurn(user.ID.String(), langfuse.Trace{ID: "t"}, langfuse.Generation{ID: "g", TraceID: "t"})
	emitter.Stop(t.Context())

	if got := in.seen(); len(got) != 1 || got[0] != "pk-live:sk-live" {
		t.Fatalf("ingestion auth=%q want the saved pair, secret trimmed and decrypted", got)
	}
	resp, err := svc.GetLangfuseConfig(ctx, connect.NewRequest(&psmithv1.GetLangfuseConfigRequest{}))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if ts := resp.Msg.Config.LastEmittedAt; ts == nil || ts.AsTime().Before(before) {
		t.Errorf("LastEmittedAt=%v", ts)
	}
}

func TestDelete_RemovesRowAndStopsEmitting(t *testing.T) {
	t.Parallel()
	in := newIngest(t)
	q := store.New(testutil.Pool(t))
	emitter := quietEmitter()
	svc := NewService(q, crypto.Nop{}, emitter, nil)
	user := mustUser(t, q)
	ctx := ctxAsUser(user)

	if _, err := svc.UpdateLangfuseConfig(ctx, connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{
		Host: sp(in.srv.URL), PublicKey: sp("pk"), SecretKey: sp("sk"), Enabled: bp(true),
	})); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if _, err := svc.DeleteLangfuseConfig(ctx, connect.NewRequest(&psmithv1.DeleteLangfuseConfigRequest{})); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := q.GetUserLangfuseConfig(t.Context(), user.ID); err == nil {
		t.Error("row survived Delete")
	}
	emitter.EmitTurn(user.ID.String(), langfuse.Trace{ID: "t"}, langfuse.Generation{ID: "g"})
	emitter.Stop(t.Context())
	if got := in.seen(); len(got) != 0 {
		t.Errorf("%d POSTs after the config was deleted", len(got))
	}

	// Deleting again, and deleting with no emitter wired, both succeed.
	if _, err := svc.DeleteLangfuseConfig(ctx, connect.NewRequest(&psmithv1.DeleteLangfuseConfigRequest{})); err != nil {
		t.Errorf("second Delete: %v", err)
	}
	if _, err := NewService(q, crypto.Nop{}, nil, nil).DeleteLangfuseConfig(ctx, connect.NewRequest(&psmithv1.DeleteLangfuseConfigRequest{})); err != nil {
		t.Errorf("Delete without an emitter: %v", err)
	}
}

// Boot primes the emitter from every stored row; a row whose secret won't
// decrypt is logged and skipped without stopping the others.
func TestLoadAllOnStartup_PrimesGoodRowsSkipsUndecryptable(t *testing.T) {
	t.Parallel()
	in := newIngest(t)
	q := store.New(testutil.Pool(t))
	cipher := aesCipher(t)
	good, bad, disabled := mustUser(t, q), mustUser(t, q), mustUser(t, q)
	enc, err := cipher.Encrypt([]byte("sk-good"))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	for _, p := range []store.UpsertUserLangfuseConfigParams{
		{UserID: good.ID, Host: in.srv.URL, PublicKey: "pk-good", SecretKeyEncrypted: enc, Enabled: true},
		{UserID: bad.ID, Host: in.srv.URL, PublicKey: "pk-bad", SecretKeyEncrypted: []byte("garbage"), Enabled: true},
		{UserID: disabled.ID, Host: in.srv.URL, PublicKey: "pk-off", SecretKeyEncrypted: enc, Enabled: false},
	} {
		if _, err := q.UpsertUserLangfuseConfig(t.Context(), p); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	logs := &syncBuf{}
	emitter := quietEmitter()
	svc := NewService(q, cipher, emitter, slog.New(slog.NewTextHandler(logs, nil)))
	if err := svc.LoadAllOnStartup(t.Context()); err != nil {
		t.Fatalf("LoadAllOnStartup: %v", err)
	}
	for _, u := range []store.User{good, bad, disabled} {
		emitter.EmitTurn(u.ID.String(), langfuse.Trace{ID: "t"}, langfuse.Generation{ID: "g"})
	}
	emitter.Stop(t.Context())

	if got := in.seen(); len(got) != 1 || got[0] != "pk-good:sk-good" {
		t.Errorf("ingestion auth=%q want only the good user's", got)
	}
	out := logs.String()
	if !strings.Contains(out, "decrypt failed, skipping emitter cache update") || !strings.Contains(out, bad.ID.String()) {
		t.Errorf("undecryptable row not logged: %q", out)
	}
	if strings.Contains(out, good.ID.String()) {
		t.Errorf("good row logged as a failure: %q", out)
	}
}

func TestTestLangfuseConfig_FailuresBeforeProbing(t *testing.T) {
	t.Parallel()
	in := newIngest(t)
	q := store.New(testutil.Pool(t))
	svc := NewService(q, aesCipher(t), nil, nil)
	svc.probeClient = in.srv.Client()

	run := func(u store.User) *psmithv1.TestLangfuseConfigResponse {
		t.Helper()
		resp, err := svc.TestLangfuseConfig(ctxAsUser(u), connect.NewRequest(&psmithv1.TestLangfuseConfigRequest{}))
		if err != nil {
			t.Fatalf("TestLangfuseConfig: %v", err)
		}
		return resp.Msg
	}

	if got := run(mustUser(t, q)); got.Ok || got.ErrorMessage != "no langfuse config saved yet" {
		t.Errorf("no row: %+v", got)
	}

	undecryptable := mustUser(t, q)
	if _, err := q.UpsertUserLangfuseConfig(t.Context(), store.UpsertUserLangfuseConfigParams{
		UserID: undecryptable.ID, Host: in.srv.URL, PublicKey: "pk", SecretKeyEncrypted: []byte("garbage"), Enabled: true,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if got := run(undecryptable); got.Ok || !strings.HasPrefix(got.ErrorMessage, "decrypt secret_key: ") {
		t.Errorf("undecryptable: %+v", got)
	}

	noSecret := mustUser(t, q)
	if _, err := svc.UpdateLangfuseConfig(ctxAsUser(noSecret), connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{
		Host: sp(in.srv.URL), PublicKey: sp("pk"),
	})); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := run(noSecret); got.Ok || got.ErrorMessage != "credentials are incomplete" {
		t.Errorf("no secret: %+v", got)
	}

	noPublic := mustUser(t, q)
	if _, err := svc.UpdateLangfuseConfig(ctxAsUser(noPublic), connect.NewRequest(&psmithv1.UpdateLangfuseConfigRequest{
		Host: sp(in.srv.URL), SecretKey: sp("sk"),
	})); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := run(noPublic); got.Ok || got.ErrorMessage != "credentials are incomplete" {
		t.Errorf("no public key: %+v", got)
	}

	if got := in.seen(); len(got) != 0 {
		t.Errorf("%d probes sent for configs that can't authenticate", len(got))
	}
}
