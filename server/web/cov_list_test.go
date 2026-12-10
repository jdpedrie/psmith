package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/events"
)

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// --- row actions ---

func TestCovListActionsOnAMissingConversation(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	gone := map[string]string{"id": uuid.NewString()}
	for name, fn := range map[string]http.HandlerFunc{
		"pin": e.h.handlePinToggle, "archive": e.h.handleArchive, "unarchive": e.h.handleUnarchive,
		"delete": e.h.handleConversationDelete, "rename": e.h.handleListRename, "title": e.h.handleListGenerateTitle,
	} {
		if rec := e.post(fn, "/", url.Values{"title": {"x"}}, gone, false); rec.Code != http.StatusNotFound {
			t.Errorf("%s on a missing conversation = %d %q", name, rec.Code, rec.Body.String())
		}
	}
	if rec := e.get(e.h.handleRowPartial, "/partials/list/row/x", gone); rec.Code != http.StatusNotFound {
		t.Errorf("row of a missing conversation = %d", rec.Code)
	}
	if rec := e.get(e.h.handleArchivedList, "/archived", nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/chats?f=archived" {
		t.Errorf("old archive address = %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCovConnectStatus(t *testing.T) {
	t.Parallel()
	for code, want := range map[connect.Code]int{
		connect.CodeNotFound:           http.StatusNotFound,
		connect.CodeInvalidArgument:    http.StatusBadRequest,
		connect.CodeFailedPrecondition: http.StatusBadRequest,
		connect.CodePermissionDenied:   http.StatusForbidden,
		connect.CodeInternal:           http.StatusInternalServerError,
	} {
		if got := connectStatus(connect.NewError(code, errors.New("x"))); got != want {
			t.Errorf("connectStatus(%v) = %d, want %d", code, got, want)
		}
	}
	rec := httptest.NewRecorder()
	New(Deps{}).actionFailed(rec, connect.NewError(connect.CodeFailedPrecondition, errors.New("conversation is archived")))
	if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != "conversation is archived" {
		t.Errorf("actionFailed = %d %q", rec.Code, rec.Body.String())
	}
}

// An archived conversation refuses a rename; the row action answers with
// the reason and a status htmx and a plain form can both act on.
func TestCovListRenameRefusedOnArchived(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	id := e.newConv(t, "Before")
	path := map[string]string{"id": id}
	if rec := e.post(e.h.handleArchive, "/", url.Values{"back": {"/chats"}}, path, false); rec.Code != http.StatusSeeOther {
		t.Fatalf("archive = %d", rec.Code)
	}
	rec := e.post(e.h.handleListRename, "/", url.Values{"title": {"After"}}, path, false)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "archived") {
		t.Errorf("rename of an archived conversation = %d %q", rec.Code, rec.Body.String())
	}
	if got := e.conv(t, id).GetTitle(); got != "Before" {
		t.Errorf("title = %q", got)
	}

	// Unarchive from a list (a back field) returns there rather than opening it.
	rec = e.post(e.h.handleUnarchive, "/", url.Values{"back": {"/chats?f=archived"}}, path, false)
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/chats?f=archived" {
		t.Errorf("unarchive with back = %d %q", rec.Code, loc)
	}
	if e.conv(t, id).GetArchivedAt() != nil {
		t.Error("still archived")
	}
}

func TestCovRowPartialHighlightsTheQuery(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	id := e.newConv(t, "Scroll architecture review")
	body := e.get(e.h.handleRowPartial, "/partials/list/row/"+id+"?q=arch", map[string]string{"id": id}).Body.String()
	if !strings.Contains(body, "<mark>arch</mark>") {
		t.Errorf("row doesn't mark the match: %s", body)
	}
}

