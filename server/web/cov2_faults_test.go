package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/modelmeta"
)

// Each test here breaks one thing in its own database and checks the page
// answers with a server error, or with the reason on the page it came from,
// and that nothing was stored.

func TestCov2ProfilesUnreadable(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	id := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Demo"})
	w.hideTable(t, "profiles")
	here := map[string]string{"id": id}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"list":         w.get(w.h.handleProfiles, "/settings/profiles", nil),
		"new":          w.get(w.h.handleProfileNew, "/settings/profiles/new", nil),
		"edit":         w.get(w.h.handleProfileEdit, "/", here),
		"models":       w.get(w.h.handleProfileModels, "/", here),
		"share":        w.get(w.h.handleProfileShare, "/", here),
		"plugins":      w.get(w.h.handlePluginsPage, "/", here),
		"update":       w.post(w.h.handleProfileUpdate, "/", here, url.Values{"name": {"x"}}),
		"create blank": w.post(w.h.handleProfileCreate, "/", nil, url.Values{"name": {""}}),
	} {
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s with profiles unreadable = %d, want 500", name, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	w.h.renderProfileGeneralErr(rec, httptest.NewRequest("POST", "/", nil).WithContext(w.ctx), id, "the default wasn't set")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "the default wasn't set") {
		t.Errorf("general tab error with no profile to draw = %d %q", rec.Code, rec.Body.String())
	}
	inUse := connect.NewError(connect.CodeFailedPrecondition, context.Canceled)
	if got := w.h.deleteRefusal(w.ctx, id, inUse); got != "This profile is still in use, so it can't be deleted." {
		t.Errorf("refusal with the list unreadable = %q", got)
	}
	if cards := w.h.profileCards(w.ctx, w.h.profileIndex(w.ctx), nil); len(cards) != 0 {
		t.Errorf("profile cards = %v", cards)
	}
}

func TestCov2MCPServersUnreadable(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	w.hideTable(t, "user_mcp_servers")
	here := map[string]string{"id": uuid.NewString()}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"list":   w.get(w.h.handleMCPServers, "/settings/mcp-servers", nil),
		"detail": w.get(w.h.handleMCPServerDetail, "/", here),
		"edit":   w.get(w.h.handleMCPServerEdit, "/", here),
	} {
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s with servers unreadable = %d, want 500", name, rec.Code)
		}
	}
	// Each server is a plugin type, so the Plugins page can't list its types.
	wantStatus(t, w.get(w.h.handleGlobalPlugins, "/settings/plugins", nil), http.StatusInternalServerError)
}

func TestCov2MCPServerPagesAndRefusals(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	mustContain(t, wantStatus(t, w.get(w.h.handleMCPServerNew, "/settings/mcp-servers/new", nil), http.StatusOK),
		`action="/settings/mcp-servers"`, `name="transport"`)

	gone := map[string]string{"id": uuid.NewString()}
	for name, fn := range map[string]http.HandlerFunc{"detail": w.h.handleMCPServerDetail, "edit": w.h.handleMCPServerEdit} {
		if rec := w.get(fn, "/", gone); rec.Code != http.StatusNotFound {
			t.Errorf("%s of a server that isn't there = %d", name, rec.Code)
		}
	}
	if got := w.h.testMCPServer(w.ctx, gone["id"]); got.OK || got.Err == "" {
		t.Errorf("test of a server that isn't there = %+v", got)
	}
	rec := w.post(w.h.handleMCPServerDelete, "/", gone, nil)
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/settings/mcp-servers/"+gone["id"]+"?error=") {
		t.Errorf("delete of a server that isn't there = %d %q", rec.Code, loc)
	}

	headers := "Authorization: Bearer s3cret"
	created, err := w.prof.UpsertMCPServer(w.ctx, connect.NewRequest(&psmithv1.UpsertMCPServerRequest{
		Name: "Crawler", Transport: "http", Url: "http://127.0.0.1:1/rpc", Headers: &headers,
	}))
	if err != nil {
		t.Fatalf("UpsertMCPServer: %v", err)
	}
	id := created.Msg.GetServer().GetId()
	here := map[string]string{"id": id}

	// A refused edit comes back on the edit form, still saying the stored
	// headers are kept.
	body := w.shown(t, w.post(w.h.handleMCPServerSave, "/", nil, url.Values{"id": {id}, "name": {""}, "transport": {"http"}, "url": {"http://127.0.0.1:1/rpc"}}))
	mustContain(t, body, `role="alert"`, "Type new headers to replace the stored ones.")
	stored, err := w.h.listMCPServers(w.ctx)
	if err != nil || len(stored) != 1 || stored[0].GetName() != "Crawler" {
		t.Fatalf("a refused edit changed the server: %v %v", stored, err)
	}

	// A failed delete lands back on the detail page with its reason shown.
	body = wantStatus(t, w.get(w.h.handleMCPServerDetail, "/settings/mcp-servers/"+id+"?error=still+attached", here), http.StatusOK)
	mustContain(t, body, "still attached", "Crawler")

	// A server that doesn't answer is listed on the Plugins page as failing.
	mustContain(t, wantStatus(t, w.get(w.h.handleGlobalPlugins, "/settings/plugins", nil), http.StatusOK), "Crawler", "Failing · ")
}

