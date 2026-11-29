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
	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/store"
)

// Browser tests for the cost warning and the context meter: the label that
// appears by itself when the cache runs out, its phone form, the refresh
// after a transcript change, General's Cost warning group and the model
// page's override.

// costPrice prices the fixture model at $5 input, $0.50 cache read and $6.25
// cache write per million.
func (e *browserEnv) costPrice(t *testing.T) {
	t.Helper()
	in, out, read, write := 5.0, 25.0, 0.5, 6.25
	if _, err := e.q.UpsertUserModel(context.Background(), store.UpsertUserModelParams{
		UserModelProviderID: uuid.MustParse(e.providerID), ModelID: "claude-fake", DisplayName: "Claude Fake",
		InputPricePerMillion: &in, OutputPricePerMillion: &out, CacheReadPerMillion: &read, CacheWritePerMillion: &write,
		MetadataSource: "manual", MetadataSnapshotAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUserModel: %v", err)
	}
}

// costTurn stores a question and a reply whose request was 150,000 tokens,
// 140,000 of them read from the cache, sent `age` ago. The next message is
// 151,000 tokens: $0.08 while the cache lives, $0.94 once it is gone.
func (e *browserEnv) costTurn(t *testing.T, age time.Duration) {
	t.Helper()
	ctx := context.Background()
	ctxID := e.inspActiveContext(t)
	var parent *uuid.UUID
	if leaf, err := e.q.GetContextLeafMessage(ctx, ctxID); err == nil {
		parent = &leaf.ID
	}
	uid, _ := uuid.NewV7()
	if _, err := e.q.CreateMessage(ctx, store.CreateMessageParams{ID: uid, ContextID: ctxID, ParentID: parent, Role: "user", Content: "A long question"}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	aid, _ := uuid.NewV7()
	pid, model := uuid.MustParse(e.providerID), "claude-fake"
	i32 := func(v int32) *int32 { return &v }
	if _, err := e.q.CreateAssistantMessageWithUsage(ctx, store.CreateAssistantMessageWithUsageParams{
		ID: aid, ContextID: ctxID, ParentID: &uid, Role: "assistant", Content: "A long answer",
		ProviderID: &pid, ModelID: &model,
		InputTokens: i32(2_000), OutputTokens: i32(1_000), CacheReadTokens: i32(140_000), CacheWriteTokens: i32(8_000),
	}); err != nil {
		t.Fatalf("CreateAssistantMessageWithUsage: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE messages SET created_at = NOW() - $2::interval WHERE id IN ($1, $3)`, aid, age.String(), uid); err != nil {
		t.Fatalf("age the turn: %v", err)
	}
	if _, err := e.q.UpdateContextCurrentLeaf(ctx, store.UpdateContextCurrentLeafParams{ID: ctxID, CurrentLeafMessageID: &aid}); err != nil {
		t.Fatalf("UpdateContextCurrentLeaf: %v", err)
	}
}

func (e *browserEnv) costPrefs(t *testing.T, username string) *psmithv1.UserPreferences {
	t.Helper()
	u, err := e.q.GetUserByUsername(context.Background(), username)
	if err != nil {
		t.Fatalf("GetUserByUsername: %v", err)
	}
	row, err := e.q.GetUserPreferences(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("GetUserPreferences: %v", err)
	}
	p := &psmithv1.UserPreferences{ContextWarningTokens: row.ContextWarningTokens, CostWarningSharePercent: row.CostWarningSharePercent, CostWarningFixedUsd: row.CostWarningFixedUsd,
		CostWarningMode: psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE}
	if row.CostWarningMode == "fixed" {
		p.CostWarningMode = psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED
	}
	return p
}

// costLabelState reads the label as a person sees it: which form is drawn,
// its text, and the composer's geometry.
const costLabelState = `(() => {
	const el = document.getElementById('cost-label');
	if (!el) return 'none';
	const vis = x => !!x && x.getClientRects().length > 0;
	const full = el.querySelector('.cl-full'), short = el.querySelector('.cl-short');
	const shown = vis(full) ? full : vis(short) ? short : null;
	const bar = document.querySelector('.composer-bar').getBoundingClientRect();
	return [shown ? (shown === full ? 'full' : 'short') : 'hidden', shown ? shown.textContent : '', shown ? shown.title : '',
		shown ? (shown.getAttribute('aria-label') || '') : '', Math.round(document.getElementById('composer').getBoundingClientRect().height),
		Math.round(bar.height), el.hasAttribute('data-expires')].join('|');
})()`

// With the page left idle, the label appears at the moment the cache
// lifetime runs out: no reload, no request, one timer.
func TestBrowser_CostLabelAppearsAtExpiry(t *testing.T) {
	e := newBrowserEnv(t)
	e.costPrice(t)
	// Sent 4m52s ago on a 5-minute cache: 8 seconds left when the page loads.
	e.costTurn(t, 5*time.Minute-8*time.Second)
	e.open(t, "/c/"+e.convID)
	waitUntil(t, e, "composer", `!!document.getElementById('composer-text') && !!document.getElementById('cost-label')`, 5*time.Second)
	eval[bool](t, e, `(() => { window.__sameDocument = true; window.__resources = performance.getEntriesByType('resource').length; return true; })()`)

	before := strings.Split(eval[string](t, e, costLabelState), "|")
	if before[0] != "hidden" || before[6] != "true" {
		t.Fatalf("a warm cache under the level should show nothing and hold an expiry: %v", before)
	}
	left := eval[float64](t, e, `parseInt(document.getElementById('cost-label').getAttribute('data-expires'), 10) - Date.now()`)
	if left < 500 || left > 8500 {
		t.Fatalf("the expiry is %.0f ms away; the fixture meant about 8 seconds", left)
	}
	hintBefore := eval[float64](t, e, `document.querySelector('.composer-bar .hint').getBoundingClientRect().width`)

	waitUntil(t, e, "the label appeared by itself", `document.getElementById('cost-label').getClientRects().length > 0`, 15*time.Second)
	e.inspShot(t, "expired")
	after := strings.Split(eval[string](t, e, costLabelState), "|")
	want := []string{"full", "Cache expired · about $0.94", "151,000 input tokens at $6.25 per million (cache write). Warning level $0.50.", ""}
	for i, w := range want {
		if after[i] != w {
			t.Errorf("label field %d = %q, want %q (%v)", i, after[i], w, after)
		}
	}
	if after[4] != before[4] || after[5] != before[5] {
		t.Errorf("the composer changed height: %s/%s before, %s/%s after", before[4], before[5], after[4], after[5])
	}
	if after[6] != "false" {
		t.Error("the label still holds an expiry after flipping")
	}
	if !eval[bool](t, e, `window.__sameDocument === true`) {
		t.Error("the page reloaded to show the label")
	}
	if n := eval[float64](t, e, `performance.getEntriesByType('resource').filter(r => /partials\/cost/.test(r.name)).length`); n != 0 {
		t.Errorf("the label asked the server %v times; the flip is local", n)
	}
	// The hint is what gave way: it is narrower, and the label sits between
	// it and Send on the same line.
	geo := eval[string](t, e, `(() => {
		const r = s => document.querySelector(s).getBoundingClientRect();
		const hint = r('.composer-bar .hint'), lab = r('#cost-label'), send = r('.composer .csend');
		const cs = getComputedStyle(document.getElementById('cost-label'));
		return [hint.width, hint.right <= lab.left + 0.5, lab.right <= send.left + 0.5, Math.abs((lab.top + lab.bottom) - (send.top + send.bottom)) < 3,
			cs.fontSize, cs.backgroundColor, cs.color === getComputedStyle(document.documentElement).getPropertyValue('--orange').trim() || cs.color].join('|');
	})()`)
	g := strings.Split(geo, "|")
	if g[1] != "true" || g[2] != "true" || g[3] != "true" {
		t.Errorf("the label isn't between the hint and Send on one line: %s", geo)
	}
	var hintAfter float64
	fmt.Sscan(g[0], &hintAfter)
	if !(hintAfter < hintBefore) {
		t.Errorf("the hint didn't shrink: %.0f before, %.0f after", hintBefore, hintAfter)
	}
	if g[4] != "12px" || g[5] != "rgba(0, 0, 0, 0)" {
		t.Errorf("the label should be 12px ink with no fill: size %s, background %s", g[4], g[5])
	}
	// The moment a reply starts streaming the label is gone, before any
	// refresh has had time to empty it.
	live := eval[string](t, e, `(() => {
		const c = document.getElementById('composer'), l = document.getElementById('cost-label');
		c.setAttribute('data-live', '');
		const during = l.getClientRects().length;
		c.removeAttribute('data-live');
		return during + '|' + l.getClientRects().length;
	})()`)
	if live != "0|1" {
		t.Errorf("label boxes while live and after = %s, want 0|1", live)
	}
}

// In a composer too narrow for the hint and the label together, the hint is
// clipped on its one line. It used to be free to wrap, which made the bar and
// the composer taller whenever the label showed.
func TestBrowser_CostLabelNarrowComposer(t *testing.T) {
	e := newBrowserEnv(t)
	e.costPrice(t)
	e.costTurn(t, time.Minute)
	e.keys(t, chromedp.EmulateViewport(800, 800))
	e.open(t, "/c/"+e.convID)
	waitUntil(t, e, "label", `!!document.getElementById('cost-label') && document.getElementById('cost-label').hasAttribute('data-expires')`, 5*time.Second)
	geo := `(() => {
		const r = s => document.querySelector(s).getBoundingClientRect();
		const c = r('#composer'), bar = r('.composer-bar'), hint = r('.composer-bar .hint'), send = r('.composer .csend'), lab = r('#cost-label');
		return [Math.round(c.height), Math.round(bar.height), Math.round(hint.height), send.right <= c.right, lab.width > 0 ? lab.right <= send.left + 0.5 : true, Math.round(hint.width)].join('|');
	})()`
	before := eval[string](t, e, geo)
	eval[bool](t, e, `(() => {
		document.getElementById('cost-label').setAttribute('data-expires', String(Date.now() - 1));
		document.dispatchEvent(new Event('visibilitychange'));
		return true;
	})()`)
	if s := eval[string](t, e, costLabelState); !strings.HasPrefix(s, "full|Cache expired · about $0.94|") {
		t.Fatalf("the label didn't show: %s", s)
	}
	e.inspShot(t, "narrow")
	after := eval[string](t, e, geo)
	b, a := strings.Split(before, "|"), strings.Split(after, "|")
	if a[0] != b[0] || a[1] != b[1] {
		t.Errorf("the composer grew with the label: composer/bar %s/%s before, %s/%s after", b[0], b[1], a[0], a[1])
	}
	if a[3] != "true" || a[4] != "true" {
		t.Errorf("Send or the label left the composer: %s", after)
	}
	var hb, ha, wb, wa int
	fmt.Sscan(b[2], &hb)
	fmt.Sscan(a[2], &ha)
	fmt.Sscan(b[5], &wb)
	fmt.Sscan(a[5], &wa)
	if ha > hb {
		t.Errorf("the hint wrapped: %dpx tall before, %dpx after", hb, ha)
	}
	// The fixture is only a test of clipping if the hint really lost room.
	if full := eval[float64](t, e, `document.querySelector('.composer-bar .hint').scrollWidth`); float64(wa) >= full {
		t.Errorf("the hint still fits (%dpx of %.0f): the viewport is too wide to test clipping", wa, full)
	}
}

// A timer that slipped (a background tab, a sleeping laptop) is caught when
// the page becomes visible again.
func TestBrowser_CostLabelRechecksWhenVisible(t *testing.T) {
	e := newBrowserEnv(t)
	e.costPrice(t)
	e.costTurn(t, time.Minute)
	e.open(t, "/c/"+e.convID)
	waitUntil(t, e, "label", `!!document.getElementById('cost-label') && document.getElementById('cost-label').hasAttribute('data-expires')`, 5*time.Second)
	if s := eval[string](t, e, costLabelState); !strings.HasPrefix(s, "hidden|") {
		t.Fatalf("four minutes of cache left, yet: %s", s)
	}
	// The expiry passes without the timer having fired, then the tab shows.
	eval[bool](t, e, `(() => {
		const el = document.getElementById('cost-label');
		el.setAttribute('data-expires', String(Date.now() - 1000));
		document.dispatchEvent(new Event('visibilitychange'));
		return true;
	})()`)
	if s := eval[string](t, e, costLabelState); !strings.HasPrefix(s, "full|Cache expired · about $0.94|") {
		t.Errorf("after becoming visible past the expiry: %s", s)
	}
}

// At phone width only the amount shows; the sentence is its label and tooltip.
func TestBrowser_CostLabelPhone(t *testing.T) {
	e := newBrowserEnv(t)
	e.costPrice(t)
	e.costTurn(t, 400*time.Second)
	u, _ := e.q.GetUserByUsername(context.Background(), t.Name())
	if _, err := e.q.UpsertUserPreferences(context.Background(), store.UpsertUserPreferencesParams{UserID: u.ID, ContextWarningTokens: 3_200,
		CostWarningMode: "share", CostWarningSharePercent: 10, CostWarningFixedUsd: 0.5}); err != nil {
		t.Fatalf("UpsertUserPreferences: %v", err)
	}
	e.keys(t, chromedp.EmulateViewport(390, 844))
	e.open(t, "/c/"+e.convID)
	waitUntil(t, e, "label", `!!document.getElementById('cost-label')`, 5*time.Second)
	e.inspShot(t, "phone")
	got := strings.Split(eval[string](t, e, costLabelState), "|")
	want := []string{"short", "about $0.94", "Cache expired, about $0.94 to send", "Cache expired, about $0.94 to send"}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("phone label field %d = %q, want %q (%v)", i, got[i], w, got)
		}
	}
	geo := eval[string](t, e, `(() => {
		const r = s => document.querySelector(s).getBoundingClientRect();
		const lab = r('#cost-label'), send = r('.composer .csend'), model = r('.composer .cmodel'), bar = r('.composer-bar');
		const g = document.querySelector('.conv-head .gauge'), gr = g.getBoundingClientRect(), ring = g.querySelector('.ring').getBoundingClientRect();
		return [model.right <= lab.left + 0.5, lab.right <= send.left + 0.5, lab.left >= bar.left && send.right <= 390, Math.round(bar.height),
			document.documentElement.scrollWidth <= 390, g.className.trim(), Math.round(ring.width), gr.right <= 390 && gr.width > 0,
			getComputedStyle(g).backgroundColor, document.querySelector('#cost-label .cl-short').getAttribute('role'),
			(() => {
				const probe = document.createElement('i');
				probe.style.color = 'var(--orange)';
				document.body.appendChild(probe);
				const orange = getComputedStyle(probe).color;
				probe.remove();
				return getComputedStyle(g).color === orange && getComputedStyle(g.querySelector('.ring-fill')).stroke === orange &&
					getComputedStyle(document.getElementById('cost-label')).color === orange;
			})()].join('|');
	})()`)
	g := strings.Split(geo, "|")
	if g[0] != "true" || g[1] != "true" || g[2] != "true" || g[4] != "true" {
		t.Errorf("the phone label doesn't fit between the model and Send: %s", geo)
	}
	// The bar is as tall as its 40px buttons, label or not.
	if g[3] != "40" {
		t.Errorf("the phone composer bar is %spx tall, want 40", g[3])
	}
	// The meter beside it: 3,000 of 3,200 tokens is past 90%, so orange, with
	// the phone's 18px ring and no pill.
	if g[5] != "gauge near" || g[6] != "18" || g[7] != "true" || g[8] != "rgba(0, 0, 0, 0)" || g[9] != "status" {
		t.Errorf("phone meter: class %q, ring %spx, on screen %s, background %s, role %s", g[5], g[6], g[7], g[8], g[9])
	}
	if g[10] != "true" {
		t.Error("the count, the ring's arc and the label should all be the warning orange")
	}
}

// The label follows the transcript without a reload: nothing while a reply
// streams, a fresh forecast when it ends, and again after a delete.
func TestBrowser_CostLabelFollowsTranscript(t *testing.T) {
	e := newBrowserEnv(t)
	e.costPrice(t)
	e.costTurn(t, 400*time.Second)
	e.open(t, "/c/"+e.convID)
	waitUntil(t, e, "cold label", `(document.querySelector('#cost-label .cl-full') || {}).textContent === 'Cache expired · about $0.94'`, 5*time.Second)
	eval[bool](t, e, `(() => { window.__sameDocument = true; return true; })()`)

	// A slow reply: while it streams the label is gone.
	var evs []fakellm.Event
	for _, w := range strings.Fields("One two three four five six seven eight nine ten eleven twelve") {
		evs = append(evs, fakellm.Event{Type: fakellm.EventText, Text: w + " ", Delay: 150 * time.Millisecond})
	}
	e.fake.Enqueue(fakellm.Script{Events: evs, Usage: &fakellm.Usage{InputTokens: 151_000, OutputTokens: 12}})
	e.keys(t, chromedp.SendKeys(`#composer-text`, "Next question", chromedp.ByID), chromedp.KeyEvent("\r"))
	waitUntil(t, e, "streaming", `!!document.querySelector('article.reply.live') && document.getElementById('composer').hasAttribute('data-live')`, 10*time.Second)
	if s := eval[string](t, e, costLabelState); !strings.HasPrefix(s, "hidden|") {
		t.Errorf("a label shows while the reply streams: %s", s)
	}

	// The reply ended moments ago, so the cache is warm: the refreshed label
	// is hidden and holds the new expiry.
	waitUntil(t, e, "reply settled", `!document.querySelector('article.reply.live') && document.querySelector('#messages').innerText.includes('twelve') && !document.getElementById('composer').hasAttribute('data-live')`, 30*time.Second)
	waitUntil(t, e, "label refreshed", `document.getElementById('cost-label').hasAttribute('data-expires')`, 10*time.Second)
	if s := eval[string](t, e, costLabelState); !strings.HasPrefix(s, "hidden|") {
		t.Errorf("after a fresh reply: %s", s)
	}
	if cold := eval[string](t, e, `document.getElementById('cost-label').getAttribute('data-cold-full')`); !strings.HasPrefix(cold, "Cache expired · about $") {
		t.Errorf("the refreshed label carries no cold wording: %q", cold)
	}

	// A refreshed label is timed like a rendered one. The reply ages to 6
	// seconds short of its cache's life, another client's change refreshes
	// the transcript, and the label then appears by itself.
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE messages SET created_at = NOW() - interval '294 seconds' WHERE context_id = $1`, e.inspActiveContext(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE stream_runs SET started_at = NOW() - interval '294 seconds' WHERE conversation_id = $1`, uuid.MustParse(e.convID)); err != nil {
		t.Fatal(err)
	}
	eval[bool](t, e, `(() => { htmx.trigger(document.getElementById('messages-sync'), 'sse:conversation-changed-`+e.convID+`'); return true; })()`)
	waitUntil(t, e, "refreshed with the short expiry", `(() => { const x = parseInt(document.getElementById('cost-label').getAttribute('data-expires') || '0', 10) - Date.now(); return x > 0 && x < 7000; })()`, 5*time.Second)
	if s := eval[string](t, e, costLabelState); !strings.HasPrefix(s, "hidden|") {
		t.Errorf("six seconds before expiry: %s", s)
	}
	waitUntil(t, e, "the refreshed label flipped by itself", `document.getElementById('cost-label').getClientRects().length > 0 && document.querySelector('#cost-label .cl-full').textContent.indexOf('Cache expired · about $') === 0`, 15*time.Second)

	// Deleting a message breaks the cached prefix; the label comes back
	// with nothing to blame. The account event would refresh it too, so
	// event-driven refreshes are held off here: the delete's own response
	// has to be enough when the event stream is down.
	eval[bool](t, e, `(() => { window.psmithHoldTranscript = () => true; return true; })()`)
	reply := e.convRowID(t, "twelve")
	e.convAct(t, reply, `a[aria-label="Delete"]`)
	waitUntil(t, e, "delete strip", `!!document.querySelector('form.del-confirm#m-`+reply+`')`, 5*time.Second)
	eval[bool](t, e, `(() => { document.querySelector('form.del-confirm#m-`+reply+` button.btn-destructive').click(); return true; })()`)
	waitUntil(t, e, "label after delete", `(document.querySelector('#cost-label .cl-full') || {}).textContent.indexOf('About $') === 0 && document.getElementById('cost-label').getClientRects().length > 0`, 10*time.Second)
	if s := eval[string](t, e, costLabelState); !strings.Contains(s, " to send|") || strings.Contains(s, "|true") {
		t.Errorf("after a delete: %s", s)
	}
	if !eval[bool](t, e, `window.__sameDocument === true`) {
		t.Error("the page reloaded along the way")
	}
}

