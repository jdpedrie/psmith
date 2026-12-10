package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/modelmeta/modelmetatest"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/store"
)

func (e setbEnv) malformed(fn http.HandlerFunc, path map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/", strings.NewReader("a=%zz")).WithContext(e.ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range path {
		req.SetPathValue(k, v)
	}
	return do(fn, req)
}

func (e setbEnv) pluginNames(id string) string {
	var names []string
	for _, p := range e.h.profilePlugins(e.ctx, id) {
		n := p.GetPluginName()
		if p.GetDisabled() {
			n += "(off)"
		}
		names = append(names, n)
	}
	return strings.Join(names, ",")
}

func TestCovSetbProfilePagesNeedTheProfile(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	id := e.profile(t, "Demo", "")
	gone := map[string]string{"id": uuid.NewString()}
	here := map[string]string{"id": id}
	posts := map[string]http.HandlerFunc{
		"update": e.h.handleProfileUpdate, "models save": e.h.handleProfileModelsSave, "plugins save": e.h.handlePluginsSave,
		"plugin add": e.h.handlePluginAdd, "plugin remove": e.h.handlePluginRemove, "plugin move": e.h.handlePluginMove,
	}
	for name, fn := range posts {
		if rec := e.post(fn, "/", gone, url.Values{"name": {"x"}}); rec.Code != http.StatusNotFound {
			t.Errorf("%s on a missing profile = %d", name, rec.Code)
		}
		if rec := e.malformed(fn, here); rec.Code != http.StatusBadRequest {
			t.Errorf("%s with a malformed form = %d", name, rec.Code)
		}
	}
	for name, fn := range map[string]http.HandlerFunc{
		"edit": e.h.handleProfileEdit, "models": e.h.handleProfileModels, "plugins": e.h.handlePluginsPage,
		"share": e.h.handleProfileShare, "export": e.h.handleProfileExport,
	} {
		if rec := e.get(fn, "/", gone); rec.Code != http.StatusNotFound && rec.Code != http.StatusBadRequest {
			t.Errorf("%s of a missing profile = %d", name, rec.Code)
		}
	}
	for name, fn := range map[string]http.HandlerFunc{
		"create": e.h.handleProfileCreate, "speech save": e.h.handleSpeechSave, "embedder save": e.h.handleEmbedderSave,
		"langfuse save": e.h.handleLangfuseSave, "mcp save": e.h.handleMCPServerSave,
	} {
		if rec := e.malformed(fn, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s with a malformed form = %d", name, rec.Code)
		}
	}
	if rec := e.malformed(e.h.handleGlobalPluginConfigSave, map[string]string{"name": "brave_search"}); rec.Code != http.StatusBadRequest {
		t.Errorf("global plugin save with a malformed form = %d", rec.Code)
	}
	if rec := e.post(e.h.handleGlobalPluginConfigSave, "/", map[string]string{"name": "no_such_plugin"}, url.Values{}); rec.Code != http.StatusNotFound {
		t.Errorf("global save of an unknown plugin = %d", rec.Code)
	}
	if rec := e.post(e.h.handlePluginAdd, "/", here, url.Values{}); rec.Code != http.StatusBadRequest {
		t.Errorf("add with no plugin named = %d", rec.Code)
	}
	if got := e.load(t, id).GetName(); got != "Demo" {
		t.Errorf("a refused request renamed the profile to %q", got)
	}
}

