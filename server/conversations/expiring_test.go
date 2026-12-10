package conversations

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/fakellm"
	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	expiringblocks "github.com/jdpedrie/psmith/plugins/expiring_blocks"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/store"
)

// inlineTagRules is what a profile with the expiring_blocks plugin attached
// resolves to.
var inlineTagRules = []pluginapi.ExpiringRule{{Inline: true, After: -1}}

func inlineTagPipeline(t *testing.T) pluginapi.Pipeline {
	t.Helper()
	p, err := pluginapi.Build(expiringblocks.Name, nil)
	if err != nil {
		t.Fatalf("build %s: %v", expiringblocks.Name, err)
	}
	return pluginapi.Pipeline{p}
}

func statusBlock(n int) string {
	return fmt.Sprintf("<expires after=\"1\">\nStatus %d: %s\n</expires>", n, strings.Repeat("recap ", 60))
}

func TestFindExpiredOnChain(t *testing.T) {
	t.Parallel()
	id := func() uuid.UUID { u, _ := uuid.NewV7(); return u }
	age := func(n int32) *int32 { return &n }
	block := `<expires after="1">0123456789</expires>`
	chain := []store.Message{
		{ID: id(), Role: "system", Content: "system prompt"},
		{ID: id(), Role: "user", Content: "u1 " + block},                 // user text is never a block
		{ID: id(), Role: "assistant", Content: "a1 " + block + " tail1"}, // age 3: expired
		{ID: id(), Role: "user", Content: "u2"},
		{ID: id(), Role: "assistant", Content: block + "a2", BlocksStrippedAge: age(2)}, // age 2: already stripped
		{ID: id(), Role: "user", Content: "u3"},
		{ID: id(), Role: "assistant", Content: "failed " + block, ErrorPayload: []byte(`{}`)}, // never on the wire
		{ID: id(), Role: "assistant", Content: "a3 " + block},                                 // age 1: live
		{ID: id(), Role: "user", Content: "u4"},
		{ID: id(), Role: "assistant", Content: "a4"}, // age 0
		{ID: id(), Role: "user", Content: "u5"},
	}
	got := findExpiredOnChain(chain, inlineTagRules)
	if len(got.ids) != 1 || got.ids[0] != chain[2].ID || got.ages[0] != 3 {
		t.Fatalf("pending = %v at ages %v, want only a1 at age 3", got.ids, got.ages)
	}
	if got.expiredBytes != len(block) {
		t.Errorf("expiredBytes = %d, want %d", got.expiredBytes, len(block))
	}
	// Everything after a1's block that stays on the wire: a1's tail, then
	// each later message as it is sent. a2 goes without its block and the
	// errored reply does not go at all.
	want := len(" tail1") + len("u2") + len("a2") + len("u3") + len("a3 "+block) + len("u4") + len("a4") + len("u5")
	if got.tailBytes != want {
		t.Errorf("tailBytes = %d, want %d", got.tailBytes, want)
	}

	if none := findExpiredOnChain(chain[6:], inlineTagRules); len(none.ids) != 0 {
		t.Errorf("no block on that chain is past its lifetime: %+v", none)
	}

	// A plugin rule counts the same way as the inline tag.
	rules := []pluginapi.ExpiringRule{{Open: "<c>", Close: "</c>", After: 0}}
	two := []store.Message{
		{ID: id(), Role: "assistant", Content: "x <c>abc</c>"},
		{ID: id(), Role: "user", Content: "u"},
		{ID: id(), Role: "assistant", Content: "y <c>def</c>"},
		{ID: id(), Role: "user", Content: "u"},
	}
	p := findExpiredOnChain(two, rules)
	if len(p.ids) != 1 || p.ids[0] != two[0].ID || p.ages[0] != 1 || p.expiredBytes != len("<c>abc</c>") {
		t.Errorf("plugin rule: %+v", p)
	}
}

// reply appends a user message and a reply with the given content and
// usage, dated `age` ago, and makes it the leaf.
func (e *forecastEnv) reply(parent uuid.UUID, content string, age time.Duration) uuid.UUID {
	e.t.Helper()
	_, aid := e.turn(parent, e.f.provider.ID, e.f.modelID, replyUsage{input: 500, cacheRead: 3000, output: 300}, age)
	e.exec(`UPDATE messages SET content = $2 WHERE id = $1`, aid, content)
	return aid
}