func TestCov2IntegrationsUnreadable(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		table string
		calls func(w cov2World) map[string]*httptest.ResponseRecorder
	}{
		"langfuse": {"user_langfuse_config", func(w cov2World) map[string]*httptest.ResponseRecorder {
			return map[string]*httptest.ResponseRecorder{
				"page": w.get(w.h.handleLangfuse, "/settings/langfuse", nil),
				"test": w.post(w.h.handleLangfuseTest, "/settings/langfuse/test", nil, nil),
			}
		}},
		"speech": {"user_tts_config", func(w cov2World) map[string]*httptest.ResponseRecorder {
			return map[string]*httptest.ResponseRecorder{"page": w.get(w.h.handleSpeech, "/settings/speech", nil)}
		}},
		"embedder": {"user_embedder_config", func(w cov2World) map[string]*httptest.ResponseRecorder {
			return map[string]*httptest.ResponseRecorder{
				"page": w.get(w.h.handleEmbedder, "/settings/embedder", nil),
				"test": w.post(w.h.handleEmbedderTest, "/settings/embedder/test", nil, nil),
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCov2World(t)
			w.hideTable(t, c.table)
			for call, rec := range c.calls(w) {
				if rec.Code != http.StatusInternalServerError {
					t.Errorf("%s with %s unreadable = %d, want 500", call, c.table, rec.Code)
				}
			}
		})
	}
}

