package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/embeddersvc"
	"github.com/jdpedrie/psmith/server/store"
)

const (
	testEmbedModel = "nomic-embed-text"
	testEmbedURL   = "http://nas.local:11434/v1"
	testEmbedDims  = 768
)

// saveTestEmbedder stores an embedder config for the caller in ctx.
func saveTestEmbedder(t *testing.T, ctx context.Context, emb *embeddersvc.Service, enabled bool) {
	t.Helper()
	typ, base, model, dims, key := "openai", testEmbedURL, testEmbedModel, int32(testEmbedDims), "sk-stored"
	if _, err := emb.UpdateEmbedderConfig(ctx, connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{
		Type: &typ, BaseUrl: &base, Model: &model, Dimensions: &dims, ApiKey: &key, Enabled: &enabled,
	})); err != nil {
		t.Fatalf("UpdateEmbedderConfig: %v", err)
	}
}

// seedStoredEmbeddings gives uid a conversation of n messages, each holding
// a vector the test config's model and dimension would have produced.
func seedStoredEmbeddings(t *testing.T, q *store.Queries, uid uuid.UUID, n int) {
	t.Helper()
	ctx := context.Background()
	p, err := q.CreateProfile(ctx, store.CreateProfileParams{ID: uuid.New(), UserID: uid, Name: "embedded " + uuid.NewString()})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	c, err := q.CreateConversation(ctx, store.CreateConversationParams{ID: uuid.New(), UserID: uid, ProfileID: p.ID})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	cx, err := q.CreateContext(ctx, store.CreateContextParams{ID: uuid.New(), ConversationID: c.ID, ContextActivationTime: time.Now().UTC()})
	if err != nil {
		t.Fatalf("CreateContext: %v", err)
	}
	model := testEmbedModel
	for i := 0; i < n; i++ {
		m, err := q.CreateMessage(ctx, store.CreateMessageParams{ID: uuid.New(), ContextID: cx.ID, Role: "user", Content: "remember the tides"})
		if err != nil {
			t.Fatalf("CreateMessage: %v", err)
		}
		v := pgvector.NewVector(make([]float32, testEmbedDims))
		at := time.Now().UTC()
		if err := q.SetMessageEmbedding(ctx, store.SetMessageEmbeddingParams{ID: m.ID, Embedding: &v, EmbeddingModel: &model, EmbeddingAt: &at}); err != nil {
			t.Fatalf("SetMessageEmbedding: %v", err)
		}
	}
}

func storedCount(t *testing.T, q *store.Queries, uid uuid.UUID) int32 {
	t.Helper()
	n, err := q.CountEmbeddedMessages(context.Background(), uid)
	if err != nil {
		t.Fatalf("CountEmbeddedMessages: %v", err)
	}
	return n
}

