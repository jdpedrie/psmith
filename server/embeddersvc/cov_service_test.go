package embeddersvc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/embeddings"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

// twoForOne answers every Embed call with two vectors.
type twoForOne struct{}

func (twoForOne) Model() string   { return "two-for-one" }
func (twoForOne) Dimensions() int { return 4 }
func (twoForOne) Embed(context.Context, []string) ([][]float32, error) {
	return [][]float32{make([]float32, 4), make([]float32, 4)}, nil
}

func init() {
	embeddings.Register("cov-two-for-one", func(json.RawMessage) (embeddings.Embedder, error) {
		return twoForOne{}, nil
	})
}

type brokenCipher struct{}

func (brokenCipher) Encrypt([]byte) ([]byte, error) { return nil, errors.New("kms unavailable") }
func (brokenCipher) Decrypt([]byte) ([]byte, error) { return nil, errors.New("kms unavailable") }

func aesCipher(t *testing.T) crypto.Cipher {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	c, err := crypto.NewAESGCM(key)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	return c
}

// poolFixture exposes the pool (to force query errors) and takes the cipher.
func poolFixture(t *testing.T, cipher crypto.Cipher, invalidate func(uuid.UUID)) (fixture, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	user, err := q.CreateUser(t.Context(), store.CreateUserParams{
		ID: uuid.New(), Username: "embeddersvc-cov-" + uuid.NewString()[:8], PasswordHash: "x",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ctx := auth.ContextWithUser(context.WithoutCancel(t.Context()), auth.User{ID: user.ID, Username: user.Username})
	return fixture{svc: NewService(q, cipher, invalidate, nil), user: user, cipher: cipher, queries: q, ctxAsUser: ctx}, pool
}

func updateErr(f fixture, req *psmithv1.UpdateEmbedderConfigRequest) error {
	_, err := f.svc.UpdateEmbedderConfig(f.ctxAsUser, connect.NewRequest(req))
	return err
}

func TestRPCs_DatabaseFailureIsInternal(t *testing.T) {
	t.Parallel()
	f, pool := poolFixture(t, nil, nil)
	pool.Close()
	ctx := f.ctxAsUser

	_, err := f.svc.GetEmbedderConfig(ctx, connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Get: %v", err)
	}
	if err := updateErr(f, &psmithv1.UpdateEmbedderConfigRequest{}); connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Update: %v", err)
	}
	_, err = f.svc.DeleteEmbedderConfig(ctx, connect.NewRequest(&psmithv1.DeleteEmbedderConfigRequest{}))
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Delete: %v", err)
	}
	_, err = f.svc.TestEmbedderConfig(ctx, connect.NewRequest(&psmithv1.TestEmbedderConfigRequest{}))
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Test: %v", err)
	}
	_, err = f.svc.GetEmbedderStats(ctx, connect.NewRequest(&psmithv1.GetEmbedderStatsRequest{}))
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("Stats: %v", err)
	}
	_, err = f.svc.DeleteStoredEmbeddings(ctx, connect.NewRequest(&psmithv1.DeleteStoredEmbeddingsRequest{}))
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Errorf("DeleteStoredEmbeddings: %v", err)
	}

	// A database outage is not "no embedder": the worker must not set
	// the user aside for it.
	_, err = NewDBResolver(f.queries, nil)(ctx, f.user.ID)
	if err == nil || errors.Is(err, embeddings.ErrNoEmbedderForUser) {
		t.Errorf("resolver: err=%v", err)
	}
}