// A delete or switch-off the database refuses is reported on the page, and
// the config it would have removed is still there.
func TestCov2IntegrationWritesRefused(t *testing.T) {
	t.Parallel()
	t.Run("langfuse", func(t *testing.T) {
		t.Parallel()
		w := newCov2World(t)
		wantStatus(t, w.post(w.h.handleLangfuseSave, "/", nil, url.Values{"enabled": {"true"}, "host": {"https://lf.example"}, "public_key": {"pk-1"}, "secret_key": {"sk-1"}}), http.StatusSeeOther)
		w.failWrites(t, "user_langfuse_config", cov2AllWrites, "")
		mustContain(t, w.shown(t, w.post(w.h.handleLangfuseDelete, "/", nil, nil)), "cov: injected write fault")
		if n := w.count(t, `SELECT count(*) FROM user_langfuse_config`); n != 1 {
			t.Errorf("langfuse configs after a refused delete = %d", n)
		}
	})
	t.Run("speech", func(t *testing.T) {
		t.Parallel()
		w := newCov2World(t)
		wantStatus(t, w.post(w.h.handleSpeechSave, "/", nil, url.Values{"kind": {"apple_local"}, "voice": {"alloy"}, "api_key": {"sk-1"}}), http.StatusSeeOther)
		w.failWrites(t, "user_tts_config", cov2AllWrites, "")
		mustContain(t, w.shown(t, w.post(w.h.handleSpeechDelete, "/", nil, nil)), "cov: injected write fault")
		mustContain(t, w.shown(t, w.post(w.h.handleSpeechKeyDelete, "/", nil, nil)), "cov: injected write fault")
		resp, err := w.h.speech.GetSpeechConfig(w.ctx, connect.NewRequest(&psmithv1.GetSpeechConfigRequest{}))
		if err != nil || !resp.Msg.GetConfig().GetApiKeySet() || resp.Msg.GetConfig().GetVoice() != "alloy" {
			t.Errorf("speech config after refused deletes = %v (%v)", resp.Msg.GetConfig(), err)
		}
	})
	t.Run("embedder", func(t *testing.T) {
		t.Parallel()
		w := newCov2World(t)
		wantStatus(t, w.post(w.h.handleEmbedderSave, "/", nil, url.Values{
			"enabled": {"true"}, "type": {"openai"}, "base_url": {"http://127.0.0.1:1/v1"}, "model": {"m"}, "dimensions": {"8"}, "api_key": {"sk-x"},
		}), http.StatusSeeOther)
		w.failWrites(t, "user_embedder_config", cov2AllWrites, "")
		mustContain(t, w.shown(t, w.post(w.h.handleEmbedderDelete, "/", nil, nil)), "cov: injected write fault")
		mustContain(t, w.shown(t, w.post(w.h.handleEmbedderStoredOff, "/", nil, nil)), "cov: injected write fault")
		if n := w.count(t, `SELECT count(*) FROM user_embedder_config WHERE enabled`); n != 1 {
			t.Errorf("enabled embedder configs after refused writes = %d", n)
		}
	})
}

// The test buttons report a provider that answers.
func TestCov2IntegrationTestsThatPass(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	var embedCalls, traceCalls int
	up := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			embedCalls++
			_ = json.NewEncoder(rw).Encode(map[string]any{"object": "list", "model": "m", "data": []map[string]any{
				{"object": "embedding", "index": 0, "embedding": []float64{0.1, 0.2, 0.3, 0.4}},
			}})
			return
		}
		traceCalls++
		rw.WriteHeader(http.StatusMultiStatus)
		_, _ = rw.Write([]byte(`{"successes":[],"errors":[]}`))
	}))
	t.Cleanup(up.Close)

	wantStatus(t, w.post(w.h.handleEmbedderSave, "/", nil, url.Values{
		"enabled": {"true"}, "type": {"openai"}, "base_url": {up.URL + "/v1"}, "model": {"m"}, "dimensions": {"4"}, "api_key": {"sk-x"},
	}), http.StatusSeeOther)
	mustContain(t, w.shown(t, w.post(w.h.handleEmbedderTest, "/", nil, nil)), "Embedded a test phrase in ")
	if embedCalls != 1 {
		t.Errorf("embedding requests = %d, want 1", embedCalls)
	}

	wantStatus(t, w.post(w.h.handleLangfuseSave, "/", nil, url.Values{"enabled": {"true"}, "host": {up.URL}, "public_key": {"pk-1"}, "secret_key": {"sk-1"}}), http.StatusSeeOther)
	mustContain(t, w.shown(t, w.post(w.h.handleLangfuseTest, "/", nil, nil)), "Test trace sent in ")
	if traceCalls != 1 {
		t.Errorf("trace requests = %d, want 1", traceCalls)
	}
}

func TestCov2GlobalPluginSaveRefused(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	w.failWrites(t, "user_plugin_settings", cov2AllWrites, "")
	body := w.shown(t, w.post(w.h.handleGlobalPluginConfigSave, "/", map[string]string{"name": "brave_search"}, url.Values{"f.api_key": {"BSA-1"}}))
	mustContain(t, body, "cov: injected write fault")
	if n := w.count(t, `SELECT count(*) FROM user_plugin_settings`); n != 0 {
		t.Errorf("plugin settings stored after a refused save = %d", n)
	}
}

