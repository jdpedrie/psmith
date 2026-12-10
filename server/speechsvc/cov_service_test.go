package speechsvc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func boolPtr(b bool) *bool { return &b }

func testCipher(t *testing.T) crypto.Cipher {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	c, err := crypto.NewAESGCM(key)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	return c
}

// newSvcWithPool exposes the pool so a test can close it to force query errors.
func newSvcWithPool(t *testing.T) (*Service, *store.Queries, crypto.Cipher, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	c := testCipher(t)
	return NewService(q, c, nil), q, c, pool
}

type brokenCipher struct{}

func (brokenCipher) Encrypt([]byte) ([]byte, error) { return nil, errors.New("kms unavailable") }
func (brokenCipher) Decrypt([]byte) ([]byte, error) { return nil, errors.New("kms unavailable") }

func update(t *testing.T, svc *Service, u store.User, req *psmithv1.UpdateSpeechConfigRequest) *psmithv1.SpeechConfig {
	t.Helper()
	resp, err := svc.UpdateSpeechConfig(ctxAs(u), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("UpdateSpeechConfig: %v", err)
	}
	return resp.Msg.Config
}

func rawUpsert(t *testing.T, ctx context.Context, q *store.Queries, p store.UpsertUserTTSConfigParams) {
	t.Helper()
	if p.Config == nil {
		p.Config = []byte(`{}`)
	}
	if _, err := q.UpsertUserTTSConfig(ctx, p); err != nil {
		t.Fatalf("UpsertUserTTSConfig: %v", err)
	}
}

func TestNewService_NilCipherStoresKeyUsableByDriver(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q, nil, nil)
	user := mustCreateUser(t, q, "alice")

	var gotAuth string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer fake.Close()

	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{
		Kind: strPtr("openai-compatible"), BaseUrl: strPtr(fake.URL), ApiKey: strPtr("plain-key"),
	})
	resp, err := svc.TestSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.TestSpeechConfigRequest{}))
	if err != nil || !resp.Msg.Ok || resp.Msg.AudioBytes != 4 {
		t.Fatalf("test: err=%v msg=%+v", err, resp)
	}
	if gotAuth != "Bearer plain-key" {
		t.Errorf("auth=%q", gotAuth)
	}
}

func TestRPCs_DatabaseFailureIsInternal(t *testing.T) {
	t.Parallel()
	svc, q, _, pool := newSvcWithPool(t)
	user := mustCreateUser(t, q, "alice")
	pool.Close()

	if _, err := svc.GetSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.GetSpeechConfigRequest{})); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Get: %v", err)
	}
	if _, err := svc.UpdateSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.UpdateSpeechConfigRequest{})); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Update: %v", err)
	}
	if _, err := svc.DeleteSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.DeleteSpeechConfigRequest{})); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Delete: %v", err)
	}
	if _, _, _, err := svc.BuildForUser(ctxAs(user), user.ID); err == nil {
		t.Error("BuildForUser: expected the query error")
	}
	// Test reports the failure in-band rather than as an RPC error.
	resp, err := svc.TestSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.TestSpeechConfigRequest{}))
	if err != nil || resp.Msg.Ok || resp.Msg.ErrorMessage == "" {
		t.Errorf("Test: err=%v msg=%+v", err, resp)
	}
}

// A config blob that is valid JSON but the wrong shape must fail loudly on
// every read path instead of being served as zero values.
func TestCorruptStoredConfig(t *testing.T) {
	t.Parallel()
	svc, q, _ := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")
	rawUpsert(t, t.Context(), q, store.UpsertUserTTSConfigParams{
		UserID: user.ID, Kind: "grok", Config: []byte(`{"speed":"fast"}`), Enabled: true,
	})

	_, err := svc.GetSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.GetSpeechConfigRequest{}))
	if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "decode tts config") {
		t.Errorf("Get: %v", err)
	}
	_, err = svc.UpdateSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.UpdateSpeechConfigRequest{Voice: strPtr("x")}))
	if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "decode existing config") {
		t.Errorf("Update: %v", err)
	}
	if _, _, _, err := svc.BuildForUser(t.Context(), user.ID); err == nil || !strings.Contains(err.Error(), "decode tts config") {
		t.Errorf("BuildForUser: %v", err)
	}
	// The failed update must not have overwritten the row.
	row, _ := q.GetUserTTSConfig(t.Context(), user.ID)
	if !strings.Contains(string(row.Config), "fast") {
		t.Errorf("row rewritten: %s", row.Config)
	}
}