func TestUpdateEmbedderConfig_FieldValidation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	cases := []struct {
		name string
		req  *psmithv1.UpdateEmbedderConfigRequest
		code connect.Code
		msg  string
	}{
		{"blank type", &psmithv1.UpdateEmbedderConfigRequest{Type: strPtr("   ")}, connect.CodeInvalidArgument, "type cannot be empty"},
		{"blank base_url", &psmithv1.UpdateEmbedderConfigRequest{BaseUrl: strPtr(" / ")}, connect.CodeFailedPrecondition, "base_url and model are both required"},
		{"blank model", &psmithv1.UpdateEmbedderConfigRequest{Model: strPtr("  ")}, connect.CodeFailedPrecondition, "base_url and model are both required"},
	}
	for _, tc := range cases {
		err := updateErr(f, tc.req)
		if connect.CodeOf(err) != tc.code || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err=%v", tc.name, err)
		}
	}
	if _, err := f.queries.GetUserEmbedderConfig(f.ctxAsUser, f.user.ID); err == nil {
		t.Error("a rejected update created a row")
	}
	if f.invalCnt.n != 0 {
		t.Errorf("cache invalidated %d times by rejected updates", f.invalCnt.n)
	}

	resp, err := f.svc.UpdateEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{
		Type: strPtr(" openai "), BaseUrl: strPtr("  https://api.example.com/v1///  "), Model: strPtr(" m "),
	}))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	c := resp.Msg.Config
	if c.Type != "openai" || c.BaseUrl != "https://api.example.com/v1" || c.Model != "m" || c.Dimensions != 768 || c.Enabled {
		t.Errorf("config=%+v; text fields are trimmed, dimensions default, new rows start disabled", c)
	}
	if f.invalCnt.n != 1 || f.invalCnt.ids[0] != f.user.ID {
		t.Errorf("invalidations=%d ids=%v", f.invalCnt.n, f.invalCnt.ids)
	}
}

func TestUpdateEmbedderConfig_EncryptFailure(t *testing.T) {
	t.Parallel()
	f, _ := poolFixture(t, brokenCipher{}, nil)
	err := updateErr(f, &psmithv1.UpdateEmbedderConfigRequest{ApiKey: strPtr("sk-x")})
	if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "encrypt api_key") {
		t.Errorf("err=%v", err)
	}
	if _, err := f.queries.GetUserEmbedderConfig(f.ctxAsUser, f.user.ID); err == nil {
		t.Error("row written despite the encrypt failure")
	}
	// A whitespace-only key is a clear, which needs no cipher.
	if err := updateErr(f, &psmithv1.UpdateEmbedderConfigRequest{ApiKey: strPtr("  ")}); err != nil {
		t.Errorf("clearing the key: %v", err)
	}
}

