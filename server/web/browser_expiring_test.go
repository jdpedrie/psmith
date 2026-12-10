package web

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/fakellm"
	expiringblocks "github.com/jdpedrie/psmith/plugins/expiring_blocks"
	"github.com/jdpedrie/psmith/server/store"
)

// Expiring blocks end to end in a real browser: four turns typed into the
// composer, each reply carrying a shown status block and a hidden plan, both
// with after="1", streamed a few characters at a time so tags arrive in
// pieces.
//
// What the page must do: never show a tag or a hidden word, while the reply
// streams or after, and keep every shown block readable for good. What the
// provider must get: each block back while it is live, and not once two
// later replies exist.
func TestBrowser_ExpiringBlocksEndToEnd(t *testing.T) {
	e := newBrowserEnv(t)
	ctx := context.Background()
	conv, err := e.q.GetConversationByID(ctx, uuid.MustParse(e.convID))
	if err != nil {
		t.Fatalf("GetConversationByID: %v", err)
	}
	if _, err := e.q.InsertProfilePlugin(ctx, store.InsertProfilePluginParams{
		ProfileID: conv.ProfileID, Ordinal: 0, PluginName: expiringblocks.Name,
	}); err != nil {
		t.Fatalf("InsertProfilePlugin: %v", err)
	}
	// An unpriced model strips a block the moment it expires. A priced one
	// on a warm cache waits, and four turns would show nothing.
	models, err := e.q.ListUserModelsByProvider(ctx, uuid.MustParse(e.providerID))
	if err != nil || len(models) == 0 {
		t.Fatalf("ListUserModelsByProvider: %v (%d)", err, len(models))
	}
	if err := e.q.UpdateUserModelPricing(ctx, store.UpdateUserModelPricingParams{
		UserModelProviderID: models[0].UserModelProviderID, ModelID: models[0].ModelID,
	}); err != nil {
		t.Fatalf("unprice: %v", err)
	}

	e.open(t, "/c/"+e.convID)
	leaks := []string{"expires", "SECRET", "after=", "hidden", "<", ">"}
	for k := 1; k <= 4; k++ {
		reply := fmt.Sprintf("<expires after=\"1\">\nStatus %d: marker STATUS%d here.\n</expires>\n\n<expires after=\"1\" hidden>\nSECRET%d plan for the model only.\n</expires>\n\nAnswer %d is DONE%d.", k, k, k, k, k)
		var evs []fakellm.Event
		for i := 0; i < len(reply); i += 5 {
			end := min(i+5, len(reply))
			evs = append(evs, fakellm.Event{Type: fakellm.EventText, Text: reply[i:end], Delay: 25 * time.Millisecond})
		}
		e.fake.Enqueue(fakellm.Script{Events: evs, Usage: &fakellm.Usage{InputTokens: 10, OutputTokens: 10}})
		if err := chromedp.Run(e.ctx,
			chromedp.WaitVisible(`#composer-text`, chromedp.ByID),
			chromedp.SendKeys(`#composer-text`, fmt.Sprintf("question QUESTION%d", k), chromedp.ByID),
			chromedp.KeyEvent("\r"),
		); err != nil {
			t.Fatalf("send %d: %v", k, err)
		}
		// Every look at the transcript while the reply arrives.
		done := fmt.Sprintf(`!document.querySelector('article.reply.live') && document.querySelector('#messages').innerText.includes('DONE%d')`, k)
		looks := 0
		sawPartial := false
		deadline := time.Now().Add(30 * time.Second)
		for {
			text := eval[string](t, e, `Array.from(document.querySelectorAll('#messages article.reply')).map(a => a.innerText).join('\n')`)
			looks++
			for _, leak := range leaks {
				if strings.Contains(text, leak) {
					t.Fatalf("turn %d, look %d: the transcript shows %q:\n%s", k, looks, leak, text)
				}
			}
			if strings.Contains(text, fmt.Sprintf("Status %d", k)) && !strings.Contains(text, fmt.Sprintf("DONE%d", k)) {
				sawPartial = true
			}
			if eval[bool](t, e, done) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("turn %d never settled: %s", k, e.convDump(t))
			}
			time.Sleep(30 * time.Millisecond)
		}
		if !sawPartial {
			t.Errorf("turn %d: no look caught the reply mid-stream (%d looks); the streaming frames went unchecked", k, looks)
		}
		time.Sleep(400 * time.Millisecond)
	}

	check := func(when string) {
		t.Helper()
		text := eval[string](t, e, `document.querySelector('#messages').innerText`)
		for k := 1; k <= 4; k++ {
			for _, want := range []string{fmt.Sprintf("Status %d: marker STATUS%d here.", k, k), fmt.Sprintf("Answer %d is DONE%d.", k, k)} {
				if !strings.Contains(text, want) {
					t.Errorf("%s: the transcript lost %q", when, want)
				}
			}
		}
		for _, leak := range []string{"expires", "SECRET", "after="} {
			if strings.Contains(text, leak) {
				t.Errorf("%s: the transcript shows %q", when, leak)
			}
		}
	}
	check("after the fourth turn")
	// A block stripped from the prompt is still the user's to read.
	e.open(t, "/c/"+e.convID)
	check("after a reload")

	// What the provider was sent, by the question each request ends on.
	sent := map[int]string{}
	for _, r := range e.fake.Requests() {
		body := string(r.Body)
		for k := 4; k >= 1; k-- {
			if strings.Contains(body, fmt.Sprintf("QUESTION%d", k)) {
				sent[k] = body
				break
			}
		}
	}
	if len(sent) != 4 {
		t.Fatalf("found the requests for turns %v, want all four (%d requests in all)", keysOf(sent), len(e.fake.Requests()))
	}
	// Turn 3 is sent with replies 1 and 2 behind it: reply 1 has one later
	// reply and is still live. Turn 4 has replies 1 to 3: reply 1 has two
	// later replies and is expired; reply 2 has one and is live.
	for _, c := range []struct {
		turn    int
		has     []string
		hasnt   []string
		because string
	}{
		{2, []string{"STATUS1", "SECRET1"}, nil, "a block is sent back while it is live, hidden ones included"},
		{3, []string{"STATUS1", "SECRET1", "STATUS2", "SECRET2", "DONE1"}, nil, "after=\"1\" keeps a block through one later reply"},
		{4, []string{"STATUS2", "SECRET2", "STATUS3", "SECRET3", "DONE1", "DONE2", "DONE3"}, []string{"STATUS1", "SECRET1"}, "two later replies expire it; the rest of the reply stays"},
	} {
		for _, want := range c.has {
			if !strings.Contains(sent[c.turn], want) {
				t.Errorf("the request for turn %d lacks %s (%s)", c.turn, want, c.because)
			}
		}
		for _, gone := range c.hasnt {
			if strings.Contains(sent[c.turn], gone) {
				t.Errorf("the request for turn %d still carries %s (%s)", c.turn, gone, c.because)
			}
		}
	}
}

func keysOf(m map[int]string) []int {
	var out []int
	for k := 1; k <= 4; k++ {
		if _, ok := m[k]; ok {
			out = append(out, k)
		}
	}
	return out
}
