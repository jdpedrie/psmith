package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/embeddersvc"
	_ "github.com/jdpedrie/psmith/server/embeddings/openai" // registers the "openai" embedder type
	"github.com/jdpedrie/psmith/server/langfuse"
	"github.com/jdpedrie/psmith/server/langfusesvc"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func TestEmbedderSettings(t *testing.T) {
	t.Parallel()

	pool := testutil.Pool(t)
	q := store.New(pool)
	emb := embeddersvc.NewService(q, crypto.Nop{}, func(uuid.UUID) {}, slog.Default())
	h := New(Deps{Queries: q, Auth: auth.NewService(q), Embedder: emb, Logger: slog.Default()})

	userCtx, _ := seedUserCtx(t, q)

	// Page renders for an unconfigured user.
	pageRec := do(h.handleEmbedder, httptest.NewRequest("GET", "/settings/embedder", nil).WithContext(userCtx))
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "Embedder") {
		t.Fatalf("embedder page bad; code=%d", pageRec.Code)
	}
	if !strings.Contains(pageRec.Body.String(), `name="dimensions"`) || !strings.Contains(pageRec.Body.String(), `value="768"`) {
		t.Error("the page does not offer the dimension, defaulted to 768")
	}

	// Save a config.
	form := url.Values{
		"enabled":    {"true"},
		"type":       {"openai"},
		"base_url":   {"http://localhost:11434/v1"},
		"model":      {"text-embedding-3-small"},
		"dimensions": {"1536"},
		"api_key":    {"sk-x"},
	}
	saveReq := httptest.NewRequest("POST", "/settings/embedder", strings.NewReader(form.Encode())).WithContext(userCtx)
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := do(h.handleEmbedderSave, saveReq); rec.Code != http.StatusSeeOther {
		t.Fatalf("embedder save status=%d; body:\n%s", rec.Code, rec.Body.String())
	}

	got, err := emb.GetEmbedderConfig(userCtx, connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
	if err != nil {
		t.Fatalf("GetEmbedderConfig: %v", err)
	}
	c := got.Msg.GetConfig()
	if c.GetModel() != "text-embedding-3-small" || c.GetDimensions() != 1536 || !c.GetEnabled() || !c.GetApiKeySet() {
		t.Errorf("config not persisted: %+v", c)
	}

	post := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/settings/embedder", strings.NewReader(form.Encode())).WithContext(userCtx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return do(h.handleEmbedderSave, req)
	}
	dimensions := func() int32 {
		got, err := emb.GetEmbedderConfig(userCtx, connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
		if err != nil {
			t.Fatalf("GetEmbedderConfig: %v", err)
		}
		return got.Msg.GetConfig().GetDimensions()
	}

	// The page shows the stored dimension, so a save from it can't reset one
	// set from another client.
	if body := do(h.handleEmbedder, httptest.NewRequest("GET", "/settings/embedder", nil).WithContext(userCtx)).Body.String(); !strings.Contains(body, `value="1536"`) {
		t.Error("the page does not show the stored dimension")
	}

	// A form without the field leaves the dimension alone.
	form.Del("dimensions")
	if rec := post(form); rec.Code != http.StatusSeeOther {
		t.Fatalf("save without dimensions status=%d", rec.Code)
	}
	if d := dimensions(); d != 1536 {
		t.Errorf("dimensions = %d after a save that did not send them, want 1536", d)
	}

	// A refused save redirects to the page it kept, which has what was
	// typed and says why.
	refused := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.Contains(loc, "shown=") {
			t.Fatalf("status=%d location=%q, want a redirect to a kept page", rec.Code, loc)
		}
		return do(h.shownOr(func(http.ResponseWriter, *http.Request) {
			t.Errorf("GET %s didn't find the kept page", loc)
		}), httptest.NewRequest("GET", loc, nil).WithContext(userCtx)).Body.String()
	}
	form.Set("dimensions", "lots")
	if body := refused(post(form)); !strings.Contains(body, "whole number") || !strings.Contains(body, `value="lots"`) {
		t.Error("a non-numeric dimension was not refused with what was typed")
	}
	form.Set("dimensions", "9000")
	if body := refused(post(form)); !strings.Contains(body, "between 1 and 8192") || !strings.Contains(body, `value="9000"`) {
		t.Error("an out-of-range dimension was not refused with the range")
	}
	if d := dimensions(); d != 1536 {
		t.Errorf("dimensions = %d after two refused saves, want 1536", d)
	}
}

func TestLangfuseSettings(t *testing.T) {
	t.Parallel()

	pool := testutil.Pool(t)
	q := store.New(pool)
	emitter := langfuse.NewEmitter(slog.Default(), langfuse.EmitterConfig{})
	defer emitter.Stop(context.Background())
	lf := langfusesvc.NewService(q, crypto.Nop{}, emitter, slog.Default())
	h := New(Deps{Queries: q, Auth: auth.NewService(q), Langfuse: lf, Logger: slog.Default()})

	userCtx, _ := seedUserCtx(t, q)

	pageRec := do(h.handleLangfuse, httptest.NewRequest("GET", "/settings/langfuse", nil).WithContext(userCtx))
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "Langfuse") {
		t.Fatalf("langfuse page bad; code=%d", pageRec.Code)
	}

	form := url.Values{
		"enabled":    {"true"},
		"host":       {"https://us.cloud.langfuse.com"},
		"public_key": {"pk-123"},
		"secret_key": {"sk-456"},
	}
	saveReq := httptest.NewRequest("POST", "/settings/langfuse", strings.NewReader(form.Encode())).WithContext(userCtx)
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := do(h.handleLangfuseSave, saveReq); rec.Code != http.StatusSeeOther {
		t.Fatalf("langfuse save status=%d; body:\n%s", rec.Code, rec.Body.String())
	}

	got, err := lf.GetLangfuseConfig(userCtx, connect.NewRequest(&psmithv1.GetLangfuseConfigRequest{}))
	if err != nil {
		t.Fatalf("GetLangfuseConfig: %v", err)
	}
	c := got.Msg.GetConfig()
	if c.GetPublicKey() != "pk-123" || !c.GetEnabled() || !c.GetSecretKeySet() {
		t.Errorf("config not persisted: %+v", c)
	}
}

// seedUserCtx creates a user and returns a context carrying it.
func seedUserCtx(t *testing.T, q *store.Queries) (context.Context, uuid.UUID) {
	t.Helper()
	uid, _ := uuid.NewV7()
	user, err := q.CreateUser(context.Background(), store.CreateUserParams{ID: uid, Username: t.Name(), PasswordHash: "x"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return auth.ContextWithUser(context.Background(), auth.User{ID: user.ID, Username: "u"}), user.ID
}
