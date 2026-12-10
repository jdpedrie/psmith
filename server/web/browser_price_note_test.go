package web

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/store"
)

// The price-change note in a real browser: it sits in the list column beside
// an open conversation, and a click on its dismiss button takes it away in
// place, on the server too, without leaving the conversation.
func TestBrowser_PriceNoteDismissesInPlace(t *testing.T) {
	e := newBrowserEnv(t)
	ctx := context.Background()
	conv, err := e.q.GetConversationByID(ctx, uuid.MustParse(e.convID))
	if err != nil {
		t.Fatalf("GetConversationByID: %v", err)
	}
	f := func(v float64) *float64 { return &v }
	id, _ := uuid.NewV7()
	if _, err := e.q.InsertModelPriceChange(ctx, store.InsertModelPriceChangeParams{
		ID: id, UserID: conv.UserID, UserModelProviderID: uuid.MustParse(e.providerID), ModelID: "claude-opus", DisplayName: "Claude Opus",
		OldInputPerMillion: f(15), OldOutputPerMillion: f(75), NewInputPerMillion: f(12), NewOutputPerMillion: f(60),
	}); err != nil {
		t.Fatalf("InsertModelPriceChange: %v", err)
	}

	e.open(t, "/c/"+e.convID)
	waitUntil(t, e, "the note never showed", `!!document.querySelector('#list .price-note') && document.querySelector('#list .price-note').innerText.includes('Claude Opus price changed')`, 5*time.Second)
	text := eval[string](t, e, `document.querySelector('#list .price-note').innerText`)
	for _, want := range []string{"Input $15 → $12 per 1M tokens", "Output $75 → $60 per 1M tokens"} {
		if !containsLine(text, want) {
			t.Errorf("the note doesn't say %q: %q", want, text)
		}
	}
	var shot []byte
	if err := chromedp.Run(e.ctx, chromedp.CaptureScreenshot(&shot)); err == nil {
		_ = os.WriteFile(filepath.Join(e.out, "price-note.png"), shot, 0o644)
	}

	e.keys(t, chromedp.Click(`#list .price-note button[aria-label="Dismiss price change for Claude Opus"]`, chromedp.ByQuery))
	waitUntil(t, e, "the note stayed after its dismiss button was clicked", `!document.querySelector('#list .price-note')`, 5*time.Second)
	if got := eval[string](t, e, `location.pathname`); got != "/c/"+e.convID {
		t.Errorf("dismissing left the conversation: now at %s", got)
	}
	open, err := e.q.ListOpenModelPriceChanges(ctx, conv.UserID)
	if err != nil || len(open) != 0 {
		t.Errorf("the note is still open on the server: %d (%v)", len(open), err)
	}
	// And it stays gone after a reload.
	e.open(t, "/c/"+e.convID)
	if eval[bool](t, e, `!!document.querySelector('#list .price-note')`) {
		t.Error("the note came back on reload")
	}
}

func containsLine(text, want string) bool {
	for _, line := range splitLines(text) {
		if line == want {
			return true
		}
	}
	return false
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}