func TestCovSetbProfileCreate(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	first := e.profile(t, "First", "")
	if rec := e.post(e.h.handleProfileMakeDefault, "/", map[string]string{"id": first}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("make default = %d", rec.Code)
	}

	// No name: the form comes back with everything typed and the reason.
	body := e.shown(t, e.post(e.h.handleProfileCreate, "/", nil, url.Values{
		"name": {"  "}, "description": {"typed description"}, "system_message": {"typed prompt"}, "favorite": {"true"},
	}))
	for _, want := range []string{"A profile needs a name.", "typed description", "typed prompt", "First is the default now."} {
		if !strings.Contains(body, want) {
			t.Errorf("refused create missing %q", want)
		}
	}
	body = e.shown(t, e.post(e.h.handleProfileCreate, "/", nil, url.Values{"name": {"Both"}, "default": {"true"}, "parent_only": {"true"}}))
	if !strings.Contains(body, "A parent-only profile can&#39;t be the default.") {
		t.Error("parent-only default wasn't refused with its reason")
	}
	body = e.shown(t, e.post(e.h.handleProfileCreate, "/", nil, url.Values{"name": {"Orphan"}, "parent": {uuid.NewString()}}))
	if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `value="Orphan"`) {
		t.Error("a create the service refused lost the name or the alert")
	}
	if n := countProfiles(t, e); n != 1 {
		t.Fatalf("refused creates stored profiles: %d", n)
	}

	rec := e.post(e.h.handleProfileCreate, "/", nil, url.Values{
		"name": {"Tutor"}, "first_message": {" Ahoy "}, "welcome_message": {" Welcome aboard "}, "system_message": {"Be a pirate."},
	})
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/settings/profiles/") {
		t.Fatalf("create = %d %q", rec.Code, loc)
	}
	p := e.load(t, strings.TrimPrefix(loc, "/settings/profiles/"))
	if p.GetDefaultUserMessage() != "Ahoy" || p.GetWelcomeMessage() != "Welcome aboard" || p.GetSystemMessage() != "Be a pirate." {
		t.Errorf("created = first %q welcome %q system %q", p.GetDefaultUserMessage(), p.GetWelcomeMessage(), p.GetSystemMessage())
	}

	// The new-profile page names the current default; a child's prompt note
	// names its parent.
	page := wantStatus(t, e.get(e.h.handleProfileNew, "/settings/profiles/new?parent="+first, nil), http.StatusOK)
	if !strings.Contains(page, "First is the default now.") {
		t.Error("new-profile page doesn't name the current default")
	}
	kid := e.profile(t, "Kid", first)
	page = wantStatus(t, e.get(e.h.handleProfileEdit, "/", map[string]string{"id": kid}), http.StatusOK)
	if !strings.Contains(page, "Replaces First&#39;s prompt.") || !strings.Contains(page, "First is the default now.") {
		t.Error("child profile's General tab doesn't name its parent or the default")
	}
}

func TestCovSetbProfileUpdateRefusals(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	id := e.profile(t, "Demo", "")
	here := map[string]string{"id": id}
	for want, form := range map[string]url.Values{
		"A profile needs a name.":                         {"name": {" "}, "description": {"kept text"}},
		"A parent-only profile can&#39;t be the default.": {"name": {"Demo"}, "default": {"true"}, "parent_only": {"true"}, "description": {"kept text"}},
	} {
		body := e.shown(t, e.post(e.h.handleProfileUpdate, "/", here, form))
		if !strings.Contains(body, want) || !strings.Contains(body, "kept text") {
			t.Errorf("refused update missing %q or what was typed", want)
		}
	}
	if got := e.load(t, id); got.GetName() != "Demo" || got.GetDescription() != "" {
		t.Errorf("a refused update wrote %q / %q", got.GetName(), got.GetDescription())
	}
	// A parent that doesn't exist is refused by the service; the page keeps
	// the typed name with the reason.
	body := e.shown(t, e.post(e.h.handleProfileUpdate, "/", here, url.Values{"name": {"Demo"}, "parent": {uuid.NewString()}}))
	if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `value="Demo"`) {
		t.Error("service refusal lost the alert or the typed name")
	}
	if got := e.load(t, id).GetParentProfileId(); got != "" {
		t.Errorf("a refused update set the parent to %q", got)
	}

	// Making it the default, then clearing that, both go through the save.
	wantStatus(t, e.post(e.h.handleProfileUpdate, "/", here, url.Values{"name": {"Demo"}, "default": {"true"}}), http.StatusSeeOther)
	if !e.load(t, id).GetIsDefault() {
		t.Fatal("save with default on didn't make it the default")
	}
	wantStatus(t, e.post(e.h.handleProfileUpdate, "/", here, url.Values{"name": {"Demo"}}), http.StatusSeeOther)
	if e.load(t, id).GetIsDefault() {
		t.Error("save with default off left it the default")
	}

	body = e.shown(t, e.post(e.h.handleProfileMakeDefault, "/", map[string]string{"id": uuid.NewString()}, nil))
	if !strings.Contains(body, `role="alert"`) {
		t.Error("making a missing profile the default showed no error on the list")
	}
	if rec := e.get(e.h.handleProfiles, "/settings/profiles?fragment=prow-"+uuid.NewString(), nil); rec.Code != http.StatusNotFound {
		t.Errorf("row fragment of a missing profile = %d", rec.Code)
	}
}

