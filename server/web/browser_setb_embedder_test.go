package web

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
)

func (e *setbBrowser) setbEmbedder(t *testing.T) *psmithv1.EmbedderConfig {
	t.Helper()
	resp, err := e.emb.GetEmbedderConfig(e.uctx, connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
	if err != nil {
		t.Fatalf("GetEmbedderConfig: %v", err)
	}
	return resp.Msg.GetConfig()
}

// setbStoredCard reads the card standing in the Delete stored embeddings
// slot: its classes, its text, and the page's query.
func (e *setbBrowser) setbStoredCard(t *testing.T) (class, text, query string) {
	t.Helper()
	got := eval[string](t, e.browserEnv, `(() => { const c = document.getElementById('sb-stored'); return c.className + '|' + c.innerText.replace(/\s+/g, ' ') + '|' + location.search })()`)
	parts := strings.SplitN(got, "|", 3)
	return parts[0], parts[1], parts[2]
}

// setbDeleteStored opens the question and confirms it, leaving the page on
// the what-next card.
func (e *setbBrowser) setbDeleteStored(t *testing.T) {
	t.Helper()
	e.setbClick(t, `#sb-stored a.btn.danger`)
	waitUntil(t, e.browserEnv, "the question", `!!document.querySelector('#sb-stored.sb-danger button.destructive')`, 5*time.Second)
	e.setbClick(t, `#sb-stored button.destructive`)
	waitUntil(t, e.browserEnv, "what next", `location.search.startsWith('?cleared=') && document.readyState === 'complete' && (document.getElementById('sb-stored')||{innerText:''}).innerText.includes('What next?')`, 10*time.Second)
}

// Delete stored embeddings asks in the row's place, Cancel puts the row
// back with nothing deleted, and confirming clears the vectors and asks
// what next. Re-embed puts the page back as it was, still on.
func TestBrowser_SetbEmbedderDeleteStoredThenReembed(t *testing.T) {
	e := newSetbBrowser(t)
	saveTestEmbedder(t, e.uctx, e.emb, true)
	seedStoredEmbeddings(t, e.q, e.uid, 3)
	e.open(t, "/settings/embedder")

	if got := eval[string](t, e.browserEnv, `[...document.querySelectorAll('.grow')].find(r => r.innerText.startsWith('Stored')).querySelector('.sb-count').innerText`); got != "3" {
		t.Fatalf("Stored reads %q, want 3", got)
	}
	if got := eval[string](t, e.browserEnv, `(() => { const s = document.querySelector('[aria-labelledby=emremove]'); const k = s.querySelector('.sb-stack'); return s.querySelector('h3').innerText + '|' + [...k.children].map(c => c.id).join(',') + '|' + getComputedStyle(k).rowGap })()`); got != "Danger zone|sb-stored,sb-remove|10px" {
		t.Errorf("danger zone = %q, want the two cards stacked 10px apart", got)
	}
	e.setbShot(t, "1-stored")

	e.setbClick(t, `#sb-stored a.btn.danger`)
	waitUntil(t, e.browserEnv, "the question", `!!document.querySelector('#sb-stored.sb-danger button.destructive')`, 5*time.Second)
	class, text, query := e.setbStoredCard(t)
	if !strings.Contains(text, "Delete 3 stored embeddings?") || !strings.Contains(text, "Memory search finds nothing until messages are embedded again.") || query != "" {
		t.Fatalf("open card: class %q text %q query %q", class, text, query)
	}
	if eval[bool](t, e.browserEnv, `!!document.querySelector('dialog[open], [role=dialog]')`) {
		t.Error("the question opened a dialog; settings confirm in place")
	}
	if eval[bool](t, e.browserEnv, `document.getElementById('sb-remove').classList.contains('sb-danger')`) {
		t.Error("opening Delete opened Remove")
	}
	e.setbShot(t, "2-confirm")

	e.setbClick(t, `#sb-stored a.btn.sb-n`)
	waitUntil(t, e.browserEnv, "the row back", `!document.querySelector('#sb-stored.sb-danger') && !!document.querySelector('#sb-stored a.btn.danger')`, 5*time.Second)
	if got := storedCount(t, e.q, e.uid); got != 3 {
		t.Fatalf("Cancel left %d vectors, want 3", got)
	}

	e.setbDeleteStored(t)
	if got := storedCount(t, e.q, e.uid); got != 0 {
		t.Fatalf("%d vectors left after Delete", got)
	}
	class, text, query = e.setbStoredCard(t)
	want := "Embeddings deleted. What next? Re-embedding sends all 3 messages through nomic-embed-text again, oldest first. Turning it off keeps this configuration and stops embedding. Turn embedding off Re-embed"
	if text != want || strings.Contains(class, "sb-danger") || query != "?cleared=3" {
		t.Fatalf("what-next card: class %q query %q text\n %q\nwant\n %q", class, query, text, want)
	}
	if got := eval[string](t, e.browserEnv, `(() => { const g = n => getComputedStyle(document.querySelector(n)).backgroundColor; return (g('#sb-stored') === g('#sb-remove')) + ' ' + (g('#sb-stored a.btn.primary') === g('[role=switch][aria-checked=true]')) })()`); got != "true true" {
		t.Errorf("card neutral like Remove's, Re-embed in the accent = %q, want \"true true\"", got)
	}
	if got := eval[string](t, e.browserEnv, `[...document.querySelectorAll('.grow')].find(r => r.innerText.startsWith('Stored')).querySelector('.sb-count').innerText`); got != "0" {
		t.Errorf("Stored reads %q after the delete, want 0", got)
	}
	eval[bool](t, e.browserEnv, `(() => { document.getElementById('sb-remove').scrollIntoView(); return true })()`)
	e.setbShot(t, "3-what-next")

	e.setbReload(t)
	if _, text, _ = e.setbStoredCard(t); !strings.Contains(text, "What next?") {
		t.Errorf("a reload lost the question: %q", text)
	}

	e.setbClick(t, `#sb-stored a.btn.primary`)
	waitUntil(t, e.browserEnv, "the Delete card back", `document.getElementById('sb-stored').innerText.includes('Delete stored embeddings') && location.search === ''`, 5*time.Second)
	if got := eval[string](t, e.browserEnv, `document.querySelector('#sb-stored a.btn.danger').getAttribute('aria-disabled')`); got != "true" {
		t.Errorf("with nothing stored, Delete aria-disabled = %q, want true", got)
	}
	if c := e.setbEmbedder(t); !c.GetEnabled() || c.GetModel() != testEmbedModel {
		t.Errorf("Re-embed changed the config: %+v", c)
	}
	e.setbReload(t)
	if _, text, _ = e.setbStoredCard(t); strings.Contains(text, "What next?") || eval[string](t, e.browserEnv, `document.querySelector('[role=switch][aria-labelledby=emon]').getAttribute('aria-checked')`) != "true" {
		t.Errorf("after Re-embed and a reload: card %q, and the switch should be on", text)
	}
}

// Turn embedding off saves the embedder off and nothing else, and it is
// still off after a reload.
func TestBrowser_SetbEmbedderDeleteStoredThenTurnOff(t *testing.T) {
	e := newSetbBrowser(t)
	saveTestEmbedder(t, e.uctx, e.emb, true)
	seedStoredEmbeddings(t, e.q, e.uid, 1)
	e.open(t, "/settings/embedder")
	e.setbDeleteStored(t)
	if _, text, _ := e.setbStoredCard(t); !strings.Contains(text, "Re-embedding sends the 1 message through nomic-embed-text again") {
		t.Errorf("one message should read singular: %q", text)
	}
	if got := storedCount(t, e.q, e.uid); got != 0 {
		t.Fatalf("%d vectors left after Delete", got)
	}

	e.setbClick(t, `#sb-stored button[formaction="/settings/embedder/stored/off"]`)
	waitUntil(t, e.browserEnv, "the normal page, off", `location.pathname === '/settings/embedder' && location.search === '' && document.readyState === 'complete' && document.getElementById('sb-stored').innerText.includes('Delete stored embeddings') && document.querySelector('[role=switch][aria-labelledby=emon]').getAttribute('aria-checked') === 'false'`, 10*time.Second)
	c := e.setbEmbedder(t)
	if c.GetEnabled() {
		t.Fatal("the embedder is still on in the database")
	}
	if c.GetModel() != testEmbedModel || c.GetBaseUrl() != testEmbedURL || c.GetDimensions() != testEmbedDims || !c.GetApiKeySet() {
		t.Errorf("turning off changed the saved config: %+v", c)
	}
	if !strings.Contains(e.setbText(t), "Worker idle") {
		t.Error("the worker should read idle")
	}
	e.setbShot(t, "off")

	e.setbReload(t)
	if got := eval[string](t, e.browserEnv, `document.querySelector('[role=switch][aria-labelledby=emon]').getAttribute('aria-checked') + ' ' + document.querySelector('input[name=enabled]').value + ' ' + document.querySelector('[data-savebar]').hidden`); got != "false false true" {
		t.Errorf("after a reload: switch, field, bar hidden = %q, want \"false false true\"", got)
	}
}

// With nothing stored, Delete is disabled and pressing it asks nothing.
func TestBrowser_SetbEmbedderDeleteStoredDisabledAtZero(t *testing.T) {
	e := newSetbBrowser(t)
	saveTestEmbedder(t, e.uctx, e.emb, true)
	e.open(t, "/settings/embedder")
	e.setbClick(t, `#sb-stored a.btn.danger`)
	time.Sleep(400 * time.Millisecond)
	class, text, query := e.setbStoredCard(t)
	if strings.Contains(class, "sb-danger") || strings.Contains(text, "?") || query != "" || eval[string](t, e.browserEnv, `location.pathname`) != "/settings/embedder" {
		t.Errorf("a disabled Delete did something: class %q text %q query %q", class, text, query)
	}
	if got := eval[string](t, e.browserEnv, `(() => { const a = document.querySelector('#sb-stored a.btn.danger'), r = document.querySelector('#sb-remove a.btn.danger'); return a.getAttribute('aria-disabled') + ' ' + (getComputedStyle(a).color !== getComputedStyle(r).color) })()`); got != "true true" {
		t.Errorf("aria-disabled, dimmed = %q, want \"true true\"", got)
	}
}