func (e *forecastEnv) strippedAge(id uuid.UUID) *int32 {
	e.t.Helper()
	m, err := e.q.GetMessageByID(context.Background(), id)
	if err != nil {
		e.t.Fatalf("GetMessageByID: %v", err)
	}
	return m.BlocksStrippedAge
}

func (e *forecastEnv) runStrip(leaf uuid.UUID) {
	e.t.Helper()
	e.svc.stripExpiredBlocks(context.Background(), preparedTurn{
		user: auth.User{ID: e.f.user.ID}, conv: e.f.conv, providerID: e.f.provider.ID, modelID: e.f.modelID,
		pipeline: inlineTagPipeline(e.t),
	}, leaf)
}

// Three replies, each opening with a status block that lives one reply.
// Returns the reply ids, oldest first.
func (e *forecastEnv) threeStatusReplies(age time.Duration) []uuid.UUID {
	e.t.Helper()
	parent := e.f.systemMsgID
	var ids []uuid.UUID
	for i := 1; i <= 3; i++ {
		parent = e.reply(parent, statusBlock(i)+fmt.Sprintf("\n\nScene %d. %s", i, strings.Repeat("story ", 400)), age)
		ids = append(ids, parent)
	}
	return ids
}

func TestStripExpiredBlocks_WarmCacheWaitsThenColdCacheStrips(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	ids := e.threeStatusReplies(time.Minute)

	// Warm: one 90-token block against two long replies behind it. Keeping
	// it costs less than moving 1,200 cached tokens.
	e.runStrip(ids[2])
	for i, id := range ids {
		if got := e.strippedAge(id); got != nil {
			t.Fatalf("reply %d stripped at age %d on a warm cache", i+1, *got)
		}
	}

	// Ten minutes on, Anthropic's five-minute cache is gone and the strip
	// is free. Only the first reply's block is past its lifetime.
	e.exec(`UPDATE messages SET created_at = created_at - interval '10 minutes' WHERE context_id = $1`, e.f.contextID)
	e.runStrip(ids[2])
	if got := e.strippedAge(ids[0]); got == nil || *got != 2 {
		t.Errorf("reply 1 stripped age = %v, want 2", got)
	}
	for i, id := range ids[1:] {
		if got := e.strippedAge(id); got != nil {
			t.Errorf("reply %d is inside its lifetime but was stripped at %d", i+2, *got)
		}
	}

	// Nothing new has expired, so a second pass changes nothing.
	e.runStrip(ids[2])
	if got := e.strippedAge(ids[0]); got == nil || *got != 2 {
		t.Errorf("reply 1 stripped age moved to %v", got)
	}
}

func TestStripExpiredBlocks_WarmCacheStripsABacklogThatPaysBack(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	// Forty expired blocks of ~90 tokens: 3,600 tokens x $0.50/M x 20 turns
	// = $0.036 saved, against under 3,000 tail tokens x $5.75/M = $0.017.
	parent := e.f.systemMsgID
	var ids []uuid.UUID
	for i := 1; i <= 42; i++ {
		parent = e.reply(parent, statusBlock(i)+"\n\nShort scene.", time.Minute)
		ids = append(ids, parent)
	}
	e.runStrip(parent)
	for i, id := range ids {
		got := e.strippedAge(id)
		wantAge := int32(len(ids) - 1 - i)
		switch {
		case wantAge >= 2 && (got == nil || *got != wantAge):
			t.Fatalf("reply %d stripped age = %v, want %d", i+1, got, wantAge)
		case wantAge < 2 && got != nil:
			t.Fatalf("reply %d is inside its lifetime but was stripped at %d", i+1, *got)
		}
	}
}

func TestStripExpiredBlocks_UnpricedModelStripsAtOnce(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	e.priceModel(e.f.provider.ID, e.f.modelID, nil, nil, nil, nil)
	ids := e.threeStatusReplies(time.Minute)
	e.runStrip(ids[2])
	if got := e.strippedAge(ids[0]); got == nil || *got != 2 {
		t.Errorf("reply 1 stripped age = %v, want 2: nothing bills for a cache here", got)
	}
}

