package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/conversations"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/embeddersvc"
	"github.com/jdpedrie/psmith/server/langfuse"
	"github.com/jdpedrie/psmith/server/langfusesvc"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/modelmeta/modelmetatest"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/preferencessvc"
	"github.com/jdpedrie/psmith/server/profiles"
	"github.com/jdpedrie/psmith/server/speechsvc"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
	"github.com/jdpedrie/psmith/server/testutil"
)

// cov2World is a handler with every service wired over one private database
// and a signed-in admin, so a test can break the database under any page.
type cov2World struct {
	pool   *pgxpool.Pool
	q      *store.Queries
	h      *Handler
	ctx    context.Context
	uid    uuid.UUID
	user   auth.User
	prof   *profiles.Service
	models *modelproviders.Service
	convos *conversations.Service
	cat    *modelmeta.LiveCatalog
}

func newCov2World(t *testing.T) cov2World {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	cat := modelmetatest.Offline()
	sup := stream.New(q, slog.Default())
	convos := conversations.NewService(q, pool, cat, sup, crypto.Nop{}, nil, slog.Default())
	models := modelproviders.NewService(q, cat, crypto.Nop{}, slog.Default())
	prof := profiles.NewService(q, pool, crypto.Nop{})
	emitter := langfuse.NewEmitter(slog.Default(), langfuse.EmitterConfig{})
	t.Cleanup(func() { emitter.Stop(context.Background()) })
	h := New(Deps{
		Queries: q, Auth: auth.NewService(q), Conversations: convos, Models: models, Profiles: prof,
		Supervisor: sup, Preferences: preferencessvc.NewService(q), Logger: slog.Default(),
		Embedder: embeddersvc.NewService(q, crypto.Nop{}, func(uuid.UUID) {}, slog.Default()),
		Langfuse: langfusesvc.NewService(q, crypto.Nop{}, emitter, slog.Default()),
		Speech:   speechsvc.NewService(q, crypto.Nop{}, slog.Default()),
	})
	uid, _ := uuid.NewV7()
	row, err := q.CreateUser(context.Background(), store.CreateUserParams{ID: uid, Username: "u" + uid.String()[24:], PasswordHash: "x", IsAdmin: true})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	u := auth.User{ID: row.ID, Username: row.Username, IsAdmin: true, CreatedAt: row.CreatedAt}
	return cov2World{pool: pool, q: q, h: h, ctx: auth.ContextWithUser(context.Background(), u), uid: row.ID, user: u, prof: prof, models: models, convos: convos, cat: cat}
}

// sa drives the world through the settings routes as mounted.
func (w cov2World) sa(t *testing.T) *saEnv {
	t.Helper()
	return &saEnv{t: t, h: w.h, q: w.q, user: w.user, ctx: w.ctx, models: w.models}
}

func (w cov2World) get(fn http.HandlerFunc, target string, path map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil).WithContext(w.ctx)
	for k, v := range path {
		req.SetPathValue(k, v)
	}
	return do(fn, req)
}

func (w cov2World) post(fn http.HandlerFunc, target string, path map[string]string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", target, strings.NewReader(form.Encode())).WithContext(w.ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range path {
		req.SetPathValue(k, v)
	}
	return do(fn, req)
}

// shown follows a refused POST's redirect to the page it kept.
func (w cov2World) shown(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	wantStatus(t, rec, http.StatusSeeOther)
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "shown=") {
		t.Fatalf("redirected to %q, which shows nothing kept", loc)
	}
	req := httptest.NewRequest("GET", loc, nil).WithContext(w.ctx)
	return wantStatus(t, do(w.h.shownOr(func(http.ResponseWriter, *http.Request) {
		t.Errorf("GET %s didn't find the kept page", loc)
	}), req), http.StatusOK)
}

// provider stores a provider with one enabled model and returns the
// provider's id.
func (w cov2World) provider(t *testing.T, label, modelID, display string) string {
	t.Helper()
	ctx := context.Background()
	id, _ := uuid.NewV7()
	if _, err := w.q.CreateUserModelProvider(ctx, store.CreateUserModelProviderParams{
		ID: id, UserID: w.uid, Type: "anthropic", Label: label, ConfigEncrypted: []byte(`{"api_key":"x","base_url":"http://127.0.0.1:1"}`),
	}); err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	w.model(t, id.String(), modelID, display)
	return id.String()
}

func (w cov2World) model(t *testing.T, providerID, modelID, display string) {
	t.Helper()
	if _, err := w.q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID: uuid.MustParse(providerID), ModelID: modelID, DisplayName: display,
		MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
}

func (w cov2World) profile(t *testing.T, req *psmithv1.CreateProfileRequest) string {
	t.Helper()
	resp, err := w.prof.CreateProfile(w.ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	return resp.Msg.GetProfile().GetId()
}

func (w cov2World) updateProfile(t *testing.T, req *psmithv1.UpdateProfileRequest) {
	t.Helper()
	if _, err := w.prof.UpdateProfile(w.ctx, connect.NewRequest(req)); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
}

func (w cov2World) loadProfile(t *testing.T, id string) *psmithv1.Profile {
	t.Helper()
	resp, err := w.prof.GetProfile(w.ctx, connect.NewRequest(&psmithv1.GetProfileRequest{Id: id}))
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	return resp.Msg.GetProfile()
}

func (w cov2World) conversation(t *testing.T, profileID string) string {
	t.Helper()
	resp, err := w.convos.CreateConversation(w.ctx, connect.NewRequest(&psmithv1.CreateConversationRequest{ProfileId: profileID}))
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	return resp.Msg.GetConversation().GetId()
}

func (w cov2World) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := w.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (w cov2World) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// Database faults are injected into the test's private database rather than
// mocked. Hiding a table fails every statement against it; a row trigger
// fails writes while reads keep working. One fault per database.

func cov2HideTable(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `ALTER TABLE `+table+` RENAME TO `+table+`_cov_hidden`); err != nil {
		t.Fatalf("hide %s: %v", table, err)
	}
}

// cov2FailWrites refuses the named operations ("INSERT OR UPDATE OR DELETE")
// on table. when, if not empty, narrows the trigger to rows matching it.
func cov2FailWrites(t *testing.T, pool *pgxpool.Pool, table, ops, when string) {
	t.Helper()
	bg := context.Background()
	if _, err := pool.Exec(bg, `CREATE OR REPLACE FUNCTION cov_refuse_write() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'cov: injected write fault'; END $$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create fault function: %v", err)
	}
	stmt := `CREATE TRIGGER cov_refuse_write BEFORE ` + ops + ` ON ` + table + ` FOR EACH ROW `
	if when != "" {
		stmt += `WHEN (` + when + `) `
	}
	if _, err := pool.Exec(bg, stmt+`EXECUTE FUNCTION cov_refuse_write()`); err != nil {
		t.Fatalf("create fault trigger on %s: %v", table, err)
	}
}

func (w cov2World) hideTable(t *testing.T, table string) {
	t.Helper()
	cov2HideTable(t, w.pool, table)
}

func (w cov2World) failWrites(t *testing.T, table, ops, when string) {
	t.Helper()
	cov2FailWrites(t, w.pool, table, ops, when)
}

const cov2AllWrites = "INSERT OR UPDATE OR DELETE"