func embedderConfig(t *testing.T, e setbEnv) *psmithv1.EmbedderConfig {
	t.Helper()
	resp, err := e.h.embedder.GetEmbedderConfig(e.ctx, connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
	if err != nil {
		t.Fatalf("GetEmbedderConfig: %v", err)
	}
	return resp.Msg.GetConfig()
}

// The State group counts what is stored, and the Danger zone holds the
// Delete stored embeddings card above Remove configuration.
func TestEmbedder_StoredRowAndDangerZone(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	saveTestEmbedder(t, e.ctx, e.h.embedder, true)
	seedStoredEmbeddings(t, e.q, e.uid, 3)

	body := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder", nil), http.StatusOK)
	for _, want := range []string{
		`Stored<span class="sb-sub">Messages the memory plugin can search.</span></span> <span class="sb-count tnum">3</span>`,
		`class="sec-title">Danger zone</h3>`,
		`<div class="sb-stack"><div class="group sb-g" id="sb-stored">`,
		`Delete stored embeddings<span class="sb-sub">Clears every stored vector. The messages and this configuration stay.</span>`,
		`href="/settings/embedder?stored=1" hx-get="/settings/embedder?stored=1&amp;fragment=sb-stored" hx-target="#sb-stored" hx-swap="outerHTML">Delete</a>`,
		`id="sb-remove"`, "Remove configuration",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if strings.Contains(body, `class="sec-title">Remove</h3>`) || strings.Contains(body, "What next?") {
		t.Error("the section still reads Remove, or the what-next card shows unasked")
	}
	if strings.Index(body, "Stored<span") > strings.Index(body, "Messages waiting") {
		t.Error("Stored sits below Messages waiting")
	}
	if strings.Index(body, `id="sb-stored"`) > strings.Index(body, `id="sb-remove"`) {
		t.Error("Delete stored embeddings sits below Remove configuration")
	}
}

// Delete asks in place with the real count, as a fragment for htmx and as a
// whole page for a plain link, and Cancel puts the row back.
func TestEmbedder_DeleteStoredAsks(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	saveTestEmbedder(t, e.ctx, e.h.embedder, true)
	seedStoredEmbeddings(t, e.q, e.uid, 1)

	frag := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?stored=1&fragment=sb-stored", nil), http.StatusOK)
	if !strings.HasPrefix(frag, `<div class="group sb-g sb-danger" id="sb-stored">`) || strings.Contains(frag, "<html") {
		t.Fatalf("the open fragment is not the card alone:\n%s", frag)
	}
	if !strings.Contains(frag, "<strong>Delete 1 stored embedding?</strong>") {
		t.Errorf("one vector should read singular:\n%s", frag)
	}

	seedStoredEmbeddings(t, e.q, e.uid, 1233)
	frag = wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?stored=1&fragment=sb-stored", nil), http.StatusOK)
	for _, want := range []string{
		"<strong>Delete 1,234 stored embeddings?</strong>",
		"Memory search finds nothing until messages are embedded again. The messages themselves are untouched.",
		`href="/settings/embedder" hx-get="/settings/embedder?fragment=sb-stored" hx-target="#sb-stored" hx-swap="outerHTML">Cancel</a>`,
		`<button class="btn h32 destructive sb-p14" type="submit" formaction="/settings/embedder/stored/delete" formnovalidate>Delete</button>`,
	} {
		if !strings.Contains(frag, want) {
			t.Errorf("open fragment is missing %q:\n%s", want, frag)
		}
	}

	page := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?stored=1", nil), http.StatusOK)
	if !strings.Contains(page, "<html") || !strings.Contains(page, "Delete 1,234 stored embeddings?") || !strings.Contains(page, "Remove configuration") {
		t.Error("without script, ?stored=1 should be the whole page with the question open")
	}
	if strings.Contains(page, "Remove the embedder configuration?") {
		t.Error("opening Delete opened Remove too")
	}

	closed := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?fragment=sb-stored", nil), http.StatusOK)
	if !strings.HasPrefix(closed, `<div class="group sb-g" id="sb-stored">`) || strings.Contains(closed, "stored embeddings?") || !strings.Contains(closed, "Delete stored embeddings") {
		t.Errorf("Cancel should fetch the closed row:\n%s", closed)
	}
	if got := storedCount(t, e.q, e.uid); got != 1234 {
		t.Errorf("asking and cancelling left %d vectors, want 1234", got)
	}
}

// With nothing stored the action is disabled and can't be opened by URL.
func TestEmbedder_DeleteStoredDisabledAtZero(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	saveTestEmbedder(t, e.ctx, e.h.embedder, true)

	body := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder", nil), http.StatusOK)
	if !strings.Contains(body, `<a class="btn h36 danger" role="link" aria-disabled="true">Delete</a>`) {
		t.Error("Delete should be disabled with nothing stored")
	}
	if strings.Contains(body, "stored=1") {
		t.Error("a disabled Delete still links to the question")
	}
	if !strings.Contains(body, `<span class="sb-count tnum">0</span>`) {
		t.Error("Stored should read 0")
	}
	for _, target := range []string{"/settings/embedder?stored=1", "/settings/embedder?stored=1&fragment=sb-stored"} {
		got := wantStatus(t, e.get(e.h.handleEmbedder, target, nil), http.StatusOK)
		if strings.Contains(got, "sb-danger") || strings.Contains(got, "stored embeddings?") {
			t.Errorf("%s offers to delete nothing", target)
		}
	}
	rec := e.post(e.h.handleEmbedderStoredDelete, "/settings/embedder/stored/delete", nil, nil)
	wantStatus(t, rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); loc != "/settings/embedder" {
		t.Errorf("a delete that cleared nothing redirects to %q, want the plain page", loc)
	}
}

// Confirming clears the vectors, keeps the config, and lands on the page
// with the cleared count, which draws the what-next card where Delete was.
func TestEmbedder_DeleteStoredClearsThenAsksWhatNext(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	saveTestEmbedder(t, e.ctx, e.h.embedder, true)
	seedStoredEmbeddings(t, e.q, e.uid, 3)

	rec := e.post(e.h.handleEmbedderStoredDelete, "/settings/embedder/stored/delete", nil, url.Values{"model": {"typed-not-saved"}})
	wantStatus(t, rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); loc != "/settings/embedder?cleared=3" {
		t.Fatalf("Location = %q, want /settings/embedder?cleared=3", loc)
	}
	if got := storedCount(t, e.q, e.uid); got != 0 {
		t.Fatalf("%d vectors left after the delete", got)
	}
	if c := embedderConfig(t, e); !c.GetEnabled() || c.GetModel() != testEmbedModel || !c.GetApiKeySet() {
		t.Errorf("the delete touched the config: %+v", c)
	}

	body := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?cleared=3", nil), http.StatusOK)
	for _, want := range []string{
		`<div class="sb-stack"><div class="group sb-g" id="sb-stored"><div class="grow sb-confirm">`,
		"<strong>Embeddings deleted. What next?</strong>",
		"Re-embedding sends all 3 messages through nomic-embed-text again, oldest first. Turning it off keeps this configuration and stops embedding.",
		`<button class="btn h32 sb-n sb-p14" type="submit" formaction="/settings/embedder/stored/off" formnovalidate>Turn embedding off</button>`,
		`<a class="btn h32 primary sb-p14" href="/settings/embedder" hx-get="/settings/embedder?fragment=sb-stored" hx-target="#sb-stored" hx-swap="outerHTML" hx-replace-url="/settings/embedder">Re-embed</a>`,
		`<span class="sb-count tnum">0</span>`,
		"Remove configuration",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("what-next page is missing %q", want)
		}
	}
	if strings.Contains(body, "Delete stored embeddings") || strings.Contains(body, "sb-danger") {
		t.Error("the what-next card should replace the Delete card, and not be red")
	}

	one := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?cleared=1", nil), http.StatusOK)
	if !strings.Contains(one, "Re-embedding sends the 1 message through nomic-embed-text again, oldest first.") {
		t.Error("one cleared vector should read \"the 1 message\"")
	}
	big := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?cleared=48112", nil), http.StatusOK)
	if !strings.Contains(big, "sends all 48,112 messages through") {
		t.Error("the cleared count should be grouped in thousands")
	}

	// Re-embed fetches this: the card as it normally stands.
	frag := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?fragment=sb-stored", nil), http.StatusOK)
	if strings.Contains(frag, "What next?") || !strings.Contains(frag, "Delete stored embeddings") {
		t.Errorf("Re-embed should put the Delete card back:\n%s", frag)
	}
}

// A reload without a usable count, or with the embedder off, is the normal page.
func TestEmbedder_WhatNextNeedsCountAndEnabled(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	saveTestEmbedder(t, e.ctx, e.h.embedder, true)
	for _, q := range []string{"", "?cleared=", "?cleared=0", "?cleared=-4", "?cleared=many", "?cleared=1.5"} {
		body := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder"+q, nil), http.StatusOK)
		if strings.Contains(body, "What next?") || !strings.Contains(body, "Delete stored embeddings") {
			t.Errorf("%q should show the normal page", q)
		}
	}
	saveTestEmbedder(t, e.ctx, e.h.embedder, false)
	body := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder?cleared=3", nil), http.StatusOK)
	if strings.Contains(body, "What next?") || !strings.Contains(body, "Delete stored embeddings") {
		t.Error("with the embedder off there is nothing to ask")
	}
}

// Turn embedding off flips only the flag: the saved fields stay, and what
// the page's form happened to post is not saved.
func TestEmbedder_TurnOffKeepsSavedConfig(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	saveTestEmbedder(t, e.ctx, e.h.embedder, true)

	rec := e.post(e.h.handleEmbedderStoredOff, "/settings/embedder/stored/off", nil, url.Values{
		"type": {"openai"}, "base_url": {"http://typed.example/v1"}, "model": {"typed-model"}, "dimensions": {"1024"},
		"api_key": {"sk-typed"}, "enabled": {"true"},
	})
	wantStatus(t, rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); loc != "/settings/embedder" {
		t.Errorf("Location = %q, want /settings/embedder", loc)
	}
	c := embedderConfig(t, e)
	if c.GetEnabled() {
		t.Fatal("the embedder is still on")
	}
	if c.GetType() != "openai" || c.GetBaseUrl() != testEmbedURL || c.GetModel() != testEmbedModel || c.GetDimensions() != testEmbedDims || !c.GetApiKeySet() {
		t.Errorf("turning off changed the saved config: %+v", c)
	}
	row, err := e.q.GetUserEmbedderConfig(context.Background(), e.uid)
	if err != nil {
		t.Fatal(err)
	}
	if string(row.ApiKeyEncrypted) != "sk-stored" {
		t.Errorf("stored key = %q, want the one saved before", row.ApiKeyEncrypted)
	}
	body := wantStatus(t, e.get(e.h.handleEmbedder, "/settings/embedder", nil), http.StatusOK)
	if !strings.Contains(body, `role="switch" aria-checked="false" aria-labelledby="emon"`) || !strings.Contains(body, "Worker idle") {
		t.Error("the page should show the switch off and the worker idle")
	}

	// Already off: nothing to do, and still a redirect.
	wantStatus(t, e.post(e.h.handleEmbedderStoredOff, "/settings/embedder/stored/off", nil, nil), http.StatusSeeOther)
	if embedderConfig(t, e).GetEnabled() {
		t.Error("a second turn-off turned it on")
	}
}

// A user with no saved config has nothing to turn off, and asking doesn't
// invent a row from the defaults.
func TestEmbedder_TurnOffWithoutConfigCreatesNone(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	wantStatus(t, e.post(e.h.handleEmbedderStoredOff, "/settings/embedder/stored/off", nil, nil), http.StatusSeeOther)
	if _, err := e.q.GetUserEmbedderConfig(context.Background(), e.uid); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("GetUserEmbedderConfig err = %v, want no row", err)
	}
}