// The Plugins tab refuses JSON that doesn't parse, whichever of its buttons
// posted the form, and leaves the stored pipeline alone.
func TestCovSetbPluginsTabRefusals(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	id := e.profile(t, "Demo", "")
	here := map[string]string{"id": id}
	wantStatus(t, e.post(e.h.handlePluginAdd, "/", here, url.Values{"plugin_name": {"basic_grounding"}}), http.StatusSeeOther)

	badJSON := url.Values{"pname_0": {"mystery_plugin"}, "pconfig_0": {"{not json"}, "plugin_name": {"memory"}, "remove": {"basic_grounding"}, "move": {"up:basic_grounding"}}
	unknown := url.Values{"pname_0": {"mystery_plugin"}, "pconfig_0": {"  "}, "plugin_name": {"memory"}, "remove": {"x"}, "move": {"up:x"}}
	for name, fn := range map[string]http.HandlerFunc{
		"save": e.h.handlePluginsSave, "add": e.h.handlePluginAdd, "remove": e.h.handlePluginRemove, "move": e.h.handlePluginMove,
	} {
		body := e.shown(t, e.post(fn, "/", here, badJSON))
		if !strings.Contains(body, "The config for mystery_plugin is not valid JSON.") {
			t.Errorf("%s with bad JSON didn't say so", name)
		}
		// A plugin the server doesn't have is refused by the service.
		body = e.shown(t, e.post(fn, "/", here, unknown))
		if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, "mystery_plugin") {
			t.Errorf("%s with an unknown plugin showed no reason", name)
		}
	}
	if got := e.pluginNames(id); got != "basic_grounding" {
		t.Errorf("pipeline after the refused posts = %q", got)
	}
}

func TestCovSetbPluginsTabKeepsOffRowsAndStoredConfig(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	parent := e.profile(t, "Parent", "")
	kid := e.profile(t, "Kid", parent)
	wantStatus(t, e.post(e.h.handlePluginAdd, "/", map[string]string{"id": parent}, url.Values{"plugin_name": {"basic_grounding"}}), http.StatusSeeOther)
	here := map[string]string{"id": kid}
	// Kid switches the inherited plugin off and attaches its own.
	wantStatus(t, e.post(e.h.handlePluginsSave, "/", here, url.Values{
		"inh_name_0": {"basic_grounding"}, "inh_on_0": {"false"},
		"pname_0": {"memory"}, "p0_cfg_default_count": {"7"},
	}), http.StatusSeeOther)
	if got := e.pluginNames(kid); got != "memory,basic_grounding(off)" {
		t.Fatalf("after save = %q", got)
	}
	// The parent drops the plugin; Kid's off row is no longer on the tab, and a
	// save that doesn't mention it keeps it for when a parent brings it back.
	wantStatus(t, e.post(e.h.handlePluginRemove, "/", map[string]string{"id": parent}, url.Values{"remove": {"basic_grounding"}}), http.StatusSeeOther)
	page := wantStatus(t, e.get(e.h.handlePluginsPage, "/", here), http.StatusOK)
	if strings.Contains(page, "inh_name_0") {
		t.Fatal("Kid still lists an inherited plugin after the parent dropped it")
	}
	wantStatus(t, e.post(e.h.handlePluginsSave, "/", here, url.Values{"pname_0": {"memory"}, "p0_cfg_default_count": {"9"}}), http.StatusSeeOther)
	if got := e.pluginNames(kid); got != "memory,basic_grounding(off)" {
		t.Errorf("after the second save = %q, want the off row kept", got)
	}
	for _, p := range e.h.profilePlugins(e.ctx, kid) {
		if p.GetPluginName() == "memory" && !strings.Contains(string(p.GetConfig()), `"default_count":9`) {
			t.Errorf("memory config = %s", p.GetConfig())
		}
	}
	if got := e.h.currentPlugins(httptest.NewRequest("GET", "/", nil).WithContext(e.ctx), kid); len(got) != 2 {
		t.Errorf("currentPlugins = %d rows", len(got))
	}
}