func TestUpdateSpeechConfig_Validation(t *testing.T) {
	t.Parallel()
	svc, q, _ := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")

	cases := []struct {
		name string
		req  *psmithv1.UpdateSpeechConfigRequest
		code connect.Code
		msg  string
	}{
		{"unknown kind", &psmithv1.UpdateSpeechConfigRequest{Kind: strPtr("elevenlabs")}, connect.CodeInvalidArgument, `unknown speech kind "elevenlabs"`},
		{"negative speed", &psmithv1.UpdateSpeechConfigRequest{Speed: f64Ptr(-0.1)}, connect.CodeInvalidArgument, "speed out of range"},
		{"speed over 4", &psmithv1.UpdateSpeechConfigRequest{Speed: f64Ptr(4.01)}, connect.CodeInvalidArgument, "speed out of range"},
		{"malformed provider_ref", &psmithv1.UpdateSpeechConfigRequest{ProviderRef: strPtr("nope")}, connect.CodeInvalidArgument, "invalid provider_ref"},
		{"nonexistent provider_ref", &psmithv1.UpdateSpeechConfigRequest{ProviderRef: strPtr(uuid.NewString())}, connect.CodeNotFound, "provider not found"},
	}
	for _, tc := range cases {
		_, err := svc.UpdateSpeechConfig(ctxAs(user), connect.NewRequest(tc.req))
		if connect.CodeOf(err) != tc.code || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err=%v", tc.name, err)
		}
	}
	if _, err := q.GetUserTTSConfig(t.Context(), user.ID); err == nil {
		t.Error("a rejected update must not create a row")
	}

	// Boundary values are accepted; kind and text fields are trimmed.
	cfg := update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{
		Kind: strPtr("  grok "), Voice: strPtr(" ara "), Model: strPtr(" m1 "), BaseUrl: strPtr(" http://h "), Speed: f64Ptr(4),
	})
	if cfg.Kind != "grok" || cfg.Voice != "ara" || cfg.Model != "m1" || cfg.BaseUrl != "http://h" || cfg.Speed != 4 {
		t.Errorf("cfg=%+v", cfg)
	}
	if cfg = update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{Speed: f64Ptr(0)}); cfg.Speed != 0 || cfg.Voice != "ara" {
		t.Errorf("speed 0 should clear to provider default and leave the rest: %+v", cfg)
	}
	if cfg.CreatedAt == nil || cfg.UpdatedAt == nil {
		t.Errorf("timestamps missing: %+v", cfg)
	}
}

func TestUpdateSpeechConfig_ClearingSecretsAndDisabling(t *testing.T) {
	t.Parallel()
	svc, q, cipher := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")
	prov := mustCreateProvider(t, q, cipher, user.ID, `{"api_key":"k"}`)

	cfg := update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{
		Kind: strPtr("grok"), ApiKey: strPtr("secret"), ProviderRef: strPtr(prov.ID.String()),
	})
	if !cfg.ApiKeySet || cfg.ProviderRef != prov.ID.String() || !cfg.Enabled {
		t.Fatalf("seed cfg=%+v", cfg)
	}
	row, _ := q.GetUserTTSConfig(t.Context(), user.ID)
	if bytes.Contains(row.ApiKeyEncrypted, []byte("secret")) {
		t.Error("api key stored in the clear")
	}

	// An untouched update keeps both credentials.
	if cfg = update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{Voice: strPtr("v")}); !cfg.ApiKeySet || cfg.ProviderRef == "" {
		t.Errorf("sparse update dropped credentials: %+v", cfg)
	}
	cfg = update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{ApiKey: strPtr("")})
	if cfg.ApiKeySet || cfg.ProviderRef == "" {
		t.Errorf("empty api_key should clear only the key: %+v", cfg)
	}
	cfg = update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{ProviderRef: strPtr("")})
	if cfg.ProviderRef != "" {
		t.Errorf("empty provider_ref should clear the ref: %+v", cfg)
	}
	cfg = update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{Enabled: boolPtr(false)})
	if cfg.Enabled || cfg.Kind != "grok" {
		t.Errorf("disable: %+v", cfg)
	}

	_, _, _, err := svc.BuildForUser(t.Context(), user.ID)
	if !errors.Is(err, ErrNotServerSynthesized) {
		t.Errorf("disabled config: err=%v want ErrNotServerSynthesized", err)
	}
}