// A failing database is an error, not a redirect that claims it worked.
func TestEmbedder_StoredActionsReportFailure(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	saveTestEmbedder(t, e.ctx, e.h.embedder, true)
	seedStoredEmbeddings(t, e.q, e.uid, 2)
	dead, cancel := context.WithCancel(e.ctx)
	cancel()
	e.ctx = dead
	for name, fn := range map[string]http.HandlerFunc{"delete": e.h.handleEmbedderStoredDelete, "off": e.h.handleEmbedderStoredOff} {
		if rec := e.post(fn, "/settings/embedder/stored/"+name, nil, nil); rec.Code != http.StatusInternalServerError {
			t.Errorf("%s with a dead context: status %d, want 500", name, rec.Code)
		}
	}
	if got := storedCount(t, e.q, e.uid); got != 2 {
		t.Errorf("%d vectors left, want 2", got)
	}
}

func TestEmbedderStoredWording(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		n    int32
		open bool
		want sbConfirmVM
	}{
		{0, true, sbConfirmVM{Open: false, Disabled: true, Question: "Delete 0 stored embeddings?"}},
		{1, true, sbConfirmVM{Open: true, Question: "Delete 1 stored embedding?"}},
		{48112, false, sbConfirmVM{Open: false, Question: "Delete 48,112 stored embeddings?"}},
	} {
		got := embedderDeleteStored(tc.open, tc.n)
		if got.Open != tc.want.Open || got.Disabled != tc.want.Disabled || got.Question != tc.want.Question {
			t.Errorf("embedderDeleteStored(%v, %d) = open %v, disabled %v, %q", tc.open, tc.n, got.Open, got.Disabled, got.Question)
		}
		if got.ID != "sb-stored" || !got.InForm || got.Verb != "Delete" {
			t.Errorf("embedderDeleteStored(%v, %d) wiring: %+v", tc.open, tc.n, got)
		}
	}
	if got := embedderWhatNextDetail(2, ""); !strings.HasPrefix(got, "Re-embedding sends all 2 messages through the model again") {
		t.Errorf("no model name: %q", got)
	}
}