func TestCovSetbSpeech(t *testing.T) {
	t.Parallel()
	e := newSetbEnv(t)
	e.h.models = modelproviders.NewService(e.q, modelmetatest.Offline(), crypto.Nop{}, slog.Default())
	pid, _ := uuid.NewV7()
	if _, err := e.q.CreateUserModelProvider(e.ctx, store.CreateUserModelProviderParams{ID: pid, UserID: e.uid, Type: "openai-compatible", Label: "Voice box", ConfigEncrypted: []byte(`{"api_key":"k","base_url":"http://127.0.0.1:1/v1"}`)}); err != nil {
		t.Fatal(err)
	}

	page := wantStatus(t, e.get(e.h.handleSpeech, "/settings/speech", nil), http.StatusOK)
	if !strings.Contains(page, "Voice box") {
		t.Fatal("speech page doesn't offer the account's provider for its key")
	}

	// A kind this server has no driver for is refused; the page keeps what
	// was typed and counts it as unsaved.
	body := e.shown(t, e.post(e.h.handleSpeechSave, "/", nil, url.Values{
		"kind": {"no_such_engine"}, "voice": {"typed-voice"}, "model": {"typed-model"}, "speed": {"1.5"}, "base_url": {"http://typed.test"},
	}))
	for _, want := range []string{`class="result bad"`, `value="typed-voice"`, `value="typed-model"`, `value="http://typed.test"`, "1.5"} {
		if !strings.Contains(body, want) {
			t.Errorf("refused speech save missing %s", want)
		}
	}
	if c := speechConfig(t, e); c.GetVoice() != "" {
		t.Errorf("a refused save stored voice %q", c.GetVoice())
	}

	body = e.shown(t, e.post(e.h.handleSpeechTest, "/", nil, nil))
	if !strings.Contains(body, "On-device speech needs nothing from this server.") {
		t.Errorf("on-device test result missing")
	}
}