// The whole path: what a send puts on the wire, and that the next send puts
// the same bytes there.
func TestSendMessage_ExpiredBlocksLeaveTheWireOnceAndStayGone(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
	svc, q, sup, pool := newFullSvcWithPool(t)
	f := seedAnthropicSendable(t, q, fake.URL())
	e := &forecastEnv{t: t, svc: svc, q: q, pool: pool, f: f}
	e.priceModel(f.provider.ID, f.modelID, fp(5), fp(0.5), fp(6.25), nil)
	attachPlugin(t, q, f.conv.ProfileID, 0, expiringblocks.Name, false)
	e.threeStatusReplies(10 * time.Minute)

	send := func(text string) string {
		t.Helper()
		fake.Enqueue(fakellm.Script{
			Events: []fakellm.Event{{Type: fakellm.EventText, Text: "<expires after=\"1\">Status 9: new</expires>\n\nNext scene."}},
			Usage:  &fakellm.Usage{InputTokens: 100, OutputTokens: 10},
		})
		pid, mid := f.provider.ID.String(), f.modelID
		resp, err := svc.SendMessage(ctxAsUser(f.user), connect.NewRequest(&psmithv1.SendMessageRequest{
			ConversationId: f.conv.ID.String(), Content: text, ProviderId: &pid, ModelId: &mid,
		}))
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		runID, _ := uuid.Parse(resp.Msg.StreamRun.Id)
		if final := waitForTerminal(t, sup, runID); final.Status != "completed" {
			t.Fatalf("status=%q err=%s", final.Status, final.ErrorPayload)
		}
		reqs := fake.Requests()
		return string(reqs[len(reqs)-1].Body)
	}

	first := send("what now?")
	if strings.Contains(first, "Status 1:") {
		t.Error("reply 1's status is two replies old on a cold cache and should be off the wire")
	}
	for _, live := range []string{"Status 2:", "Status 3:", "Scene 1.", "after=\\\"1\\\""} {
		if !strings.Contains(first, live) {
			t.Errorf("first send lost %q", live)
		}
	}

	// The reply just landed, so the cache is warm and reply 2's block, now
	// expired, stays: the prefix the provider cached is sent again as is.
	second := send("and then?")
	if strings.Contains(second, "Status 1:") || !strings.Contains(second, "Status 2:") {
		t.Errorf("second send should repeat the first send's prefix: status 1 gone, status 2 kept")
	}
	// Compared as message text, since the cache marker itself moves to the
	// newest reply on every send.
	a, b := wireTexts(t, first), wireTexts(t, second)
	if len(a) < 7 || len(b) < len(a) {
		t.Fatalf("first send carried %d texts, second %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("text %d moved between sends:\n first %q\nsecond %q", i, a[i], b[i])
		}
	}

	// The stored messages keep every block.
	rows, err := q.ListMessageChainForHistory(context.Background(), f.systemMsgID)
	if err != nil || len(rows) == 0 {
		t.Fatalf("chain: %v", err)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM messages WHERE context_id = $1 AND content LIKE '%Status 1:%'`, f.contextID).Scan(&n); err != nil || n != 1 {
		t.Errorf("stored reply 1 lost its block: count %d err %v", n, err)
	}
}

// wireTexts lists every text an Anthropic request body sends as message
// content, in order.
func wireTexts(t *testing.T, body string) []string {
	t.Helper()
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	var out []string
	for _, m := range req.Messages {
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			out = append(out, text)
			continue
		}
		var blocks []struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			t.Fatalf("decode content: %v", err)
		}
		for _, b := range blocks {
			out = append(out, b.Text)
		}
	}
	return out
}

func TestRenderTranscript_LeavesOutExpiredBlocks(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	ids := e.threeStatusReplies(time.Minute)
	got, err := e.svc.renderTranscript(context.Background(), &ids[2], inlineTagRules)
	if err != nil {
		t.Fatalf("renderTranscript: %v", err)
	}
	// Reply 1 is two replies old, past its lifetime of one. Nothing has
	// recorded a strip, and the summary leaves it out all the same.
	if strings.Contains(got, "Status 1:") {
		t.Error("the summary input carries a block past its lifetime")
	}
	for _, want := range []string{"Status 2:", "Status 3:", "Scene 1.", "Scene 3."} {
		if !strings.Contains(got, want) {
			t.Errorf("summary input lost %q", want)
		}
	}
	if e.strippedAge(ids[0]) != nil {
		t.Error("rendering a transcript must not record a strip")
	}
}

func TestRenderTitleTranscript_LeavesOutHiddenBlocks(t *testing.T) {
	t.Parallel()
	var s Service
	uid, _ := uuid.NewV7()
	got := s.renderTitleTranscript(
		store.Message{ID: uid, Content: "where are we?"},
		store.Message{Content: "<expires after=\"2\" hidden>SECRET plan</expires>\n\n<expires after=\"2\">Status: day 3.</expires>\n\nThe server room."},
		inlineTagRules,
	)
	if want := "[user]: where are we?\n\n[assistant]: Status: day 3.\n\nThe server room."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// choicesShapedReplies builds three short replies that each close with a
// block living one reply, sent through the given provider a minute ago.
func (e *forecastEnv) choicesShapedReplies(providerID uuid.UUID, modelID string) []uuid.UUID {
	e.t.Helper()
	parent := e.f.systemMsgID
	var ids []uuid.UUID
	for i := 1; i <= 3; i++ {
		_, aid := e.turn(parent, providerID, modelID, replyUsage{input: 500, cacheRead: 3000, output: 300}, time.Minute)
		e.exec(`UPDATE messages SET content = $2 WHERE id = $1`, aid, fmt.Sprintf("Scene %d. %s\n\n%s", i, strings.Repeat("story ", 50), statusBlock(i)))
		parent = aid
		ids = append(ids, aid)
	}
	return ids
}

// The same warm conversation strips on Gemini and waits on Anthropic.
// Gemini's cache follows a change this close to the end of the prompt at no
// cost. Anthropic's loses everything it held.
func TestStripExpiredBlocks_CacheKindDecidesAWarmStrip(t *testing.T) {
	t.Parallel()

	t.Run("gemini strips inside the free tail", func(t *testing.T) {
		t.Parallel()
		e := newForecastEnv(t)
		prov := e.provider("google", `{"api_key":"x"}`)
		e.priceModel(prov.ID, "gemini", fp(0.25), fp(0.025), nil, nil)
		ids := e.choicesShapedReplies(prov.ID, "gemini")
		e.svc.stripExpiredBlocks(context.Background(), preparedTurn{
			user: auth.User{ID: e.f.user.ID}, conv: e.f.conv, providerID: prov.ID, modelID: "gemini",
			pipeline: inlineTagPipeline(t),
		}, ids[2])
		if got := e.strippedAge(ids[0]); got == nil || *got != 2 {
			t.Errorf("reply 1 stripped age = %v, want 2", got)
		}
		if got := e.strippedAge(ids[1]); got != nil {
			t.Errorf("reply 2 is inside its lifetime but was stripped at %d", *got)
		}
	})

	t.Run("anthropic waits", func(t *testing.T) {
		t.Parallel()
		e := newForecastEnv(t)
		ids := e.choicesShapedReplies(e.f.provider.ID, e.f.modelID)
		e.runStrip(ids[2])
		for i, id := range ids {
			if got := e.strippedAge(id); got != nil {
				t.Errorf("reply %d stripped at age %d on a warm marker cache", i+1, *got)
			}
		}
	})
}

// Without the plugin the tag is text: even a cold cache, where a strip is
// free, records nothing.
func TestStripExpiredBlocks_PluginOffLeavesTheTagAlone(t *testing.T) {
	t.Parallel()
	e := newForecastEnv(t)
	ids := e.threeStatusReplies(10 * time.Minute)
	e.svc.stripExpiredBlocks(context.Background(), preparedTurn{
		user: auth.User{ID: e.f.user.ID}, conv: e.f.conv, providerID: e.f.provider.ID, modelID: e.f.modelID,
	}, ids[2])
	for i, id := range ids {
		if got := e.strippedAge(id); got != nil {
			t.Errorf("reply %d stripped at age %d with the plugin off", i+1, *got)
		}
	}
}

// Clients learn whether to unwrap the tag from the conversation.
func TestGetConversation_CarriesTheInlineExpiringTag(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newFullSvcWithPool(t)
	f := seedAnthropicSendable(t, q, "http://unused.invalid")
	get := func() *psmithv1.InlineExpiringTag {
		t.Helper()
		resp, err := svc.GetConversation(ctxAsUser(f.user), connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.conv.ID.String()}))
		if err != nil {
			t.Fatalf("GetConversation: %v", err)
		}
		return resp.Msg.GetConversation().GetInlineExpiringTag()
	}
	if tag := get(); tag != nil {
		t.Fatalf("plugin not attached: got %+v", tag)
	}

	if _, err := q.InsertProfilePlugin(context.Background(), store.InsertProfilePluginParams{
		ProfileID: f.conv.ProfileID, Ordinal: 0, PluginName: expiringblocks.Name,
		ConfigEncrypted: []byte(`{"default_lifetime":2,"hidden_by_default":true}`),
	}); err != nil {
		t.Fatalf("InsertProfilePlugin: %v", err)
	}
	tag := get()
	if tag == nil || tag.DefaultAfter == nil || tag.GetDefaultAfter() != 2 || !tag.GetHiddenByDefault() {
		t.Fatalf("attached with defaults: got %+v", tag)
	}
}

// Titles and compression read the conversation's own rules, so a profile
// without the plugin gets none and one with it gets its settings.
func TestExpiringRulesFor_FollowsTheProfile(t *testing.T) {
	t.Parallel()
	svc, q, _, _ := newFullSvcWithPool(t)
	f := seedAnthropicSendable(t, q, "http://unused.invalid")
	ctx := context.Background()
	if got := svc.expiringRulesFor(ctx, f.conv); len(got) != 0 {
		t.Fatalf("plugin not attached: %+v", got)
	}
	if _, err := q.InsertProfilePlugin(ctx, store.InsertProfilePluginParams{
		ProfileID: f.conv.ProfileID, Ordinal: 0, PluginName: expiringblocks.Name,
		ConfigEncrypted: []byte(`{"default_lifetime":1}`),
	}); err != nil {
		t.Fatalf("InsertProfilePlugin: %v", err)
	}
	got := svc.expiringRulesFor(ctx, f.conv)
	if len(got) != 1 || got[0] != (pluginapi.ExpiringRule{Inline: true, After: 1}) {
		t.Fatalf("attached: %+v", got)
	}

	// The title input honours a bare tag once the default lifetime exists.
	uid, _ := uuid.NewV7()
	title := svc.renderTitleTranscript(
		store.Message{ID: uid, Content: "where are we?"},
		store.Message{Content: "<expires hidden>SECRET</expires>\n\nThe server room."},
		got,
	)
	if strings.Contains(title, "SECRET") || !strings.Contains(title, "The server room.") {
		t.Errorf("title input = %q", title)
	}
	// With no rules the same reply is used as written.
	raw := svc.renderTitleTranscript(store.Message{}, store.Message{Content: "<expires hidden>SECRET</expires>"}, nil)
	if !strings.Contains(raw, "<expires hidden>SECRET</expires>") {
		t.Errorf("plugin off: title input = %q", raw)
	}
}

// A send on a profile without the plugin carries the tag to the model as
// written and records no strip, cold cache or not.
func TestSendMessage_PluginOffSendsTheTagAsWritten(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
	svc, q, sup, pool := newFullSvcWithPool(t)
	f := seedAnthropicSendable(t, q, fake.URL())
	e := &forecastEnv{t: t, svc: svc, q: q, pool: pool, f: f}
	e.priceModel(f.provider.ID, f.modelID, fp(5), fp(0.5), fp(6.25), nil)
	ids := e.threeStatusReplies(10 * time.Minute)

	fake.Enqueue(fakellm.Script{
		Events: []fakellm.Event{{Type: fakellm.EventText, Text: "Next scene."}},
		Usage:  &fakellm.Usage{InputTokens: 100, OutputTokens: 10},
	})
	pid, mid := f.provider.ID.String(), f.modelID
	resp, err := svc.SendMessage(ctxAsUser(f.user), connect.NewRequest(&psmithv1.SendMessageRequest{
		ConversationId: f.conv.ID.String(), Content: "go on", ProviderId: &pid, ModelId: &mid,
	}))
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	runID, _ := uuid.Parse(resp.Msg.StreamRun.Id)
	if final := waitForTerminal(t, sup, runID); final.Status != "completed" {
		t.Fatalf("status=%q err=%s", final.Status, final.ErrorPayload)
	}
	reqs := fake.Requests()
	if body := string(reqs[len(reqs)-1].Body); !strings.Contains(body, "Status 1:") || !strings.Contains(body, "expires after=") {
		t.Error("the request lost a block or its tag with the plugin off")
	}
	for i, id := range ids {
		if got := e.strippedAge(id); got != nil {
			t.Errorf("reply %d stripped at age %d with the plugin off", i+1, *got)
		}
	}
}