// General's Cost warning: the mode buttons switch and save, the value field
// saves as it changes, and a refused value comes back marked.
func TestBrowserSeta_CostWarningModeAndValue(t *testing.T) {
	e, _ := newSetaBrowser(t)
	e.open(t, "/settings/general")
	state := `(() => {
		const on = document.querySelector('[role=radiogroup][aria-labelledby=costby] [aria-checked=true]');
		const v = document.getElementById('costv');
		return [on ? on.textContent.trim() : '', document.querySelector('label[for=costv]').textContent, v.value, v.getAttribute('aria-invalid') !== null,
			(document.querySelector('#cost ~ p[role=alert]') || {textContent: ''}).textContent].join('|');
	})()`
	if got := eval[string](t, e, state); got != "Share of input price|Share|10%|false|" {
		t.Fatalf("a new account's cost warning: %s", got)
	}
	e.setaShot(t, "share")

	// Fixed amount: one click switches the mode and shows that mode's value.
	e.setaClick(t, `[role=radiogroup][aria-labelledby=costby] button[value=fixed]`)
	waitUntil(t, e, "fixed mode", `document.readyState === 'complete' && !!document.getElementById('costv') && document.querySelector('label[for=costv]').textContent === 'Amount'`, 8*time.Second)
	if got := eval[string](t, e, state); got != "Fixed amount|Amount|$0.50|false|" {
		t.Errorf("after choosing Fixed amount: %s", got)
	}
	if p := e.costPrefs(t, t.Name()); p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED || p.GetCostWarningFixedUsd() != 0.5 {
		t.Errorf("stored after the switch: %v", p)
	}
	e.setaShot(t, "fixed")

	// A new amount saves when the field is left, with no button to press.
	e.setaType(t, "#costv", "$1.25")
	e.keys(t, chromedp.KeyEvent("\t"))
	waitUntil(t, e, "amount saved", fmt.Sprintf(`document.readyState === 'complete' && !!document.getElementById('costv') && document.getElementById('costv').value === %q && !document.getElementById('costv').matches(':focus')`, "$1.25"), 8*time.Second)
	end := time.Now().Add(5 * time.Second)
	for e.costPrefs(t, t.Name()).GetCostWarningFixedUsd() != 1.25 {
		if time.Now().After(end) {
			t.Fatalf("the amount never saved: %v", e.costPrefs(t, t.Name()))
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Enter saves the value too, and not the first mode button's mode.
	e.setaType(t, "#costv", "2")
	e.keys(t, chromedp.KeyEvent("\r"))
	end = time.Now().Add(5 * time.Second)
	for e.costPrefs(t, t.Name()).GetCostWarningFixedUsd() != 2 {
		if time.Now().After(end) {
			t.Fatalf("Enter didn't save the amount: %v", e.costPrefs(t, t.Name()))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if p := e.costPrefs(t, t.Name()); p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED {
		t.Errorf("Enter in the amount field switched the mode: %v", p)
	}
	waitUntil(t, e, "page settled", `document.readyState === 'complete' && !!document.getElementById('costv') && document.getElementById('costv').value === '$2.00'`, 8*time.Second)

	// A refused amount comes back as typed, marked, with the reason, and
	// the stored amount stays.
	e.setaType(t, "#costv", "0")
	e.keys(t, chromedp.KeyEvent("\t"))
	waitUntil(t, e, "refused", `document.readyState === 'complete' && !!document.querySelector('#cost ~ p[role=alert]')`, 8*time.Second)
	if got := eval[string](t, e, state); got != "Fixed amount|Amount|0|true|The amount must be more than $0" {
		t.Errorf("after a refused amount: %s", got)
	}
	if p := e.costPrefs(t, t.Name()); p.GetCostWarningFixedUsd() != 2 {
		t.Errorf("a refused amount was stored: %v", p)
	}

	// Back to a share; its 10% was kept.
	e.open(t, "/settings/general")
	e.setaClick(t, `[role=radiogroup][aria-labelledby=costby] button[value=share]`)
	waitUntil(t, e, "share mode", `document.readyState === 'complete' && !!document.getElementById('costv') && document.querySelector('label[for=costv]').textContent === 'Share'`, 8*time.Second)
	if got := eval[string](t, e, state); got != "Share of input price|Share|10%|false|" {
		t.Errorf("back on a share: %s", got)
	}
	if p := e.costPrefs(t, t.Name()); p.GetCostWarningMode() != psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE || p.GetCostWarningFixedUsd() != 2 {
		t.Errorf("stored after switching back: %v", p)
	}
}

// The model page's override: Custom shows the amount field and counts as
// one change, Save stores it, Use global clears it, Revert undoes a choice.
func TestBrowserSeta_ModelCostWarningRoundTrip(t *testing.T) {
	e, _ := newSetaBrowser(t)
	pid := uuid.MustParse(e.providerID)
	stored := func() *float64 {
		row, err := e.q.GetUserModel(context.Background(), store.GetUserModelParams{UserModelProviderID: pid, ModelID: "claude-fake"})
		if err != nil {
			t.Fatalf("GetUserModel: %v", err)
		}
		return row.CostWarningUsd
	}
	page := "/settings/providers/" + e.providerID + "/models/claude-fake"
	e.open(t, page)
	// The fixture model costs $3 per million input: 10% is $0.30.
	state := `(() => {
		const vis = x => !!x && x.getClientRects().length > 0;
		const row = document.querySelector('.cwrow'), bar = document.querySelector('[data-savebar]');
		const hint = [...row.querySelectorAll('.changed')].filter(vis).map(x => x.textContent).join('+');
		return [row.querySelector('input[name=cost_warning]:checked').value, vis(row.querySelector('.cw-global')), vis(row.querySelector('.cw-custom')),
			(row.querySelector('.cw-fig') || {textContent: ''}).textContent, document.getElementById('mcwv').value, hint,
			bar.hidden ? 'clean' : bar.querySelector('[data-dirty-count]').textContent].join('|');
	})()`
	if got := eval[string](t, e, state); got != "global|true|false|$0.30|||clean" {
		t.Fatalf("a model with no override: %s", got)
	}
	if got := inspText(t, e, ".cwrow .cw-global .hint"); got != "10% of input price, set in General" {
		t.Errorf("source = %q", got)
	}
	if href := eval[string](t, e, `document.querySelector('.cwrow .cw-global a').getAttribute('href')`); href != "/settings/general" {
		t.Errorf("General links to %q", href)
	}

	// Custom: the field takes the figure's place, and the pair is one change.
	e.setaClick(t, `.cwrow label:has(input[value=custom])`)
	if got := eval[string](t, e, state); got != "custom|false|true|$0.30||Changed from Use global ($0.30)|1 unsaved change" {
		t.Errorf("after choosing Custom: %s", got)
	}
	e.setaType(t, "#mcwv", "0.05")
	if got := eval[string](t, e, state); got != "custom|false|true|$0.30|0.05|Changed from Use global ($0.30)|1 unsaved change" {
		t.Errorf("after typing an amount: %s", got)
	}
	if !eval[bool](t, e, `document.getElementById('mcwv').classList.contains('is-changed')`) {
		t.Error("the changed amount has no ring")
	}
	e.setaShot(t, "custom")

	// Revert puts it back.
	e.setaClick(t, `[data-savebar] button[type=reset]`)
	waitUntil(t, e, "reverted", `document.querySelector('[data-savebar]').hidden`, 3*time.Second)
	if got := eval[string](t, e, state); got != "global|true|false|$0.30|||clean" {
		t.Errorf("after Revert: %s", got)
	}

	// Save stores the override.
	e.setaClick(t, `.cwrow label:has(input[value=custom])`)
	e.setaType(t, "#mcwv", "$0.05")
	e.setaClick(t, `[data-savebar] button[type=submit]`)
	waitUntil(t, e, "saved", `document.readyState === 'complete' && !!document.querySelector('.cwrow') && document.querySelector('.cwrow input[name=cost_warning]:checked').value === 'custom' && document.querySelector('[data-savebar]').hidden`, 8*time.Second)
	if got := stored(); got == nil || *got != 0.05 {
		t.Fatalf("stored override = %v, want 0.05", got)
	}
	if got := eval[string](t, e, state); got != "custom|false|true|$0.30|$0.05||clean" {
		t.Errorf("after saving the override: %s", got)
	}

	// The conversation's inspector reads it, with links to both places.
	e.open(t, "/c/"+e.convID+"?tab=settings")
	waitUntil(t, e, "inspector row", `!!document.querySelector('.set-cost')`, 5*time.Second)
	if got := inspText(t, e, ".set-cost-val"); got != "$0.05 · set for this model" {
		t.Errorf("inspector row = %q", got)
	}
	links := eval[string](t, e, `[...document.querySelectorAll('.set-cost-links a')].map(a => a.textContent.trim() + '=' + a.getAttribute('href')).join(' ')`)
	if links != "Model settings="+page+" General settings=/settings/general" {
		t.Errorf("inspector links = %q", links)
	}
	e.inspClick(t, `.set-cost-links a`)
	inspWaitPath(t, e, page)

	// Use global clears it.
	e.setaClick(t, `.cwrow label:has(input[value=global])`)
	if got := eval[string](t, e, state); got != "global|true|false|$0.30|$0.05|Changed from $0.05|1 unsaved change" {
		t.Errorf("after choosing Use global: %s", got)
	}
	e.setaClick(t, `[data-savebar] button[type=submit]`)
	waitUntil(t, e, "cleared", `document.readyState === 'complete' && !!document.querySelector('.cwrow') && document.querySelector('.cwrow input[name=cost_warning]:checked').value === 'global' && document.querySelector('[data-savebar]').hidden`, 8*time.Second)
	if got := stored(); got != nil {
		t.Errorf("stored override after Use global = %v, want none", *got)
	}
	if got := eval[string](t, e, state); got != "global|true|false|$0.30|||clean" {
		t.Errorf("after clearing: %s", got)
	}
}
