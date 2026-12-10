package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/a-h/templ"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/store"
)

// --- provider sign-in ---

func TestCov2SignInMalformedForms(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	for _, target := range []string{
		"/settings/providers/sign-in", "/settings/providers/sign-in/finish", "/settings/providers/" + uuid.NewString() + "/sign-in",
	} {
		if rec := e.malformed(target); rec.Code != http.StatusBadRequest {
			t.Errorf("malformed POST %s = %d", target, rec.Code)
		}
	}
	if len(e.providers()) != 0 {
		t.Error("a malformed sign-in added a provider")
	}
	if got := signInCopyFor("acme-sso", "Acme", false); got.Button != "Sign in with Acme" || got.Note != "" {
		t.Errorf("copy for an unlisted kind = %+v", got)
	}
}

// A callback for a sign-in this server no longer remembers starting (it
// restarted in between) has no page to return to, so it says so itself.
func TestCov2SignInCallbackFailsWithNowhereToReturn(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	e.fake.Locked(func() { e.fake.DenyAuthorize = true })
	rec := e.at("localhost:8123", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
	host, target := pathOf(t, e.fake.Approve(t, e.mustRedirect(rec, e.fake.Server.URL)))
	e.h.signIns.mu.Lock()
	e.h.signIns.m = nil
	e.h.signIns.mu.Unlock()

	rec = e.callback(host, target)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("callback = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	mustContain(t, rec.Body.String(), "The sign-in didn’t finish", "The sign-in was cancelled.")
	if len(e.providers()) != 0 {
		t.Error("a declined sign-in added a provider")
	}
}

// --- kept pages ---

// The kept-page store holds shownMax pages; one more drops the oldest.
func TestCov2ShownPagesEvictTheOldest(t *testing.T) {
	t.Parallel()
	// Older than anything another test keeps, so these are the ones evicted,
	// and inside the TTL of a page kept now, so nothing purges them early.
	base := time.Now().Add(-shownTTL + time.Minute)
	toks := make([]string, 0, shownMax+1)
	t.Cleanup(func() {
		shownPages.Lock()
		defer shownPages.Unlock()
		for _, tok := range toks {
			delete(shownPages.m, tok)
		}
	})
	for i := range shownMax + 1 {
		toks = append(toks, keepShown(shownPage{user: "cov2", path: "/x", at: base.Add(time.Duration(i) * time.Millisecond)}))
	}
	shownPages.Lock()
	_, first := shownPages.m[toks[0]]
	_, last := shownPages.m[toks[shownMax]]
	n := len(shownPages.m)
	shownPages.Unlock()
	if first {
		t.Error("the oldest kept page survived a full store")
	}
	if !last {
		t.Error("the newest kept page was dropped")
	}
	if n > shownMax {
		t.Errorf("store holds %d pages, over its limit of %d", n, shownMax)
	}
}

type cov2Broken struct{}

func (cov2Broken) Render(_ context.Context, w io.Writer) error {
	_, _ = io.WriteString(w, "<p>half a page")
	return errors.New("template blew up")
}

var _ templ.Component = cov2Broken{}

// A page that fails partway through rendering still answers with what it
// drew, both directly and when kept for after a POST.
func TestCov2RenderFailureKeepsWhatWasDrawn(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	rec := httptest.NewRecorder()
	w.h.render(rec, httptest.NewRequest("GET", "/x", nil).WithContext(w.ctx), http.StatusTeapot, cov2Broken{})
	if rec.Code != http.StatusTeapot || rec.Body.String() != "<p>half a page" {
		t.Errorf("render = %d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	w.h.showAfterPost(rec, httptest.NewRequest("POST", "/x", nil).WithContext(w.ctx), "/x?a=1", cov2Broken{})
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/x?a=1&shown=") {
		t.Fatalf("showAfterPost = %d %q", rec.Code, loc)
	}
	next := func(http.ResponseWriter, *http.Request) { t.Error("the kept page wasn't found") }
	got := do(w.h.shownOr(next), httptest.NewRequest("GET", loc, nil).WithContext(w.ctx))
	if got.Body.String() != "<p>half a page" {
		t.Errorf("kept page = %q", got.Body.String())
	}

	// A fragment request is for part of the live page, never the kept one.
	called := false
	do(w.h.shownOr(func(http.ResponseWriter, *http.Request) { called = true }), httptest.NewRequest("GET", loc+"&fragment=del", nil).WithContext(w.ctx))
	if !called {
		t.Error("a fragment request was answered with the kept page")
	}
}

// --- start page and list ---

func TestCov2ProfileCardsNameTheirModel(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	bare := w.provider(t, "", "m-raw", "")
	one, raw := "m-1", "m-raw"
	base := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Base"})
	w.updateProfile(t, &psmithv1.UpdateProfileRequest{Id: base, DefaultSettings: &psmithv1.ProfileDefaults{DefaultProviderId: &pid, DefaultModelId: &one}})
	kid := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Kid", ParentProfileId: &base})
	plain := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Plain"})
	odd := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Odd"})
	w.updateProfile(t, &psmithv1.UpdateProfileRequest{Id: odd, DefaultSettings: &psmithv1.ProfileDefaults{DefaultProviderId: &bare, DefaultModelId: &raw}})

	order, models := w.h.enabledModels(w.ctx)
	if len(order) != 2 || models[modelValue(bare, raw)] != (modelInfo{Name: "m-raw"}) {
		t.Fatalf("enabled models = %v %v", order, models)
	}
	got := map[string]profileCardVM{}
	for _, c := range w.h.profileCards(w.ctx, w.h.profileIndex(w.ctx), models) {
		got[c.ID] = c
	}
	for id, want := range map[string]string{base: "Model One · Acme", kid: "Model One · Acme", plain: "", odd: "m-raw"} {
		if got[id].Model != want {
			t.Errorf("%s card model = %q, want %q", got[id].Name, got[id].Model, want)
		}
	}
	if got[kid].ModelValue != modelValue(pid, one) || got[plain].ModelValue != "" {
		t.Errorf("model values = kid %q plain %q", got[kid].ModelValue, got[plain].ModelValue)
	}
}

func TestCov2ListSortedByCreation(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	older := e.newConv(t, "Older chat")
	newer := e.newConv(t, "Newer chat")
	// The older one was used last, so the two orders disagree.
	got, err := e.convos.GetConversation(e.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: older}))
	if err != nil {
		t.Fatal(err)
	}
	mid, _ := uuid.NewV7()
	if _, err := e.q.CreateMessage(context.Background(), store.CreateMessageParams{
		ID: mid, ContextID: uuid.MustParse(got.Msg.GetActiveContext().GetId()), Role: "user", Content: "still here",
	}); err != nil {
		t.Fatal(err)
	}
	name := "Ada L."
	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: e.fx.userID, Username: "john", DisplayName: &name})
	r := httptest.NewRequest("GET", "/partials/list?sort=created&active="+newer, nil).WithContext(ctx)
	l := e.h.loadList(ctx, r, newer, "")
	if l.Sort != "created" || !strings.Contains(l.listQuery(), "sort=created") {
		t.Errorf("sort = %q, query %q", l.Sort, l.listQuery())
	}
	if l.UserName != "Ada L." || l.Initial != "A" {
		t.Errorf("account = %q %q", l.UserName, l.Initial)
	}
	var titles []string
	for _, row := range l.Rows {
		titles = append(titles, row.Title)
	}
	joined := strings.Join(titles, "|")
	if i, j := strings.Index(joined, "Newer chat"), strings.Index(joined, "Older chat"); i < 0 || j < 0 || i > j {
		t.Errorf("rows by creation = %v", titles)
	}
	body := wantStatus(t, do(e.h.handleListPartial, r), http.StatusOK)
	mustContain(t, body, "Newer chat", "Older chat", "sort=created")

	used := e.h.loadList(ctx, httptest.NewRequest("GET", "/partials/list", nil).WithContext(ctx), "", "")
	titles = titles[:0]
	for _, row := range used.Rows {
		titles = append(titles, row.Title)
	}
	joined = strings.Join(titles, "|")
	if i, j := strings.Index(joined, "Newer chat"), strings.Index(joined, "Older chat"); i < 0 || j < 0 || j > i {
		t.Errorf("rows by last use = %v, want the touched one first", titles)
	}
}