func TestCov2ProvidersAndUsersUnreadable(t *testing.T) {
	t.Parallel()
	t.Run("providers", func(t *testing.T) {
		t.Parallel()
		w := newCov2World(t)
		w.hideTable(t, "user_model_providers")
		if rec := w.sa(t).do("GET", "/settings/providers", nil); rec.Code != http.StatusInternalServerError {
			t.Errorf("providers page = %d, want 500", rec.Code)
		}
	})
	t.Run("users", func(t *testing.T) {
		t.Parallel()
		w := newCov2World(t)
		w.hideTable(t, "users")
		if rec := w.sa(t).do("GET", "/settings/users", nil); rec.Code != http.StatusInternalServerError {
			t.Errorf("users page = %d, want 500", rec.Code)
		}
	})
	t.Run("costs", func(t *testing.T) {
		t.Parallel()
		w := newCov2World(t)
		w.hideTable(t, "cost_events")
		if rec := w.sa(t).do("GET", "/settings/usage", nil); rec.Code != http.StatusInternalServerError {
			t.Errorf("usage page = %d, want 500", rec.Code)
		}
	})
}

func TestCov2UserAdminRefusals(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	gone := "/settings/users/" + uuid.NewString()
	for _, c := range []struct {
		target string
		form   url.Values
	}{
		{gone + "/role", url.Values{"role": {"admin"}}},
		{gone + "/password", url.Values{"password": {""}}},
	} {
		rec := e.do("POST", c.target, c.form)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), w.user.Username) {
			t.Errorf("POST %s = %d, want the users page with the reason", c.target, rec.Code)
		}
	}
	if n := w.count(t, `SELECT count(*) FROM users`); n != 1 {
		t.Errorf("users = %d", n)
	}
}

func TestCov2PreferenceWritesRefused(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	w.failWrites(t, "user_preferences", cov2AllWrites, "")
	for _, c := range []struct {
		target string
		form   url.Values
	}{
		{"/settings/general/warning", url.Values{"warn": {"50000"}}},
		{"/settings/general/cost-warning", url.Values{"mode": {"fixed"}, "value": {"0.25"}}},
	} {
		if rec := e.do("POST", c.target, c.form); rec.Code != http.StatusInternalServerError {
			t.Errorf("POST %s with the write refused = %d, want 500: %s", c.target, rec.Code, rec.Body.String())
		}
	}
	if n := w.count(t, `SELECT count(*) FROM user_preferences`); n != 0 {
		t.Errorf("preferences stored = %d", n)
	}
	if got := w.h.warnTokens(w.ctx); got != 0 {
		t.Errorf("warning level = %d", got)
	}
}

func TestCov2PreferencesUnreadable(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	wantStatus(t, w.sa(t).do("POST", "/settings/general/warning", url.Values{"warn": {"50000"}}), http.StatusSeeOther)
	if got := w.h.warnTokens(w.ctx); got != 50000 {
		t.Fatalf("saved warning level = %d", got)
	}
	w.hideTable(t, "user_preferences")
	if got := w.h.warnTokens(w.ctx); got != 0 {
		t.Errorf("warning level with preferences unreadable = %d", got)
	}
}