func TestUpdateSpeechConfig_EncryptFailure(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q, brokenCipher{}, nil)
	user := mustCreateUser(t, q, "alice")
	_, err := svc.UpdateSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.UpdateSpeechConfigRequest{
		Kind: strPtr("grok"), ApiKey: strPtr("secret"),
	}))
	if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "encrypt api key") {
		t.Errorf("err=%v", err)
	}
	if _, err := q.GetUserTTSConfig(t.Context(), user.ID); err == nil {
		t.Error("row written despite the encrypt failure")
	}
}

func TestBuildForUser_ExplicitAppleLocalRow(t *testing.T) {
	t.Parallel()
	svc, q, _ := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")
	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{Kind: strPtr(KindAppleLocal), Voice: strPtr("ignored")})
	synth, kind, req, err := svc.BuildForUser(t.Context(), user.ID)
	if err != nil || synth != nil || kind != KindAppleLocal || req.Voice != "" {
		t.Errorf("synth=%v kind=%q req=%+v err=%v", synth, kind, req, err)
	}
}

func TestBuildForUser_StandaloneKeyBeatsProviderRef(t *testing.T) {
	t.Parallel()
	svc, q, cipher := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")
	var gotAuth string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte{1})
	}))
	defer fake.Close()
	prov := mustCreateProvider(t, q, cipher, user.ID, `{"api_key":"provider-key"}`)
	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{
		Kind: strPtr("grok"), BaseUrl: strPtr(fake.URL), ApiKey: strPtr("standalone-key"),
		ProviderRef: strPtr(prov.ID.String()), Voice: strPtr("ara"), Model: strPtr("m"), Speed: f64Ptr(1.2),
	})

	synth, kind, req, err := svc.BuildForUser(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("BuildForUser: %v", err)
	}
	if kind != "grok" || req.Voice != "ara" || req.Model != "m" || req.Speed != 1.2 {
		t.Errorf("kind=%q req=%+v", kind, req)
	}
	in := make(chan string, 1)
	in <- "Hello."
	close(in)
	frames, errs := synth.Synthesize(t.Context(), req, in)
	for range frames {
	}
	if err := <-errs; err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if gotAuth != "Bearer standalone-key" {
		t.Errorf("auth=%q; the standalone key must win", gotAuth)
	}
}