func TestCov2ListAndInspectorPure(t *testing.T) {
	t.Parallel()
	if got := lastGroup(nil); got != "" {
		t.Errorf("lastGroup(nil) = %q", got)
	}
	if got := firstLine("\n  \n"); got != "" {
		t.Errorf("firstLine of blank lines = %q", got)
	}
	if got := (listVM{ArchivedCount: 100, ArchivedMore: true}).archivedLabel(); !strings.Contains(got, "100+") {
		t.Errorf("archived label with more to load = %q", got)
	}
	r := httptest.NewRequest("GET", "/c/abc/model", nil)
	r.Header.Set("Referer", "http://"+r.Host+"/c/abc?tab=settings")
	if got := subViewBack(r, "abc"); got != tabHref("abc", "settings") {
		t.Errorf("back from the settings tab = %q", got)
	}
	r.Header.Set("Referer", "http://"+r.Host+"/c/abc?tab=nonsense")
	if got := subViewBack(r, "abc"); got != "/c/abc" {
		t.Errorf("back from an unknown tab = %q", got)
	}
}

func TestCov2RunLookupsRefuseBadInput(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	if got := f.h.runningCompaction(context.Background(), f.convID); got != "" {
		t.Errorf("anonymous caller sees compaction %q", got)
	}
	if got := f.h.runningCompaction(f.ctx, "not-a-uuid"); got != "" {
		t.Errorf("compaction for a malformed id = %q", got)
	}
	if _, ok := f.h.compactionRun(f.ctx, f.convID, "not-a-uuid"); ok {
		t.Error("a malformed run id resolved")
	}
	if f.h.summaryStopped(f.ctx, "not-a-uuid", uuid.NewString()) {
		t.Error("a malformed conversation id has a stopped summary")
	}
	if got := f.h.liveConversations(context.Background()); len(got) != 0 {
		t.Errorf("anonymous caller sees live conversations %v", got)
	}
	if got := f.h.contextTurns(f.ctx, uuid.NewString()); got != 0 {
		t.Errorf("turns in a context that isn't there = %d", got)
	}
}