func TestCorruptStoredConfig(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.queries.UpsertUserEmbedderConfig(f.ctxAsUser, store.UpsertUserEmbedderConfigParams{
		UserID: f.user.ID, Type: "openai", Config: []byte(`{"dimensions":"many"}`), Enabled: true,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	err := updateErr(f, &psmithv1.UpdateEmbedderConfigRequest{Model: strPtr("m")})
	if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "decode existing config") {
		t.Errorf("Update: %v", err)
	}
	if got := runTest(t, f); got.Ok || !strings.Contains(got.ErrorMessage, "decode config") {
		t.Errorf("Test=%+v", got)
	}
	if _, err := NewDBResolver(f.queries, f.cipher)(f.ctxAsUser, f.user.ID); err == nil || !strings.Contains(err.Error(), "decode config") {
		t.Errorf("resolver: %v", err)
	}
}

func TestTestEmbedderConfig_BuildAndProbeFailures(t *testing.T) {
	t.Parallel()

	t.Run("unregistered type in the row", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		if _, err := f.queries.UpsertUserEmbedderConfig(f.ctxAsUser, store.UpsertUserEmbedderConfigParams{
			UserID: f.user.ID, Type: "retired-driver", Config: []byte(`{"base_url":"http://x","model":"m","dimensions":3}`), Enabled: true,
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if got := runTest(t, f); got.Ok || !strings.Contains(got.ErrorMessage, `unknown embedder "retired-driver"`) {
			t.Errorf("Test=%+v", got)
		}
	})

	t.Run("api key that won't decrypt", func(t *testing.T) {
		t.Parallel()
		f, _ := poolFixture(t, aesCipher(t), nil)
		if _, err := f.queries.UpsertUserEmbedderConfig(f.ctxAsUser, store.UpsertUserEmbedderConfigParams{
			UserID: f.user.ID, Type: "openai", Config: []byte(`{"base_url":"http://x","model":"m","dimensions":3}`),
			ApiKeyEncrypted: []byte("written under another key"), Enabled: true,
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if got := runTest(t, f); got.Ok || !strings.Contains(got.ErrorMessage, "decrypt api_key") {
			t.Errorf("Test=%+v", got)
		}
	})

	t.Run("wrong number of vectors", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		if err := updateErr(f, &psmithv1.UpdateEmbedderConfigRequest{Type: strPtr("cov-two-for-one"), Dimensions: int32Ptr(4)}); err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got := runTest(t, f); got.Ok || got.ErrorMessage != "the embedder returned 2 vectors for one input" {
			t.Errorf("Test=%+v", got)
		}
	})
}

// The stored key is encrypted at rest and reaches the driver decrypted, on
// both the Test RPC and the resolver the worker uses.
func TestAPIKey_EncryptedAtRestDecryptedForTheDriver(t *testing.T) {
	t.Parallel()
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.1,0.2,0.3]}]}`))
	}))
	defer srv.Close()

	invalidated := 0
	f, _ := poolFixture(t, aesCipher(t), func(uuid.UUID) { invalidated++ })
	enabled := true
	if err := updateErr(f, &psmithv1.UpdateEmbedderConfigRequest{
		BaseUrl: strPtr(srv.URL), Model: strPtr("m"), Dimensions: int32Ptr(3), ApiKey: strPtr("  sk-live-ish  "), Enabled: &enabled,
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	row, err := f.queries.GetUserEmbedderConfig(f.ctxAsUser, f.user.ID)
	if err != nil {
		t.Fatalf("read row: %v", err)
	}
	if len(row.ApiKeyEncrypted) == 0 || strings.Contains(string(row.ApiKeyEncrypted), "sk-live-ish") || strings.Contains(string(row.Config), "sk-live-ish") {
		t.Errorf("api key not encrypted at rest: key=%q config=%s", row.ApiKeyEncrypted, row.Config)
	}

	if got := runTest(t, f); !got.Ok {
		t.Fatalf("Test=%+v", got)
	}
	emb, err := NewDBResolver(f.queries, f.cipher)(f.ctxAsUser, f.user.ID)
	if err != nil {
		t.Fatalf("resolver: %v", err)
	}
	if emb.Model() != "m" || emb.Dimensions() != 3 {
		t.Errorf("resolved model=%q dims=%d", emb.Model(), emb.Dimensions())
	}
	if _, err := emb.Embed(f.ctxAsUser, []string{"hello"}); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(auths) != 2 || auths[0] != "Bearer sk-live-ish" || auths[1] != "Bearer sk-live-ish" {
		t.Errorf("Authorization headers=%q; the key is trimmed and sent decrypted", auths)
	}

	if _, err := f.svc.DeleteEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.DeleteEmbedderConfigRequest{})); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if invalidated != 2 {
		t.Errorf("cache invalidated %d times, want once per write (update, delete)", invalidated)
	}
}

// With no cache wired the write paths still work.
func TestService_NilInvalidatorAndCipher(t *testing.T) {
	t.Parallel()
	f, _ := poolFixture(t, nil, nil)
	if err := updateErr(f, &psmithv1.UpdateEmbedderConfigRequest{ApiKey: strPtr("plain")}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	row, _ := f.queries.GetUserEmbedderConfig(f.ctxAsUser, f.user.ID)
	if string(row.ApiKeyEncrypted) == "" {
		t.Error("api key not stored")
	}
	if _, err := f.svc.DeleteEmbedderConfig(f.ctxAsUser, connect.NewRequest(&psmithv1.DeleteEmbedderConfigRequest{})); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := f.queries.GetUserEmbedderConfig(f.ctxAsUser, f.user.ID); err == nil {
		t.Error("row survived Delete")
	}
}