func TestBuildForUser_CredentialFailures(t *testing.T) {
	t.Parallel()
	svc, q, cipher := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	bob := mustCreateUser(t, q, "bob")
	ctx := t.Context()

	build := func(p store.UpsertUserTTSConfigParams) error {
		p.UserID, p.Enabled = alice.ID, true
		if p.Kind == "" {
			p.Kind = "grok"
		}
		rawUpsert(t, ctx, q, p)
		_, _, _, err := svc.BuildForUser(ctx, alice.ID)
		return err
	}
	wantErr := func(name string, err error, sub string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), sub) {
			t.Errorf("%s: err=%v want containing %q", name, err, sub)
		}
	}

	wantErr("undecryptable standalone key",
		build(store.UpsertUserTTSConfigParams{ApiKeyEncrypted: []byte("not ciphertext")}), "decrypt api key")

	bobs := mustCreateProvider(t, q, cipher, bob.ID, `{"api_key":"bob-key"}`)
	wantErr("another user's provider",
		build(store.UpsertUserTTSConfigParams{ProviderRef: &bobs.ID}), "referenced provider not found")

	labelled := func(label, config string) store.UserModelProvider {
		t.Helper()
		enc, err := cipher.Encrypt([]byte(config))
		if err != nil {
			t.Fatalf("encrypt: %v", err)
		}
		pid, _ := uuid.NewV7()
		prov, err := q.CreateUserModelProvider(ctx, store.CreateUserModelProviderParams{
			ID: pid, UserID: alice.ID, Type: "openai-compatible", Label: label, ConfigEncrypted: enc,
		})
		if err != nil {
			t.Fatalf("CreateUserModelProvider: %v", err)
		}
		return prov
	}

	noKey := labelled("no key", `{"base_url":"http://x"}`)
	wantErr("provider without api_key",
		build(store.UpsertUserTTSConfigParams{ProviderRef: &noKey.ID}), "referenced provider has no api_key")

	wrongShape := labelled("wrong shape", `["api_key"]`)
	wantErr("provider config of the wrong shape",
		build(store.UpsertUserTTSConfigParams{ProviderRef: &wrongShape.ID}), "decode provider config")

	pid, _ := uuid.NewV7()
	garbled, err := q.CreateUserModelProvider(ctx, store.CreateUserModelProviderParams{
		ID: pid, UserID: alice.ID, Type: "openai-compatible", Label: "garbled", ConfigEncrypted: []byte("garbage"),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	wantErr("provider config that won't decrypt",
		build(store.UpsertUserTTSConfigParams{ProviderRef: &garbled.ID}), "decrypt provider config")

	wantErr("driver rejects keyless grok",
		build(store.UpsertUserTTSConfigParams{}), "api_key is required")

	wantErr("row with an unregistered kind",
		build(store.UpsertUserTTSConfigParams{Kind: "retired-kind"}), `unknown kind "retired-kind"`)
}

func TestTestSpeechConfig_ProviderFailureReportedInBand(t *testing.T) {
	t.Parallel()
	svc, q, _ := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")
	var body map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`bad key`))
	}))
	defer fake.Close()
	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{Kind: strPtr("openai-compatible"), BaseUrl: strPtr(fake.URL)})

	resp, err := svc.TestSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.TestSpeechConfigRequest{}))
	if err != nil {
		t.Fatalf("TestSpeechConfig: %v", err)
	}
	if resp.Msg.Ok || !strings.Contains(resp.Msg.ErrorMessage, "401") || !strings.Contains(resp.Msg.ErrorMessage, "bad key") || resp.Msg.AudioBytes != 0 {
		t.Errorf("msg=%+v", resp.Msg)
	}
	if body["input"] != testPhrase {
		t.Errorf("provider received %v, want the fixed test phrase", body["input"])
	}
}

func TestTTSHandler_RequestErrors(t *testing.T) {
	t.Parallel()
	svc, q, _ := newTestSvc(t)
	msgID, token, user := seedSpokenMessage(t, q, "alice", "Content long enough to be spoken aloud today.")

	req := httptest.NewRequest(http.MethodPost, "/tts", strings.NewReader(`{not json`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	svc.TTSHandler()(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid JSON body") {
		t.Errorf("bad JSON: %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("error content type=%q", ct)
	}

	if rec := postTTS(t, svc.TTSHandler(), token, uuid.NewString()); rec.Code != http.StatusNotFound {
		t.Errorf("unknown message: %d", rec.Code)
	}
	if rec := postTTS(t, svc.TTSHandler(), "expired-or-unknown", msgID.String()); rec.Code != http.StatusUnauthorized {
		t.Errorf("unknown token: %d", rec.Code)
	}

	// Disabled config: the build error is a 502 carrying the reason.
	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{Kind: strPtr("openai-compatible"), Enabled: boolPtr(false)})
	rec = postTTS(t, svc.TTSHandler(), token, msgID.String())
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "speech is disabled") {
		t.Errorf("disabled: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTTSHandler_NothingSpeakableIs422WithoutCallingProvider(t *testing.T) {
	t.Parallel()
	svc, q, _ := newTestSvc(t)
	calls := 0
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++ }))
	defer fake.Close()
	// A horizontal rule and raw HTML normalize to nothing.
	msgID, token, user := seedSpokenMessage(t, q, "alice", "---\n\n<div>\nmarkup\n</div>")
	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{Kind: strPtr("openai-compatible"), BaseUrl: strPtr(fake.URL)})

	rec := postTTS(t, svc.TTSHandler(), token, msgID.String())
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "no speakable text") {
		t.Errorf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if calls != 0 {
		t.Errorf("provider called %d times", calls)
	}
}