func TestCovBulkEdges(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	a, b := e.newConv(t, "Alpha"), e.newConv(t, "Beta")

	// One id that isn't there doesn't stop the rest.
	rec := e.post(e.h.handleBulk, "/chats/bulk", url.Values{"action": {"archive"}, "id": {uuid.NewString(), a}, "back": {"/chats?select=1"}}, nil, false)
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/chats?select=1" {
		t.Fatalf("bulk archive = %d %q", rec.Code, loc)
	}
	if e.conv(t, a).GetArchivedAt() == nil {
		t.Error("the real conversation wasn't archived")
	}
	rec = e.post(e.h.handleBulk, "/chats/bulk", url.Values{"action": {"delete"}, "id": {uuid.NewString(), b}}, nil, false)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("bulk delete = %d", rec.Code)
	}
	if _, err := e.convos.GetConversation(e.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: b})); err == nil {
		t.Error("the real conversation wasn't deleted")
	}

	// Delete with nothing ticked stays in select mode without a confirm.
	rec = e.post(e.h.handleBulk, "/chats/bulk", url.Values{"action": {"confirm"}, "back": {"/chats?f=archived"}}, nil, false)
	u, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || u.Path != "/chats" || u.Query().Get("select") != "1" || u.Query().Get("f") != "archived" || u.Query().Has("bulk") {
		t.Errorf("confirm with nothing ticked = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = e.post(e.h.handleBulk, "/chats/bulk", url.Values{"action": {"something-else"}, "back": {"/chats?s=created"}}, nil, false)
	if loc := rec.Header().Get("Location"); loc != "/chats?s=created" {
		t.Errorf("unknown bulk action went to %q", loc)
	}
}

func TestCovBackURLAndListAt(t *testing.T) {
	t.Parallel()
	for back, want := range map[string]string{
		"%zz":                     "/chats",
		"chats":                   "/chats",
		"//evil.example.test/x":   "/chats",
		"https://evil.test/chats": "/chats",
		"/c/abc?tab=info":         "/c/abc?tab=info",
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{"back": {back}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := backURL(r); got != want {
			t.Errorf("backURL(%q) = %q, want %q", back, got, want)
		}
	}
	if got := selectURL("%zz"); got != "/chats?select=1" {
		t.Errorf("selectURL of a bad address = %q", got)
	}
	if got := selectURL("/chats?f=archived"); got != "/chats?f=archived&select=1" {
		t.Errorf("selectURL = %q", got)
	}

	e := newListEnv(t)
	id := e.newConv(t, "Listed")
	r := httptest.NewRequest("GET", "/", nil).WithContext(e.ctx)
	l := e.h.listAt(e.ctx, r, "%zz")
	found := false
	for _, row := range l.Rows {
		found = found || row.ID == id
	}
	if !found || l.ActiveID != "" {
		t.Errorf("listAt with a bad address didn't fall back to the whole list: %+v", l.Rows)
	}
	// One-shot row states are dropped from the list an action swaps in.
	l = e.h.listAt(e.ctx, r, "/c/"+id+"?"+renameKey+"="+id+"&"+confirmKey+"="+id)
	if l.RenameID != "" || l.ConfirmID != "" || l.ActiveID != id {
		t.Errorf("listAt kept a row state: rename %q confirm %q active %q", l.RenameID, l.ConfirmID, l.ActiveID)
	}
}

// --- command palette ---

func TestCovCommandCatalogFollowsTheConversation(t *testing.T) {
	t.Parallel()
	labels := func(cmds []cmdVM) string {
		var out []string
		for _, c := range cmds {
			out = append(out, c.Label)
		}
		return strings.Join(out, "|")
	}
	conv := &psmithv1.Conversation{Id: "c1"}
	got := labels(commandCatalog(conv, &psmithv1.Context{}, "dark"))
	for _, want := range []string{"Pin this conversation", "Archive this conversation", "Switch to light appearance"} {
		if !strings.Contains(got, want) {
			t.Errorf("catalog missing %q: %s", want, got)
		}
	}
	e := newListEnv(t)
	pinned, archived := e.newConv(t, "Pinned"), e.newConv(t, "Archived")
	if _, err := e.convos.PinConversation(e.ctx, connect.NewRequest(&psmithv1.PinConversationRequest{Id: pinned})); err != nil {
		t.Fatal(err)
	}
	if _, err := e.convos.ArchiveConversation(e.ctx, connect.NewRequest(&psmithv1.ArchiveConversationRequest{Id: archived})); err != nil {
		t.Fatal(err)
	}
	got = labels(commandCatalog(e.conv(t, pinned), &psmithv1.Context{}, "auto"))
	for _, want := range []string{"Unpin this conversation", "Archive this conversation", "Switch to dark appearance"} {
		if !strings.Contains(got, want) {
			t.Errorf("catalog for a pinned conversation missing %q: %s", want, got)
		}
	}
	if got := labels(commandCatalog(e.conv(t, archived), &psmithv1.Context{LastMessageTotalTokens: 82000}, "auto")); !strings.Contains(got, "Unarchive this conversation") {
		t.Errorf("catalog for an archived conversation: %s", got)
	}
	if strings.Contains(labels(settingsCatalog(false, nil, profileIdx{})), "Users") || !strings.Contains(labels(settingsCatalog(true, nil, profileIdx{})), "Users") {
		t.Error("Users is offered to the wrong accounts")
	}
	if got := matchCmds("", []cmdVM{{Label: "a"}, {Label: "b"}, {Label: "c"}}, 2); len(got) != 2 {
		t.Errorf("matchCmds didn't cap at the limit: %d", len(got))
	}
}

// With more matches than the palette shows, it says how many and links to
// the full search; with no command matching, Enter runs the first hit.
func TestCovCommandOverflowAndFirstOption(t *testing.T) {
	t.Parallel()
	e := newListEnv(t)
	for i := 0; i < maxCmdConvs+2; i++ {
		e.newConv(t, "Zebra crossing "+string(rune('A'+i)))
	}
	c := e.h.loadCommand(e.ctx, "zebra", "")
	if len(c.Convs) != maxCmdConvs || c.More != maxCmdConvs+2 || c.MoreHref != "/chats?arch=1&q=zebra" {
		t.Errorf("overflow: %d shown, more %d, href %q", len(c.Convs), c.More, c.MoreHref)
	}
	if len(c.Commands) != 0 || !c.Convs[0].Active {
		t.Errorf("with no command matching, the first conversation should be the Enter target: commands %d", len(c.Commands))
	}
	c = e.h.loadCommand(e.ctx, "appearance", "")
	if len(c.Commands) == 0 || !c.Commands[0].Selected {
		t.Error("a matching command isn't the Enter target")
	}
	c = e.h.loadCommand(e.ctx, "speech", "")
	if len(c.Commands) != 0 || len(c.Convs) != 0 || len(c.Settings) == 0 || !c.Settings[0].Selected {
		t.Errorf("a settings-only match isn't the Enter target: %+v", c.Settings)
	}
}

// --- first-run setup ---

func TestCovSetupTestAndModels(t *testing.T) {
	t.Parallel()
	up := newCovUpstream(t)
	e := newCovSAEnv(t, false, up)
	post := func(fn http.HandlerFunc, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode())).WithContext(e.ctx)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return do(fn, r)
	}
	get := func(fn http.HandlerFunc, target string) string {
		return do(fn, httptest.NewRequest("GET", target, nil).WithContext(e.ctx)).Body.String()
	}
	if got := e.h.setupStep(e.ctx); got != "/setup" {
		t.Fatalf("a fresh account's setup step = %q", got)
	}

	// Test connection saves the provider under the template's name and
	// reports what answered.
	rec := post(e.h.handleSetupKey, url.Values{"t": {"anthropic"}, "api_key": {"k"}, "base_url": {up.url}, "action": {"test"}})
	body := rec.Body.String()
	if !strings.Contains(body, "Found 2 models.") || !strings.Contains(body, "Connected in ") {
		t.Fatalf("test result missing: %s", between(body, `role="status"`, "</"))
	}
	p := e.onlyProvider()
	if p.GetLabel() != "Anthropic" || p.GetType() != "anthropic" {
		t.Errorf("saved provider = %q %s", p.GetLabel(), p.GetType())
	}
	if got := e.h.setupStep(e.ctx); got != "/setup/models?p="+p.GetId() {
		t.Errorf("setup step with a provider and no models = %q", got)
	}

	page := get(e.h.handleSetupModelsForm, "/setup/models?p="+p.GetId())
	for _, want := range []string{"Claude A", "claude-b", "200k", "Vision", "Tools", "Thinking"} {
		if !strings.Contains(page, want) {
			t.Errorf("models step missing %q", want)
		}
	}

	rec = post(e.h.handleSetupModels, url.Values{"p": {p.GetId()}, "model_ids": {"no-such-model"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "no-such-model") {
		t.Errorf("enabling an unknown model = %d, no reason on the page", rec.Code)
	}
	if rec := post(e.h.handleSetupModels, url.Values{"p": {p.GetId()}, "model_ids": {"claude-a", "claude-b"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("finish = %d", rec.Code)
	}
	// A second pass with fewer ticked turns the rest off.
	if rec := post(e.h.handleSetupModels, url.Values{"p": {p.GetId()}, "model_ids": {"claude-b"}}); rec.Header().Get("Location") != "/chats" {
		t.Fatalf("second finish = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	on, _ := e.providerModels(p.GetId())
	if len(on) != 1 || on[0].GetModelId() != "claude-b" {
		t.Errorf("models on after the second pass = %v", on)
	}
	if got := e.h.setupStep(e.ctx); got != "" {
		t.Errorf("setup step once a model is on = %q", got)
	}

	// A provider that refuses says so on the key step and the models step.
	up.modelsDown.Store(true)
	rec = post(e.h.handleSetupKey, url.Values{"t": {"anthropic"}, "p": {p.GetId()}, "action": {"test"}})
	if body := rec.Body.String(); strings.Contains(body, "Connected in") || !strings.Contains(body, `class="result bad"`) && !strings.Contains(body, "invalid x-api-key") {
		t.Errorf("failed test result missing: %s", between(body, `role="status"`, "</"))
	}
	if s := e.h.loadSetupModels(e.ctx, uuid.NewString(), "anthropic"); !strings.HasPrefix(s.Error, "Couldn't list models: ") || len(s.Models) != 0 {
		t.Errorf("models step for a provider that's gone: error %q, %d models", s.Error, len(s.Models))
	}
}

func TestCovSetupSaveProviderShapes(t *testing.T) {
	t.Parallel()
	e := newCovSAEnv(t, false, newCovUpstream(t))
	post := func(form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode())).WithContext(e.ctx)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return do(e.h.handleSetupKey, r)
	}
	// A second pass naming a provider that's gone can't save; the step says why.
	rec := post(url.Values{"t": {"anthropic"}, "p": {uuid.NewString()}, "label": {"Mine"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `role="status"`) || len(e.providers()) != 0 {
		t.Fatalf("save of a missing provider = %d, providers %d", rec.Code, len(e.providers()))
	}
	// A preset template carries its base URL and preset id.
	var preset tplVM
	for _, tp := range e.h.templates(e.ctx) {
		if tp.Driver == "openai-compatible" && tp.Preset != "" && tp.Base != "" {
			preset = tp
			break
		}
	}
	if preset.ID == "" {
		t.Fatal("no preset template to test with")
	}
	rec = post(url.Values{"t": {preset.ID}, "api_key": {"k"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("preset save = %d %s", rec.Code, rec.Body.String())
	}
	p := e.onlyProvider()
	cfg := string(p.GetConfig())
	if p.GetLabel() != preset.Name || !strings.Contains(cfg, `"preset_id":"`+preset.Preset+`"`) || !strings.Contains(cfg, preset.Base) {
		t.Errorf("preset provider = %q %s", p.GetLabel(), cfg)
	}
	// A second pass with no key renames it and keeps the stored config.
	if rec := post(url.Values{"t": {preset.ID}, "p": {p.GetId()}, "label": {"Renamed"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("rename pass = %d", rec.Code)
	}
	p = e.onlyProvider()
	if p.GetLabel() != "Renamed" || string(p.GetConfig()) != cfg {
		t.Errorf("after the keyless pass = %q %s", p.GetLabel(), p.GetConfig())
	}
	// With no template named on the models step, the provider's own is found.
	s := e.h.loadSetupModels(e.ctx, p.GetId(), "")
	if s.Template.ID != preset.ID || s.Label != "Renamed" {
		t.Errorf("models step template = %q label %q", s.Template.ID, s.Label)
	}
}

func TestCovSetupPure(t *testing.T) {
	t.Parallel()
	if got := (setupVM{Models: []setupModelVM{{On: true}, {}, {On: true}}}).onCount(); got != 2 {
		t.Errorf("onCount = %d", got)
	}
	if got := pickTemplate(nil, "x"); got.ID != "" {
		t.Errorf("pickTemplate with no templates = %+v", got)
	}
	if got := New(Deps{}).setupStep(context.Background()); got != "" {
		t.Errorf("setup step with no model service = %q", got)
	}
	if got := strings.Join(capLabels(&psmithv1.ModelCapabilities{Vision: true, ToolUse: true, Thinking: true}), ","); got != "Vision,Tools,Thinking" {
		t.Errorf("capLabels = %q", got)
	}
}

// --- sign-in, prefs, events ---

func TestCovHomeAndSignIn(t *testing.T) {
	t.Parallel()
	e := newSAEnv(t, false)
	if rec := do(e.h.handleHome, httptest.NewRequest("GET", "/", nil)); rec.Header().Get("Location") != "/login" {
		t.Errorf("anonymous home went to %q", rec.Header().Get("Location"))
	}
	form := url.Values{"username": {e.user.Username}, "password": {"old-pass"}}
	r := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sess := cookieNamed(do(e.h.handleLogin, r), sessionCookie)
	if sess == nil {
		t.Fatal("no session cookie")
	}
	for name, fn := range map[string]http.HandlerFunc{"home": e.h.handleHome, "sign-in page": e.h.handleLoginForm} {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(sess)
		if rec := do(fn, r); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/chats" {
			t.Errorf("%s while signed in = %d %q", name, rec.Code, rec.Header().Get("Location"))
		}
	}
	bad := httptest.NewRequest("POST", "/login", strings.NewReader("a=%zz"))
	bad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := do(e.h.handleLogin, bad); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Bad request.") {
		t.Errorf("malformed sign-in = %d", rec.Code)
	}
	for next, want := range map[string]string{"/": "", "/c/abc": "/c/abc", "//evil.test": "", "/a\\b": "", "https://evil.test/": ""} {
		if got := safeNext(next); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", next, got, want)
		}
	}

	// Signing out with a cookie the server no longer knows still clears it.
	out := httptest.NewRequest("POST", "/logout", nil)
	out.AddCookie(&http.Cookie{Name: sessionCookie, Value: "not-a-session"})
	rec := do(e.h.handleLogout, out)
	if c := cookieNamed(rec, sessionCookie); c == nil || c.Value != "" {
		t.Errorf("sign-out didn't clear the cookie: %+v", c)
	}
}

func TestCovPrefsCookies(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest("GET", "/", nil)
	if p := readPrefs(r); p != (uiPrefs{Theme: "system", Mode: "auto", TextSize: 100}) {
		t.Errorf("defaults = %+v", p)
	}
	theme := themeIDs[len(themeIDs)-1]
	for _, c := range []*http.Cookie{{Name: themeCookie, Value: theme}, {Name: modeCookie, Value: "dark"}, {Name: "psmith_text", Value: "125"}, {Name: "psmith_turns", Value: "1"}} {
		r.AddCookie(c)
	}
	p := readPrefs(r)
	if p != (uiPrefs{Theme: theme, Mode: "dark", TextSize: 125, TurnDetails: true}) {
		t.Errorf("from cookies = %+v", p)
	}
	if zoomStyle(p) != "zoom:1.25" || zoomStyle(uiPrefs{TextSize: 100}) != "" {
		t.Errorf("zoomStyle = %q", zoomStyle(p))
	}
	junk := httptest.NewRequest("GET", "/", nil)
	for _, c := range []*http.Cookie{{Name: themeCookie, Value: "no-such-theme"}, {Name: modeCookie, Value: "sepia"}, {Name: "psmith_text", Value: "400"}, {Name: "psmith_turns", Value: "0"}} {
		junk.AddCookie(c)
	}
	if p := readPrefs(junk); p != (uiPrefs{Theme: "system", Mode: "auto", TextSize: 100}) {
		t.Errorf("out-of-range cookies changed the prefs: %+v", p)
	}

	h := New(Deps{})
	post := func(fn http.HandlerFunc, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		return do(fn, r)
	}
	rec := post(h.handleAppearance, url.Values{"theme": {theme}, "mode": {"light"}}, map[string]string{"Referer": "/c/abc"})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/c/abc" {
		t.Errorf("appearance = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if c := cookieNamed(rec, themeCookie); c == nil || c.Value != theme || !c.HttpOnly {
		t.Errorf("theme cookie = %+v", c)
	}
	if c := cookieNamed(rec, modeCookie); c == nil || c.Value != "light" {
		t.Errorf("mode cookie = %+v", c)
	}
	rec = post(h.handleAppearance, url.Values{"theme": {"no-such-theme"}, "mode": {"sepia"}}, nil)
	if rec.Header().Get("Location") != "/settings/appearance" || len(rec.Result().Cookies()) != 0 {
		t.Errorf("unknown values set cookies or went to %q", rec.Header().Get("Location"))
	}
	if rec := post(h.handleAppearance, url.Values{"mode": {"dark"}}, map[string]string{"HX-Request": "true"}); rec.Code != http.StatusNoContent || cookieNamed(rec, modeCookie) == nil {
		t.Errorf("htmx appearance = %d", rec.Code)
	}

	rec = post(h.handleDisplayPrefs, url.Values{"turn_details": {"false"}, "text_size": {"110"}}, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusNoContent || cookieNamed(rec, turnsCookie).Value != "0" || cookieNamed(rec, textSizeCookie).Value != "110" {
		t.Errorf("htmx display prefs = %d %v", rec.Code, rec.Result().Cookies())
	}
	if rec := post(h.handleDisplayPrefs, url.Values{"text_size": {"900"}}, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("text size out of range = %d", rec.Code)
	}
}

func TestCovEventsBridge(t *testing.T) {
	t.Parallel()
	uid := uuid.New()
	base := auth.ContextWithUser(context.Background(), auth.User{ID: uid, Username: "u"})

	if rec := do(New(Deps{}).handleEvents, httptest.NewRequest("GET", "/events", nil).WithContext(base)); rec.Code != http.StatusNotFound {
		t.Errorf("events with no bus = %d", rec.Code)
	}
	bus := events.New(slog.Default())
	h := New(Deps{Bus: bus})
	w := &plainWriter{h: http.Header{}}
	h.handleEvents(w, httptest.NewRequest("GET", "/events", nil).WithContext(base))
	if w.code != http.StatusInternalServerError {
		t.Errorf("events to a writer that can't flush = %d", w.code)
	}

	ctx, cancel := context.WithCancel(base)
	defer cancel()
	rec := &syncRecorder{h: http.Header{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.handleEvents(rec, httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
	}()
	// Publish only reaches a subscriber that has registered.
	for bus.SubscriberCount(uid) == 0 {
		time.Sleep(time.Millisecond)
	}
	conv, prov, prof := uuid.New(), uuid.New(), uuid.New()
	bus.Publish(events.Event{Type: events.ProfileChanged, UserID: uuid.New(), Profile: events.ProfilePayload{ProfileID: uuid.New()}})
	bus.Publish(events.Event{Type: events.ConversationChanged, UserID: uid, Conversation: events.ConversationPayload{ConversationID: conv}})
	bus.Publish(events.Event{Type: events.ProviderChanged, UserID: uid, Provider: events.ProviderPayload{ProviderID: prov}})
	bus.Publish(events.Event{Type: events.ProfileChanged, UserID: uid, Profile: events.ProfilePayload{ProfileID: prof}})
	for !strings.Contains(rec.String(), prof.String()) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	got := sseEvents(rec.String())
	want := [][2]string{
		{"conversation-changed", conv.String()}, {"conversation-changed-" + conv.String(), conv.String()},
		{"provider-changed", prov.String()}, {"profile-changed", prof.String()},
	}
	if len(got) != len(want) {
		t.Fatalf("events = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %v, want %v", i, got[i], want[i])
		}
	}
}
