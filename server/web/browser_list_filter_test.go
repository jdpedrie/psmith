package web

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// Filtering, sorting and searching the list beside an open conversation
// change the list, not what's open.
func TestBrowser_ListFilterKeepsConversationOpen(t *testing.T) {
	e := newBrowserEnv(t)
	e.addConversation(t, "Another one")
	open := `!!document.getElementById('main') && document.getElementById('main').getAttribute('data-conv') === "` + e.convID + `"`

	e.open(t, "/c/"+e.convID)
	e.keys(t, chromedp.Click(`#list .chips a.chip:nth-child(2)`, chromedp.ByQuery))
	waitUntil(t, e, "archived chip keeps the conversation", `new URLSearchParams(location.search).get('f') === 'archived' && `+open, 5*time.Second)

	e.open(t, "/c/"+e.convID)
	// One script, one element: a list refresh between two steps would swap
	// the select out from under the second.
	e.keys(t, chromedp.WaitVisible(`#list select[name="sort"]`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const s = document.querySelector('#list select[name="sort"]'); s.value = 'created'; s.dispatchEvent(new Event('change', {bubbles: true})); return true })()`, nil))
	waitUntil(t, e, "sorting keeps the conversation", `new URLSearchParams(location.search).get('sort') === 'created' && `+open, 5*time.Second)

	e.open(t, "/c/"+e.convID)
	e.keys(t, chromedp.Evaluate(`(document.getElementById('search').value = 'Another', document.querySelector('form.search-wrap').submit(), true)`, nil))
	waitUntil(t, e, "a title search keeps the conversation", `new URLSearchParams(location.search).get('q') === 'Another' && `+open, 5*time.Second)
}