func TestTTSHandler_AuthBackendFailureIs500(t *testing.T) {
	t.Parallel()
	svc, _, _, pool := newSvcWithPool(t)
	pool.Close()
	rec := postTTS(t, svc.TTSHandler(), "any-token", uuid.NewString())
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "auth failed") {
		t.Errorf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// deadWriter fails every body write, as a hung-up client does.
type deadWriter struct {
	h      http.Header
	writes int
}

func (d *deadWriter) Header() http.Header       { return d.h }
func (d *deadWriter) WriteHeader(int)           {}
func (d *deadWriter) Write([]byte) (int, error) { d.writes++; return 0, errors.New("broken pipe") }

// When the client disconnects the handler stops writing and bills nothing:
// the audio was never delivered.
func TestTTSHandler_ClientGoneStopsAndSkipsCost(t *testing.T) {
	t.Parallel()
	svc, q, cipher := newTestSvc(t)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 64<<10))
	}))
	defer fake.Close()
	msgID, token, user := seedSpokenMessage(t, q, "alice", "Content long enough to be spoken aloud today.")
	prov := mustCreateProvider(t, q, cipher, user.ID, `{"api_key":"k"}`)
	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{
		Kind: strPtr("grok"), BaseUrl: strPtr(fake.URL), ProviderRef: strPtr(prov.ID.String()),
	})

	body, _ := json.Marshal(map[string]string{"message_id": msgID.String()})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/tts", bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	w := &deadWriter{h: http.Header{}}
	svc.TTSHandler()(w, req)
	cancel()

	if w.writes != 1 {
		t.Errorf("writes=%d want 1 (stop at the first failed write)", w.writes)
	}
	if n := costEventCount(t, q, user.ID, prov.ID); n != 0 {
		t.Errorf("%d cost events recorded for undelivered audio", n)
	}
}

func costEventCount(t *testing.T, q *store.Queries, userID, providerID uuid.UUID) int64 {
	t.Helper()
	totals, err := q.ListProviderCostTotals(context.WithoutCancel(t.Context()), store.ListProviderCostTotalsParams{UserID: userID})
	if err != nil {
		t.Fatalf("ListProviderCostTotals: %v", err)
	}
	for _, tr := range totals {
		if tr.ProviderID == providerID {
			return tr.EventCount
		}
	}
	return 0
}