// The redirect that starts a compression names its run. If the run ends
// before the page loads, the page still shows the streaming card for it,
// but only while the run is fresh.
func TestCov2CompactingCardForARunThatJustEnded(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	u := f.msg(t, "", "user", "hello")
	f.msg(t, u, "assistant", "hi")
	run := f.run(t, "completed", "compression")
	f.exec(t, `UPDATE stream_runs SET ended_at = now() WHERE id = $1`, run)
	target := "/c/" + f.convID + "?compact=" + run.String()
	page := wantStatus(t, do(f.h.handleConversation, f.req("GET", target, nil)), http.StatusOK)
	mustContain(t, page, "/compact/stream?run="+run.String())

	f.exec(t, `UPDATE stream_runs SET ended_at = now() - interval '5 minutes' WHERE id = $1`, run)
	page = wantStatus(t, do(f.h.handleConversation, f.req("GET", target, nil)), http.StatusOK)
	if strings.Contains(page, "/compact/stream?run=") {
		t.Error("an old ?compact= link still shows the streaming card")
	}
}

// A conversation with no model of its own is described by its profile's.
func TestCov2HeaderFollowsTheProfilesModel(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	w := cov2World{pool: f.pool, q: f.q}
	w.model(t, f.fx.providerID.String(), "zed", "Zed Model")
	conv, err := f.h.convos.GetConversation(f.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: f.convID}))
	if err != nil {
		t.Fatal(err)
	}
	pid, mid := f.fx.providerID.String(), "zed"
	if _, err := f.h.profiles.UpdateProfile(f.ctx, connect.NewRequest(&psmithv1.UpdateProfileRequest{
		Id: conv.Msg.GetConversation().GetProfileId(), DefaultSettings: &psmithv1.ProfileDefaults{DefaultProviderId: &pid, DefaultModelId: &mid},
	})); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE conversations SET settings = NULL WHERE id = $1`, f.fx.convID)
	vm, err := f.h.loadConversation(f.ctx, f.req("GET", "/c/"+f.convID, nil), f.convID)
	if err != nil {
		t.Fatal(err)
	}
	if vm.Model.Value != modelValue(pid, mid) || vm.Model.Name != "Zed Model" || vm.Model.Provider != "test" {
		t.Errorf("header model = %+v, want the profile's Zed Model", vm.Model)
	}
}

// --- providers ---

func (w cov2World) preset(t *testing.T) *psmithv1.ProviderTemplate {
	t.Helper()
	resp, err := w.models.ListProviderTemplates(w.ctx, connect.NewRequest(&psmithv1.ListProviderTemplatesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tpl := range resp.Msg.GetTemplates() {
		if tpl.GetPresetId() != "" && tpl.GetSignIn() == "" {
			return tpl
		}
	}
	t.Fatal("no key-based preset template")
	return nil
}

func TestCov2AddAPresetProvider(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	tpl := w.preset(t)
	w.cat.LoadSnapshot(modelmeta.Snapshot{Providers: []modelmeta.ProviderSnapshot{{
		Provider: modelmeta.Provider{ID: tpl.GetPresetId(), Name: tpl.GetName(), EnvKey: "ACME_API_KEY"},
	}}})
	e.mustOK(e.do("GET", "/settings/providers/new?t="+tpl.GetPresetId(), nil), "Paste your ACME_API_KEY", tpl.GetName()+" preset")

	rec := e.do("POST", "/settings/providers", url.Values{"t": {tpl.GetPresetId()}, "label": {"Mine"}, "api_key": {"k"}, "base_url": {"http://127.0.0.1:1"}})
	if rec.Code >= 400 && rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("create = %d", rec.Code)
	}
	p := e.onlyProvider()
	cfg := e.storedConfig(p.GetId())
	if p.GetType() != "openai-compatible" || p.GetLabel() != "Mine" || cfg["preset_id"] != tpl.GetPresetId() || cfg["catalog_provider_id"] != tpl.GetCatalogProviderId() {
		t.Errorf("stored provider = %s %q %v", p.GetType(), p.GetLabel(), cfg)
	}
}

func TestCov2AddProviderWriteRefused(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	w.failWrites(t, "user_model_providers", "INSERT", "")
	rec := e.do("POST", "/settings/providers", url.Values{"t": {"anthropic"}, "type": {"anthropic"}, "label": {"Mine"}, "api_key": {"k"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "cov: injected write fault") || !strings.Contains(rec.Body.String(), `value="Mine"`) {
		t.Errorf("create with the write refused = %d", rec.Code)
	}
	if n := w.count(t, `SELECT count(*) FROM user_model_providers`); n != 0 {
		t.Errorf("providers stored = %d", n)
	}
}

// Adding a hand-added model that is switched off turns it back on; when
// that write is refused the form says so and the model stays off.
func TestCov2ReAddingAnOffModelRefused(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	pid := e.provider("anthropic", "Mine", `{"api_key":"k"}`)
	e.addManual(pid, &psmithv1.AddManualModelRequest{ModelId: "ft", DisplayName: "Tune"})
	if _, err := w.models.DisableModels(w.ctx, connect.NewRequest(&psmithv1.DisableModelsRequest{UserModelProviderId: pid, ModelIds: []string{"ft"}})); err != nil {
		t.Fatal(err)
	}
	w.failWrites(t, "user_models", "UPDATE", "")
	rec := e.do("POST", "/settings/providers/"+pid+"/add-model", url.Values{"model_id": {"ft"}, "display_name": {"Tune again"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "cov: injected write fault") {
		t.Errorf("re-add with the write refused = %d", rec.Code)
	}
	if on, off := e.providerModels(pid); len(on) != 0 || len(off) != 1 || off[0].GetDisplayName() != "Tune" {
		t.Errorf("after the refused re-add: on %v off %v", on, off)
	}
}

func TestCov2UsageShowsABackwardsRangeInOrder(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	body := w.sa(t).mustOK(w.sa(t).do("GET", "/settings/usage?range=custom&from=2026-03-10&to=2026-03-01", nil))
	mustContain(t, body, `name="from" class="field" value="2026-03-01"`, `name="to" class="field" value="2026-03-10"`)
}

func TestCov2GeneralPageUsesTheDisplayName(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	name := "Ada Lovelace"
	u := w.user
	u.DisplayName = &name
	e := w.sa(t)
	e.ctx = auth.ContextWithUser(context.Background(), u)
	e.mustOK(e.do("GET", "/settings/general", nil), "Ada Lovelace")
}

// --- profile plugins ---

func cov2Names[T any](rows []T, name func(T) string) string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, name(r))
	}
	return strings.Join(out, ",")
}

// What a profile inherits is what its chain hands down: a plugin an
// ancestor switched off stays off above it, and a stored row whose plugin
// this server doesn't have still shows, by its raw name.
func TestCov2PluginsTabChainUnknownsAndServers(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	base := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Base"})
	mid := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Mid", ParentProfileId: &base})
	leaf := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Leaf", ParentProfileId: &mid})
	set := func(id string, ps ...*psmithv1.ProfilePlugin) {
		t.Helper()
		if _, err := w.prof.SetProfilePlugins(w.ctx, connect.NewRequest(&psmithv1.SetProfilePluginsRequest{ProfileId: id, Plugins: ps})); err != nil {
			t.Fatalf("SetProfilePlugins: %v", err)
		}
	}
	set(base, &psmithv1.ProfilePlugin{PluginName: "brave_search", Config: []byte(`{}`)}, &psmithv1.ProfilePlugin{PluginName: "memory", Config: []byte(`{}`), Ordinal: 1})
	set(mid, &psmithv1.ProfilePlugin{PluginName: "memory", Disabled: true})
	w.exec(t, `INSERT INTO profile_plugins (profile_id, ordinal, plugin_name, config) VALUES ($1, 7, 'ghost_plugin', '{}')`, base)

	ix, err := w.h.loadProfileIndex(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(w.h.inheritedPluginNames(w.ctx, ix, ix.byID[leaf]), ","); got != "brave_search,ghost_plugin" {
		t.Errorf("leaf inherits %q, want brave_search,ghost_plugin (memory is off at Mid)", got)
	}
	vm := w.h.pluginsTabVM(w.ctx, ix, ix.byID[leaf])
	if got := cov2Names(vm.Inherited, func(p inhPluginVM) string { return p.Display }); !strings.HasSuffix(got, ",ghost_plugin") {
		t.Errorf("leaf's inherited rows = %q", got)
	}
	vm = w.h.pluginsTabVM(w.ctx, ix, ix.byID[base])
	if got := cov2Names(vm.Attached, func(p attPluginVM) string { return p.Name }); got != "brave_search,memory,ghost_plugin" {
		t.Errorf("base's attached rows = %q", got)
	}
	if last := vm.Attached[2]; last.Display != "ghost_plugin" {
		t.Errorf("an unknown plugin shows as %q", last.Display)
	}

	// ?open= expands that plugin's settings and no other.
	page := wantStatus(t, w.get(w.h.handlePluginsPage, "/settings/profiles/"+base+"/plugins?open=memory", map[string]string{"id": base}), http.StatusOK)
	mustContain(t, page, `aria-expanded="true" aria-label="Configure `)
	if strings.Count(page, `aria-expanded="true" aria-label="Configure `) != 1 {
		t.Error("?open= expanded more than the plugin it names")
	}

	// A registered MCP server is offered apart from the built-ins and, once
	// attached, tagged as one.
	created, err := w.prof.UpsertMCPServer(w.ctx, connect.NewRequest(&psmithv1.UpsertMCPServerRequest{Name: "Crawler", Transport: "http", Url: "http://127.0.0.1:1/rpc"}))
	if err != nil {
		t.Fatal(err)
	}
	ref := "mcp:" + created.Msg.GetServer().GetId()
	vm = w.h.pluginsTabVM(w.ctx, ix, ix.byID[mid])
	if got := cov2Names(vm.AddMCP, func(p addPluginVM) string { return p.Name }); got != ref {
		t.Errorf("servers offered = %q, want %s", got, ref)
	}
	for _, a := range vm.Add {
		if a.Name == ref {
			t.Error("the server is also listed among the built-in plugins")
		}
	}
	set(mid, &psmithv1.ProfilePlugin{PluginName: ref, Config: []byte(`{}`)})
	vm = w.h.pluginsTabVM(w.ctx, ix, ix.byID[mid])
	if len(vm.Attached) != 1 || !strings.Contains(cov2Names(vm.Attached[0].Tags, func(t sbTagVM) string { return t.Label }), "MCP") {
		t.Errorf("attached server = %+v", vm.Attached)
	}
}