func TestCov2PasswordChangeRefusals(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("old-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE users SET password_hash = $1`, string(hash))
	rec := e.do("POST", "/settings/general/password", url.Values{"current": {"old-pass"}, "new": {""}, "confirm": {""}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Enter a new password") {
		t.Errorf("blank new password = %d", rec.Code)
	}
	// A change the database refuses says why, not that the password was wrong.
	w.failWrites(t, "users", "UPDATE", "")
	rec = e.do("POST", "/settings/general/password", url.Values{"current": {"old-pass"}, "new": {"new-pass-1"}, "confirm": {"new-pass-1"}})
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "The current password is wrong") || !strings.Contains(rec.Body.String(), "cov: injected write fault") {
		t.Errorf("refused change = %d", rec.Code)
	}
	if n := w.count(t, `SELECT count(*) FROM users WHERE password_hash = $1`, string(hash)); n != 1 {
		t.Error("a refused change rewrote the password")
	}
}

// Writes to a provider or model the database refuses come back on the page
// with the reason, and nothing changes.
func TestCov2ModelWritesRefused(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	base := "/settings/providers/" + pid
	w.cat.LoadSnapshot(modelmeta.Snapshot{Providers: []modelmeta.ProviderSnapshot{{
		Provider: modelmeta.Provider{ID: "anthropic", Name: "Anthropic"},
		Models:   []modelmeta.ModelSnapshot{{Model: modelmeta.Model{ProviderID: "anthropic", ID: "m-1", DisplayName: "Catalog One", ContextWindow: 200_000}}},
	}}})
	w.failWrites(t, "user_models", cov2AllWrites, "")
	e.mustOK(e.do("POST", base+"/model-op/refresh/m-1", url.Values{}), "Refresh failed: ", "cov: injected write fault")
	for _, c := range []struct {
		target string
		form   url.Values
	}{
		{base + "/models/m-1", url.Values{"display_name": {"Renamed"}}},
		{base + "/model-op/favorite/m-1", url.Values{}},
		{base + "/model-op/disable/m-1", url.Values{}},
		{base + "/model-defaults/m-1", url.Values{"temperature": {"0.4"}}},
		{base + "/add-model", url.Values{"model_id": {"m-2"}, "display_name": {"Two"}}},
	} {
		rec := e.do("POST", c.target, c.form)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "cov: injected write fault") {
			t.Errorf("POST %s with the write refused = %d, want 422 with the reason", c.target, rec.Code)
		}
	}
	if n := w.count(t, `SELECT count(*) FROM user_models WHERE display_name = 'Model One' AND NOT favorite`); n != 1 {
		t.Errorf("the model changed under refused writes (%d match)", n)
	}
}

func TestCov2ProviderWritesRefused(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	e := w.sa(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	base := "/settings/providers/" + pid
	w.failWrites(t, "user_model_providers", cov2AllWrites, "")
	for _, c := range []struct {
		target string
		form   url.Values
	}{
		{base, url.Values{"label": {"Renamed"}, "max_output_tokens": {"2048"}}},
		{base + "/defaults", url.Values{"temperature": {"0.4"}}},
	} {
		rec := e.do("POST", c.target, c.form)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "cov: injected write fault") {
			t.Errorf("POST %s with the write refused = %d, want 422 with the reason", c.target, rec.Code)
		}
	}
	if n := w.count(t, `SELECT count(*) FROM user_model_providers WHERE label = 'Acme' AND default_settings IS NULL`); n != 1 {
		t.Errorf("the provider changed under refused writes (%d match)", n)
	}
}

// With the model list unreadable, pages that only decorate with it still
// open: the conversation, the start page's cards, the picker.
func TestCov2ModelListUnreadable(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t).full(t)
	cov2HideTable(t, f.pool, "user_models")
	if got := f.h.modelPicker(f.ctx, f.convID, "", capsVM{}, nil); got.Total != 0 || len(got.Groups) != 0 || got.ConvID != f.convID {
		t.Errorf("picker = %+v", got)
	}
	if order, models := f.h.enabledModels(f.ctx); len(order) != 0 || len(models) != 0 {
		t.Errorf("enabled models = %v %v", order, models)
	}
	if got := f.h.listModels(f.ctx, ""); got != nil {
		t.Errorf("model list = %v", got)
	}
	if got := f.h.modelGroups(f.ctx); got != nil {
		t.Errorf("model groups = %v", got)
	}
	page := wantStatus(t, do(f.h.handleConversation, f.req("GET", "/c/"+f.convID, nil)), http.StatusOK)
	if strings.Contains(page, "Claude Fake") {
		t.Error("the page names a model it couldn't have read")
	}
}