func TestRecordCost(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	var logs bytes.Buffer
	svc := NewService(q, testCipher(t), slog.New(slog.NewTextHandler(&logs, nil)))
	msgID, _, user := seedSpokenMessage(t, q, "alice", "hello")
	prov := mustCreateProvider(t, q, testCipher(t), user.ID, `{"api_key":"k"}`)
	ctx := t.Context()
	r := httptest.NewRequest(http.MethodPost, "/tts", nil).WithContext(ctx)
	text := strings.Repeat("a", 1000)

	// No config row at all: nothing to attribute to.
	svc.recordCost(r, user.ID, msgID, "grok", text)
	// Standalone key (no provider_ref): skipped.
	rawUpsert(t, ctx, q, store.UpsertUserTTSConfigParams{UserID: user.ID, Kind: "openai-compatible", Enabled: true})
	svc.recordCost(r, user.ID, msgID, "openai-compatible", text)
	// Self-hosted openai-compatible (custom base URL): free.
	rawUpsert(t, ctx, q, store.UpsertUserTTSConfigParams{
		UserID: user.ID, Kind: "openai-compatible", Enabled: true, ProviderRef: &prov.ID,
		Config: []byte(`{"base_url":"http://kokoro.lan"}`),
	})
	svc.recordCost(r, user.ID, msgID, "openai-compatible", text)
	// A kind with no price entry.
	svc.recordCost(r, user.ID, msgID, "cov-unpriced", text)
	if n := costEventCount(t, q, user.ID, prov.ID); n != 0 {
		t.Fatalf("%d cost events from paths that must not bill", n)
	}

	// Vendor endpoint with a provider_ref: 1000 chars at $15/1M.
	rawUpsert(t, ctx, q, store.UpsertUserTTSConfigParams{
		UserID: user.ID, Kind: "openai-compatible", Enabled: true, ProviderRef: &prov.ID,
	})
	svc.recordCost(r, user.ID, msgID, "openai-compatible", text)

	var model, amount string
	var gotMsg uuid.UUID
	err := pool.QueryRow(ctx, `SELECT model_id, amount_usd::text, message_id FROM cost_events WHERE provider_id = $1`, prov.ID).
		Scan(&model, &amount, &gotMsg)
	if err != nil {
		t.Fatalf("read cost event: %v", err)
	}
	if model != "tts:openai-compatible" || gotMsg != msgID {
		t.Errorf("model=%q message=%v", model, gotMsg)
	}
	var want, got float64
	_ = json.Unmarshal([]byte(amount), &got)
	want = 0.015
	if got != want {
		t.Errorf("amount=%s want %v", amount, want)
	}

	// A ledger failure (message row gone) is logged, never surfaced.
	if logs.Len() != 0 {
		t.Fatalf("unexpected log output so far: %s", logs.String())
	}
	svc.recordCost(r, user.ID, uuid.New(), "openai-compatible", text)
	if !strings.Contains(logs.String(), "tts: cost record failed") {
		t.Errorf("ledger failure not logged: %q", logs.String())
	}
	if n := costEventCount(t, q, user.ID, prov.ID); n != 1 {
		t.Errorf("event count=%d want 1", n)
	}
}

func TestFloatToNumeric(t *testing.T) {
	t.Parallel()
	n := floatToNumeric(0.0000042)
	f, err := n.Float64Value()
	if err != nil || !n.Valid || f.Float64 != 0.0000042 {
		t.Errorf("numeric=%+v float=%v err=%v", n, f, err)
	}
	// Sub-1e-8 amounts round to the ledger's 8 decimal places.
	if f, _ := floatToNumeric(0.000000004).Float64Value(); f.Float64 != 0 {
		t.Errorf("sub-precision amount=%v want 0", f.Float64)
	}
}

func TestGetSpeechConfig_ReturnsStoredRow(t *testing.T) {
	t.Parallel()
	svc, q, cipher := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")
	prov := mustCreateProvider(t, q, cipher, user.ID, `{"api_key":"k"}`)
	update(t, svc, user, &psmithv1.UpdateSpeechConfigRequest{
		Kind: strPtr("openai-compatible"), Voice: strPtr("nova"), Model: strPtr("tts-1"), Speed: f64Ptr(1.25),
		BaseUrl: strPtr("http://kokoro.lan"), ApiKey: strPtr("secret"), ProviderRef: strPtr(prov.ID.String()),
	})
	resp, err := svc.GetSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.GetSpeechConfigRequest{}))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	c := resp.Msg.Config
	if c.Kind != "openai-compatible" || c.Voice != "nova" || c.Model != "tts-1" || c.Speed != 1.25 ||
		c.BaseUrl != "http://kokoro.lan" || !c.ApiKeySet || c.ProviderRef != prov.ID.String() || !c.Enabled {
		t.Errorf("config=%+v", c)
	}
	if strings.Contains(c.String(), "secret") {
		t.Error("Get leaked the api key")
	}
}

// NaN compares false against both range bounds; it must still be rejected as
// a caller error rather than failing later at JSON encoding.
func TestUpdateSpeechConfig_NaNSpeedRejected(t *testing.T) {
	t.Parallel()
	svc, q, _ := newTestSvc(t)
	user := mustCreateUser(t, q, "alice")
	_, err := svc.UpdateSpeechConfig(ctxAs(user), connect.NewRequest(&psmithv1.UpdateSpeechConfigRequest{Speed: f64Ptr(math.NaN())}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("err=%v want InvalidArgument", err)
	}
}