func TestCov2MergeCallKeepsTheHigherLayersExtras(t *testing.T) {
	t.Parallel()
	off := false
	high := &psmithv1.CallSettings{
		Thinking:  &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_HIGH},
		Anthropic: &psmithv1.AnthropicExtras{CacheEnabled: &off},
		Openai:    &psmithv1.OpenAIExtras{Seed: proto.Int32(7)},
		Google:    &psmithv1.GoogleExtras{CandidateCount: proto.Int32(2)},
	}
	got := mergeCall(high, &psmithv1.CallSettings{Temperature: proto.Float64(0.5)})
	if got.GetTemperature() != 0.5 || got.GetThinking().GetEffort() != psmithv1.ThinkingEffort_THINKING_EFFORT_HIGH ||
		got.GetAnthropic().CacheEnabled == nil || got.GetAnthropic().GetCacheEnabled() ||
		got.GetOpenai().GetSeed() != 7 || got.GetGoogle().GetCandidateCount() != 2 {
		t.Errorf("merged = %v", got)
	}
}

// Prompt caching on is the Anthropic driver's default, so turning it back
// on clears the stored override rather than storing true.
func TestCov2ProviderCacheToggleStoresOnlyOff(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	stored := func() *psmithv1.AnthropicExtras {
		t.Helper()
		resp, err := w.models.GetUserModelProvider(w.ctx, connect.NewRequest(&psmithv1.GetUserModelProviderRequest{Id: pid}))
		if err != nil {
			t.Fatal(err)
		}
		return resp.Msg.GetProvider().GetDefaultSettings().GetAnthropic()
	}
	e.mustRedirect(e.do("POST", "/settings/providers/"+pid, url.Values{"label": {"Acme"}, "cache_enabled": {"false"}}), "/settings/providers/"+pid)
	if a := stored(); a.CacheEnabled == nil || a.GetCacheEnabled() {
		t.Fatalf("after switching caching off: %v", a)
	}
	e.mustRedirect(e.do("POST", "/settings/providers/"+pid, url.Values{"label": {"Acme"}, "cache_enabled": {"true"}}), "/settings/providers/"+pid)
	if a := stored(); a.CacheEnabled != nil {
		t.Errorf("after switching caching back on: %v, want it unset", a)
	}
}