func TestCovSetbPureCopy(t *testing.T) {
	t.Parallel()
	nested := []sbOpt{{Value: "", Label: "Inherit"}, {Group: "Anthropic", Items: []sbOpt{{Value: "p|m", Label: "Opus", Selected: true}}}}
	if selectedValue(nested) != "p|m" || sbSelectedLabel(nested) != "Opus" {
		t.Errorf("selected in a group = %q %q", selectedValue(nested), sbSelectedLabel(nested))
	}
	if selectedValue(nil) != "" || sbSelectedLabel(nil) != "" {
		t.Error("selection from no options isn't empty")
	}
	groups := []modelGroup{{Provider: "Anthropic", Models: []modelVM{{Value: "p|m", Label: "Opus"}}}}
	for value, want := range map[string]string{"": "", "p|m": "Opus", "p|gone-model": "gone-model", "bare": "bare"} {
		if got := modelName(groups, value); got != want {
			t.Errorf("modelName(%q) = %q, want %q", value, got, want)
		}
	}
	// A stored model that's no longer on still shows, selected.
	opts := modelSelectOpts(groups, "Inherit", "p|gone-model")
	if last := opts[len(opts)-1]; last.Value != "p|gone-model" || !last.Selected || last.Label != "gone-model" {
		t.Errorf("stale model option = %+v", last)
	}
	if inheritLabel("Haiku", "None") != "Inherit (Haiku)" || inheritLabel("", "None") != "None" {
		t.Error("inheritLabel is wrong")
	}
	now := time.Date(2026, time.March, 10, 12, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{
		20 * time.Second: "just now · 11:59",
		4 * time.Minute:  "4 min ago · 11:56",
		3 * time.Hour:    "3 h ago · 09:00",
		48 * time.Hour:   "Mar 8, 12:00",
	} {
		if got := agoLabel(now, now.Add(-d)); got != want {
			t.Errorf("agoLabel(%v) = %q, want %q", d, got, want)
		}
	}
	if got := sortedKeys(map[string]bool{"b": true, "a": true}); strings.Join(got, "") != "ab" {
		t.Errorf("sortedKeys = %v", got)
	}
	if thousands(-1234567) != "-1,234,567" {
		t.Errorf("thousands = %q", thousands(-1234567))
	}

	if got := defaultDetail(profileGeneralVM{DefaultName: "Demo"}); got != "New conversations start here. Demo is the default now." {
		t.Errorf("defaultDetail = %q", got)
	}
	if got := defaultDetail(profileGeneralVM{DefaultName: "Demo", IsDefault: true}); got != "New conversations start here." {
		t.Errorf("defaultDetail for the default = %q", got)
	}
	share := profileShareVM{Head: profileHeadVM{Name: "Kid", ParentName: "Parent"}, ChainLen: 2}
	if got := chainLabel(share); got != "Kid and Parent, as two profiles" {
		t.Errorf("chainLabel = %q", got)
	}
	share.ChainLen = 4
	if got := chainLabel(share); got != "Kid and the 3 profiles above it, as 4 profiles" {
		t.Errorf("chainLabel for a long chain = %q", got)
	}
	if importHome("") != "/settings/profiles/import" || importHome("abc") != "/settings/profiles/abc/share" {
		t.Error("importHome is wrong")
	}

	if article("API key") != "an" || article("token") != "a" || article("") != "a" {
		t.Error("article is wrong")
	}
	typ := &psmithv1.PluginType{Name: "demo", ConfigFields: []*psmithv1.ConfigField{
		{Name: "api_key", Display: "API key", Global: true, Required: true},
		{Name: "region", Display: "Region", Global: true, Required: true},
		{Name: "extra", Global: true},
	}}
	for cfg, want := range map[string]string{
		`{"api_key":"k","region":"eu"}`: "",
		`{"region":"eu"}`:               "Needs an API key",
		`{"api_key":"k","region":""}`:   "Needs a Region",
		`{}`:                            "Needs setup",
	} {
		if got := globalNeeds(typ, []byte(cfg)); got != want {
			t.Errorf("globalNeeds(%s) = %q, want %q", cfg, got, want)
		}
	}
}

func TestCovSetbFailureWording(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"":                          "Test failed. No reason given.",
		"context deadline exceeded": "Test failed. It didn't answer in time.",
		`Get "https://lf.example.test/api": tls: failed to verify certificate`: "Test failed. The TLS certificate at lf.example.test wasn't accepted.",
		"langfuse credentials are incomplete":                                  "Test failed. It needs both keys.",
		"returned 422 unprocessable":                                           "Test failed. Langfuse refused the request (HTTP 422).",
		"something nobody has seen":                                            "Test failed.",
	} {
		got := testFailed(0, raw, "Langfuse")
		if got.OK || got.Message != want {
			t.Errorf("testFailed(%q) = %q, want %q", raw, got.Message, want)
		}
	}
	if got := testFailed(1500, "status 503", "Langfuse"); got.Message != "Test failed after 1500 ms. Langfuse had an error (HTTP 503)." {
		t.Errorf("timed failure = %q", got.Message)
	}
}

func TestCovMCPCopy(t *testing.T) {
	t.Parallel()
	stdio := mcpServerVM{Transport: "stdio", Command: "npx", Args: "  -y   firecrawl-mcp "}
	if got := mcpServerSummary(stdio); got != "stdio · npx -y firecrawl-mcp" {
		t.Errorf("stdio summary = %q", got)
	}
	if got := stdioCommand(stdio); got != "npx -y firecrawl-mcp" {
		t.Errorf("stdio command = %q", got)
	}
	if got := mcpServerSummary(mcpServerVM{Transport: "inproc", Command: "files"}); got != "in-process · files" {
		t.Errorf("in-process summary = %q", got)
	}
	if got := mcpServerSummary(mcpServerVM{Transport: "http", URL: "https://mcp.example.test"}); got != "http · https://mcp.example.test" {
		t.Errorf("http summary = %q", got)
	}
	if !strings.HasPrefix(secretNote(stdio), "The environment is write-only") || !strings.HasPrefix(secretNote(mcpServerVM{Transport: "http"}), "Headers are write-only") {
		t.Error("secretNote names the wrong secret")
	}
	for tr, want := range map[string]string{"http": "HTTP", "inproc": "In-process", "stdio": "Stdio", "": "Stdio"} {
		if got := transportLabel(tr); got != want {
			t.Errorf("transportLabel(%q) = %q", tr, got)
		}
	}
	if shortErr("exit status 1: KEY is not set") != "exit status 1" || shortErr("plain") != "plain" {
		t.Error("shortErr is wrong")
	}
}
