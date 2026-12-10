package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/store"
)

// The price-change note on the list column (ADR-0023): the web counterpart
// of the iOS chats list's note.

func (e listEnv) priceChange(t *testing.T, userID, providerID uuid.UUID, name string) uuid.UUID {
	t.Helper()
	id, _ := uuid.NewV7()
	f := func(v float64) *float64 { return &v }
	if _, err := e.q.InsertModelPriceChange(context.Background(), store.InsertModelPriceChangeParams{
		ID: id, UserID: userID, UserModelProviderID: providerID, ModelID: strings.ToLower(name), DisplayName: name,
		OldInputPerMillion: f(15), OldOutputPerMillion: f(75), OldCacheReadPerMillion: f(1.5),
		NewInputPerMillion: f(12), NewOutputPerMillion: f(60), NewCacheReadPerMillion: f(1.5),
	}); err != nil {
		t.Fatalf("InsertModelPriceChange: %v", err)
	}
	return id
}

func (e listEnv) openChanges(t *testing.T, userID uuid.UUID) int {
	t.Helper()
	rows, err := e.q.ListOpenModelPriceChanges(context.Background(), userID)
	if err != nil {
		t.Fatalf("ListOpenModelPriceChanges: %v", err)
	}
	return len(rows)
}

func TestPriceNote_ShowsOnTheListAndADismissalClearsIt(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	e.newConv(t, "Tide tables")
	if body := e.get(e.h.handleChats, "/chats", nil).Body.String(); strings.Contains(body, "price-note") {
		t.Fatal("a list with no price changes shows a note")
	}
	opus := e.priceChange(t, e.fx.userID, e.fx.providerID, "Claude Opus")
	e.priceChange(t, e.fx.userID, e.fx.providerID, "Gemini Pro")

	body := e.get(e.h.handleChats, "/chats", nil).Body.String()
	mustContain(t, body,
		"Claude Opus price changed", "Gemini Pro price changed",
		"Input $15 → $12 per 1M tokens", "Output $75 → $60 per 1M tokens",
		`action="/price-changes/`+opus.String()+`/dismiss"`,
		`aria-label="Dismiss price change for Claude Opus"`,
		"Tide tables")
	if strings.Contains(body, "Cache read") {
		t.Error("a price that didn't move got a line")
	}

	// With htmx the answer is the list column, already without the note.
	rec := e.post(e.h.handleDismissPriceChange, "/price-changes/"+opus.String()+"/dismiss",
		url.Values{"back": {"/chats"}}, map[string]string{"id": opus.String()}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss: status %d: %s", rec.Code, rec.Body.String())
	}
	after := rec.Body.String()
	if strings.Contains(after, "Claude Opus price changed") {
		t.Error("the dismissed note is still in the list")
	}
	mustContain(t, after, "Gemini Pro price changed", `id="list"`)
	if n := e.openChanges(t, e.fx.userID); n != 1 {
		t.Errorf("%d notes open on the server, want the one not dismissed", n)
	}

	// Without script it is a form post and a redirect back.
	rec = e.post(e.h.handleDismissPriceChange, "/price-changes/x/dismiss", url.Values{"back": {"/chats"}},
		map[string]string{"id": "not-a-uuid"}, false)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a malformed id: status %d, want 400", rec.Code)
	}
}

func TestPriceNote_AnotherUsersNoteIsNotShownAndCannotBeDismissed(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	otherID, _ := uuid.NewV7()
	other, err := e.q.CreateUser(context.Background(), store.CreateUserParams{ID: otherID, Username: "other-" + otherID.String()[:8], PasswordHash: "x"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	otherProv := makeListProvider(t, e.q, other.ID)
	theirs := e.priceChange(t, other.ID, otherProv, "Their Model")

	if body := e.get(e.h.handleChats, "/chats", nil).Body.String(); strings.Contains(body, "Their Model") {
		t.Error("another user's price change shows on this user's list")
	}
	rec := e.post(e.h.handleDismissPriceChange, "/price-changes/"+theirs.String()+"/dismiss",
		url.Values{"back": {"/chats"}}, map[string]string{"id": theirs.String()}, true)
	if rec.Code != http.StatusNotFound {
		t.Errorf("dismissing another user's note: status %d, want 404", rec.Code)
	}
	if n := e.openChanges(t, other.ID); n != 1 {
		t.Errorf("another user's note was dismissed (%d open)", n)
	}
}

func TestPriceLines(t *testing.T) {
	t.Parallel()
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		name     string
		old, new [4]*float64
		want     []string
	}{
		{"only what moved, in order", [4]*float64{f(3), f(15), f(0.3), f(3.75)}, [4]*float64{f(3), f(12), f(0.3), f(3)},
			[]string{"Output $15 → $12 per 1M tokens", "Cache write $3.75 → $3 per 1M tokens"}},
		{"cents to two places", [4]*float64{f(0.25), f(1.25)}, [4]*float64{f(0.3), f(1.5)},
			[]string{"Input $0.25 → $0.30 per 1M tokens", "Output $1.25 → $1.50 per 1M tokens"}},
		{"a price that appears or goes", [4]*float64{nil, f(15), f(0.3)}, [4]*float64{f(3), f(15), nil},
			[]string{"Input none → $3 per 1M tokens", "Cache read $0.30 → none per 1M tokens"}},
		{"sub-cent prices in full", [4]*float64{f(0.075), f(1)}, [4]*float64{f(0.0375), f(1)},
			[]string{"Input $0.075 → $0.0375 per 1M tokens"}},
		{"nothing moved", [4]*float64{f(3), f(15)}, [4]*float64{f(3), f(15)}, nil},
	} {
		got := priceLines(c.old, c.new)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func makeListProvider(t *testing.T, q *store.Queries, userID uuid.UUID) uuid.UUID {
	t.Helper()
	id, _ := uuid.NewV7()
	if _, err := q.CreateUserModelProvider(context.Background(), store.CreateUserModelProviderParams{
		ID: id, UserID: userID, Type: "anthropic", Label: "theirs", ConfigEncrypted: []byte(`{"api_key":"x"}`),
	}); err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	return id
}
