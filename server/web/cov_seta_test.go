package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/fakellm"
	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/preferencessvc"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

// covUpstream stands in for everything the provider pages reach over the
// network: the models.dev catalog, Anthropic's model list, and (through
// fakellm) the Messages API.
type covUpstream struct {
	url         string
	fake        *fakellm.Server
	catalogDown atomic.Bool
	modelsDown  atomic.Bool
}

const covCatalogJSON = `{"anthropic":{"id":"anthropic","name":"Anthropic","models":{
"claude-a":{"id":"claude-a","name":"Claude A","limit":{"context":200000,"output":8192},"cost":{"input":3,"output":15},
"tool_call":true,"reasoning":true,"modalities":{"input":["text","image"],"output":["text"]}}}}}`

const covModelsJSON = `{"data":[
{"type":"model","id":"claude-b","display_name":"","created_at":"2025-01-01T00:00:00Z"},
{"type":"model","id":"claude-a","display_name":"Claude A","created_at":"2025-01-01T00:00:00Z"}],
"has_more":false,"first_id":"claude-b","last_id":"claude-a"}`

func newCovUpstream(t *testing.T) *covUpstream {
	t.Helper()
	up := &covUpstream{fake: fakellm.NewServer(t, fakellm.FlavorAnthropic)}
	target, err := url.Parse(up.fake.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	mux := http.NewServeMux()
	mux.HandleFunc("GET /catalog.json", func(w http.ResponseWriter, r *http.Request) {
		if up.catalogDown.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(covCatalogJSON))
	})
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if up.modelsDown.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(covModelsJSON))
	})
	mux.Handle("/", proxy)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	up.url = srv.URL
	return up
}

// newCovSAEnv is newSAEnv with the model catalog read from up, so no test
// here reaches models.dev.
func newCovSAEnv(t *testing.T, admin bool, up *covUpstream) *saEnv {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	cat := modelmeta.NewLiveCatalog(&modelmeta.Fetcher{URL: up.url + "/catalog.json", Client: &http.Client{Timeout: 10 * time.Second}})
	models := modelproviders.NewService(q, cat, crypto.Nop{}, slog.Default())
	h := New(Deps{Queries: q, Auth: auth.NewService(q), Models: models, Preferences: preferencessvc.NewService(q), Logger: slog.Default()})
	ctx := context.Background()
	uid, _ := uuid.NewV7()
	row, err := q.CreateUser(ctx, store.CreateUserParams{ID: uid, Username: "u" + uid.String()[:8], PasswordHash: "x", IsAdmin: admin})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	u := auth.User{ID: row.ID, Username: row.Username, IsAdmin: admin, CreatedAt: row.CreatedAt}
	return &saEnv{t: t, h: h, q: q, user: u, ctx: auth.ContextWithUser(ctx, u), models: models}
}

// malformed posts a body ParseForm rejects.
func (e *saEnv) malformed(target string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest("POST", target, strings.NewReader("a=%zz")).WithContext(e.ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux := http.NewServeMux()
	e.h.mountSettingsAWith(mux, func(next http.HandlerFunc) http.HandlerFunc { return next })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func (e *saEnv) onlyProvider() *psmithv1.UserModelProvider {
	e.t.Helper()
	ps := e.providers()
	if len(ps) != 1 {
		e.t.Fatalf("providers = %d, want 1", len(ps))
	}
	return ps[0]
}

// Adding a provider tests the connection; one that answers opens discovery,
// where the provider's models are listed with what the catalog knows.
func TestCovSetaCreateDiscoverEnable(t *testing.T) {
	t.Parallel()
	up := newCovUpstream(t)
	e := newCovSAEnv(t, true, up)

	rec := e.do("POST", "/settings/providers", url.Values{"t": {"custom"}, "driver": {"anthropic"}, "label": {"Lab"}, "base_url": {up.url}, "api_key": {"k"}})
	p := e.onlyProvider()
	id := p.GetId()
	base := "/settings/providers/" + id
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != base+"/discover" {
		t.Fatalf("create = %d %q, want discovery", rec.Code, loc)
	}
	if p.GetType() != "anthropic" || p.GetLabel() != "Lab" || !strings.Contains(string(p.GetConfig()), up.url) {
		t.Errorf("created provider = %s %q %s", p.GetType(), p.GetLabel(), p.GetConfig())
	}

	body := e.mustOK(e.do("GET", base+"/discover", nil), "Claude A", "claude-b", "200k", "Vision", "Tools", "Thinking")
	if strings.Index(body, "Claude A") > strings.Index(body, "claude-b") {
		t.Error("discovered models aren't in name order")
	}
	e.mustRedirect(e.do("POST", base+"/enable", url.Values{"model_ids": {"claude-a"}}), base)
	on, _ := e.providerModels(id)
	if len(on) != 1 || on[0].GetModelId() != "claude-a" || on[0].GetContextWindow() != 200000 {
		t.Fatalf("enabled = %v", on)
	}
	// On models lead the list once one is on.
	body = e.mustOK(e.do("GET", base+"/discover", nil))
	if strings.Index(body, "Claude A") > strings.Index(body, "claude-b") {
		t.Error("the model that's on doesn't lead discovery")
	}

	e.mustOK(e.do("GET", "/settings/providers", nil), "Lab", "Connected", "1 of 2 models on", saHost(up.url))
	e.mustOK(e.do("GET", base, nil), "Claude A", "200k", "Models · 1 on")
	mp := base + "/models/claude-a"
	e.mustOK(e.do("GET", mp, nil), "From the models.dev catalog", "8,192", "200,000")

	// Enabling a model the provider doesn't list is refused on the page.
	if rec := e.do("POST", base+"/enable", url.Values{"model_ids": {"never-heard-of-it"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("enable of an unknown model = %d", rec.Code)
	}

	up.fake.Enqueue(fakellm.Script{
		Events: []fakellm.Event{{Type: fakellm.EventText, Text: "pong, and then a great deal more than forty characters of reply"}},
		Usage:  &fakellm.Usage{InputTokens: 9, OutputTokens: 3},
	})
	e.mustOK(e.do("POST", base+"/model-op/test/claude-a", nil), "Replied “pong, and then a great deal more than fo…”", "9 tokens in, 3 out", "just now")
	up.fake.Enqueue(fakellm.Script{
		Events: []fakellm.Event{{Type: fakellm.EventText, Text: "pong"}},
		Usage:  &fakellm.Usage{InputTokens: 9, OutputTokens: 3},
	})
	e.mustOK(e.do("POST", base+"/row-test/claude-a", nil), "Answered in", "9 tokens in, 3 out")

	if rec := e.do("POST", base+"/model-op/explode/claude-a", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown model op = %d", rec.Code)
	}
	if rec := e.do("POST", base+"/model-op/test/claude-b", nil); rec.Code != http.StatusNotFound {
		t.Errorf("op on a model that isn't on = %d", rec.Code)
	}

	// A provider that stops answering fails its test and says so in the list.
	up.modelsDown.Store(true)
	e.mustRedirect(e.do("POST", base+"/test", nil), base)
	e.mustOK(e.do("GET", "/settings/providers", nil), "Last test failed")
	if rec := e.do("GET", base+"/discover", nil); rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "claude-b") {
		t.Error("discovery listed models from a provider that refused")
	}
}

func TestCovSetaProbe(t *testing.T) {
	t.Parallel()
	up := newCovUpstream(t)
	e := newCovSAEnv(t, false, up)
	id := e.provider("anthropic", "Lab", `{"api_key":"k","base_url":"`+up.url+`"}`)
	e.addManual(id, &psmithv1.AddManualModelRequest{ModelId: "m", DisplayName: "M"})
	// One scripted reply: the first probe call (streaming) works, and every
	// later one fails for want of a script, which is inconclusive, not refused.
	up.fake.Enqueue(fakellm.Script{Events: []fakellm.Event{{Type: fakellm.EventText, Text: "ok"}}, Usage: &fakellm.Usage{InputTokens: 1, OutputTokens: 1}})
	e.mustOK(e.do("POST", "/settings/providers/"+id+"/model-op/probe/m", nil),
		"Probe switched on Streaming.", "<b>Streaming</b> works", "<b>Tool use</b> inconclusive")
	on, _ := e.providerModels(id)
	if c := on[0].GetCapabilities(); !c.GetStreaming() || c.GetVision() || c.GetToolUse() || c.GetThinking() {
		t.Errorf("stored capabilities after the probe = %v, want streaming only", c)
	}
}

func TestCovSetaCreateValidation(t *testing.T) {
	t.Parallel()
	e := newCovSAEnv(t, false, newCovUpstream(t))
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"label": {"X"}}, "Pick a provider"},
		{url.Values{"t": {"no-such-template"}, "label": {"X"}}, "Pick a provider"},
		{url.Values{"t": {"custom"}, "base_url": {"http://127.0.0.1:1/v1"}}, "Give the provider a name"},
	} {
		rec := e.do("POST", "/settings/providers", c.form)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("create %v = %d, want 422 saying %q", c.form, rec.Code, c.want)
		}
	}
	if n := len(e.providers()); n != 0 {
		t.Fatalf("a refused create stored %d providers", n)
	}

	// A local server takes no key; one that doesn't answer lands on its own
	// page rather than discovery.
	rec := e.do("POST", "/settings/providers", url.Values{"t": {"custom"}, "label": {"Local"}, "base_url": {"http://127.0.0.1:1/v1"}})
	p := e.onlyProvider()
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/settings/providers/"+p.GetId() {
		t.Errorf("create with a dead endpoint = %d %q", rec.Code, loc)
	}
	if p.GetType() != "openai-compatible" || !strings.Contains(string(p.GetConfig()), `"api_key":"none"`) {
		t.Errorf("keyless provider = %s %s", p.GetType(), p.GetConfig())
	}
	e.mustOK(e.do("GET", "/settings/providers", nil), "Local", "Last test failed", "127.0.0.1:1")

	// The form comes back with what was typed.
	rec = e.do("POST", "/settings/providers", url.Values{"t": {"custom"}, "label": {"Typed name"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `value="Typed name"`) {
		t.Errorf("refused custom create lost the name: %d", rec.Code)
	}
}

func TestCovSetaCatalogRefresh(t *testing.T) {
	t.Parallel()
	up := newCovUpstream(t)
	e := newCovSAEnv(t, true, up)
	e.mustOK(e.do("POST", "/settings/catalog/refresh", nil), "Refreshed: 1 models", "1 providers, 1 models · refreshed ")
	up.catalogDown.Store(true)
	e.mustOK(e.do("POST", "/settings/catalog/refresh", nil), "Refresh failed: ")

	plain := newCovSAEnv(t, false, up)
	if rec := plain.do("POST", "/settings/catalog/refresh", nil); rec.Code != http.StatusNotFound {
		t.Errorf("catalog refresh by a non-admin = %d", rec.Code)
	}
}

func TestCovSetaMalformedAndMissing(t *testing.T) {
	t.Parallel()
	e := newCovSAEnv(t, false, newCovUpstream(t))
	id := e.provider("anthropic", "Mine", `{"api_key":"k"}`)
	e.addManual(id, &psmithv1.AddManualModelRequest{ModelId: "m", DisplayName: "M"})
	base := "/settings/providers/" + id
	for _, target := range []string{
		"/settings/providers", base, base + "/enable", base + "/defaults", base + "/add-model", base + "/models/m", base + "/model-defaults/m",
	} {
		if rec := e.malformed(target); rec.Code != http.StatusBadRequest {
			t.Errorf("malformed POST %s = %d", target, rec.Code)
		}
	}
	gone := "/settings/providers/" + uuid.NewString()
	for _, c := range []struct{ method, target string }{
		{"GET", gone + "/discover"}, {"GET", gone + "/defaults"}, {"GET", gone + "/add-model"}, {"POST", gone},
		{"GET", base + "/model-defaults/nope"}, {"POST", base + "/model-defaults/nope"}, {"POST", base + "/models/nope"},
		{"GET", base + "/models/nope"}, {"POST", gone + "/model-op/test/m"},
	} {
		form := url.Values{}
		if c.method == "GET" {
			form = nil
		}
		if rec := e.do(c.method, c.target, form); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", c.method, c.target, rec.Code)
		}
	}
	// Writes against a provider that isn't the caller's come back on its page
	// with the reason, or as not found when there's no page to draw.
	for _, target := range []string{gone + "/delete", gone + "/delete-model/m", gone + "/disable"} {
		if rec := e.do("POST", target, url.Values{"model_id": {"m"}}); rec.Code != http.StatusNotFound && rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("POST %s = %d", target, rec.Code)
		}
	}
	if on, _ := e.providerModels(id); len(on) != 1 {
		t.Errorf("the caller's own model was touched: %d on", len(on))
	}
}

func TestCovSetaModelSaveValidation(t *testing.T) {
	t.Parallel()
	e := newCovSAEnv(t, false, newCovUpstream(t))
	id := e.provider("anthropic", "Mine", `{"api_key":"k"}`)
	e.addManual(id, &psmithv1.AddManualModelRequest{ModelId: "m", DisplayName: "M"})
	mp := "/settings/providers/" + id + "/models/m"
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"display_name": {"M"}, "temperature": {"hot"}}, "Temperature"},
		{url.Values{"display_name": {"M"}, "temperature": {"3"}}, "Temperature"},
		{url.Values{"display_name": {"M"}, "max_output_tokens": {"lots"}}, "Max output tokens"},
	} {
		rec := e.do("POST", mp, c.form)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("save %v = %d, want 422 naming %q", c.form, rec.Code, c.want)
		}
	}
	on, _ := e.providerModels(id)
	if ds := on[0].GetDefaultSettings(); ds.GetTemperature() != 0 || ds.GetMaxOutputTokens() != 0 {
		t.Errorf("a refused save stored %v", ds)
	}
	e.mustRedirect(e.do("POST", mp, url.Values{"display_name": {"M"}, "max_output": {"4,096"}}), mp)
	e.mustOK(e.do("GET", mp, nil), "4,096")
}

// The add-model form can carry call settings; they save with the model.
func TestCovSetaAddModelWithCallSettings(t *testing.T) {
	t.Parallel()
	e := newCovSAEnv(t, false, newCovUpstream(t))
	id := e.provider("anthropic", "Mine", `{"api_key":"k"}`)
	add := "/settings/providers/" + id + "/add-model"

	rec := e.do("POST", add, url.Values{"model_id": {"ft"}, "display_name": {"Tune"}, "top_k": {"9000"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("out-of-range call setting = %d", rec.Code)
	}
	if on, _ := e.providerModels(id); len(on) != 0 {
		t.Fatal("a refused add stored the model")
	}
	e.mustRedirect(e.do("POST", add, url.Values{"model_id": {"ft"}, "display_name": {"Tune"}, "temperature": {"0.3"}, "top_k": {"40"}}),
		"/settings/providers/"+id+"/models/ft")
	on, _ := e.providerModels(id)
	if len(on) != 1 || on[0].GetDefaultSettings().GetTemperature() != 0.3 || on[0].GetDefaultSettings().GetTopK() != 40 {
		t.Fatalf("added = %v", on)
	}

	// Adding a model that already exists and is on is refused; the form stays.
	rec = e.do("POST", add, url.Values{"model_id": {"ft"}, "display_name": {"Again"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `value="Again"`) {
		t.Errorf("duplicate add = %d", rec.Code)
	}
}

func TestCovSetaProviderPageDetails(t *testing.T) {
	t.Parallel()
	e := newCovSAEnv(t, false, newCovUpstream(t))
	id := e.provider("openai-compatible", "Home", `{"api_key":"k","base_url":"http://127.0.0.1:1/v1","catalog_provider_id":"my-own-catalog"}`)
	ctxWin := int32(128000)
	e.addManual(id, &psmithv1.AddManualModelRequest{ModelId: "on", DisplayName: "On model", ContextWindow: &ctxWin})
	e.addManual(id, &psmithv1.AddManualModelRequest{ModelId: "off", DisplayName: "Off model", ContextWindow: &ctxWin})
	e.mustRedirect(e.do("POST", "/settings/providers/"+id+"/disable", url.Values{"model_id": {"off"}}), "/settings/providers/"+id)
	body := e.mustOK(e.do("GET", "/settings/providers/"+id, nil), "On model", "Off model",
		`<option value="my-own-catalog" selected>my-own-catalog</option>`)
	if n := strings.Count(body, "128k"); n != 2 {
		t.Errorf("context window shown on %d rows, want both", n)
	}
}

func TestCovSetaPureHelpers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 10, 12, 0, 0, 0, time.Local)
	for d, want := range map[time.Duration]string{
		10 * time.Second: "just now",
		5 * time.Minute:  "5 min ago",
		3 * time.Hour:    "3 h ago",
		72 * time.Hour:   "Mar 7",
	} {
		if got := saAgo(now, now.Add(-d)); got != want {
			t.Errorf("saAgo(%v) = %q, want %q", d, got, want)
		}
	}
	all := &psmithv1.ModelCapabilities{Vision: true, ToolUse: true, Thinking: true, GeneratesImages: true}
	if got := strings.Join(saCapTags(all), ","); got != "Vision,Tools,Thinking,Images" {
		t.Errorf("saCapTags = %q", got)
	}
	if got := saCapTags(nil); got != nil {
		t.Errorf("no capabilities = %v", got)
	}
	if saInitial("") != "?" || saInitial("éclair") != "É" {
		t.Errorf("saInitial = %q %q", saInitial(""), saInitial("éclair"))
	}
	if saHost("not a url") != "not a url" || saHost("https://api.example.test/v1") != "api.example.test" {
		t.Errorf("saHost = %q %q", saHost("not a url"), saHost("https://api.example.test/v1"))
	}
	if got := saModelName("  ", "id-1"); got != "id-1" {
		t.Errorf("saModelName with a blank display = %q", got)
	}
	if got := saCatalogLine(2, 1234, time.Time{}, false); got != "2 providers, 1,234 models · never refreshed" {
		t.Errorf("catalog line = %q", got)
	}
	for src, want := range map[psmithv1.MetadataSource]string{
		psmithv1.MetadataSource_METADATA_SOURCE_DRIVER:      "From the provider’s model list",
		psmithv1.MetadataSource_METADATA_SOURCE_UNSPECIFIED: "Unknown source",
		psmithv1.MetadataSource_METADATA_SOURCE_MANUAL:      "Entered by hand",
	} {
		if got := saMetaLine(&psmithv1.UserModel{MetadataSource: src}); got != want {
			t.Errorf("saMetaLine(%v) = %q", src, got)
		}
	}

	if got := modelTestResult(nil, errors.New("no route"), now); got.OK || got.Message != "Test failed: no route" {
		t.Errorf("failed call = %+v", got)
	}
	refused := connect.NewResponse(&psmithv1.TestUserModelResponse{ErrorMessage: "401"})
	if got := modelTestResult(refused, nil, now); got.OK || got.Message != "Test failed: 401" {
		t.Errorf("refused test = %+v", got)
	}
	if got := rowTestResult(nil, connect.NewError(connect.CodeNotFound, errors.New("no such model"))); got.OK || got.Message != "Test failed: no such model" {
		t.Errorf("row test error = %+v", got)
	}

	res, rows := saProbeSummary(&psmithv1.ProbeUserModelResponse{
		Results: []*psmithv1.CapabilityProbeResult{
			{Capability: "vision", Outcome: psmithv1.ProbeOutcome_PROBE_OUTCOME_SUPPORTED},
			{Capability: "tool_use", Outcome: psmithv1.ProbeOutcome_PROBE_OUTCOME_UNSUPPORTED},
			{Capability: "thinking", Outcome: psmithv1.ProbeOutcome_PROBE_OUTCOME_SKIPPED},
			{Capability: "brand_new", Outcome: psmithv1.ProbeOutcome_PROBE_OUTCOME_INCONCLUSIVE},
		},
		Enabled: []string{"vision"}, Contradicted: []string{"tool_use"},
	})
	if res.OK || res.Message != "Probe switched on Vision. Refused: Tool use. Turn those off if they stay refused." {
		t.Errorf("probe summary = %+v", res)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Capability+"="+r.Outcome)
	}
	if strings.Join(got, " ") != "Vision=works Tool use=refused Thinking=skipped brand_new=inconclusive" || !rows[0].Good || rows[1].Good {
		t.Errorf("probe rows = %v", got)
	}
	if res, _ := saProbeSummary(&psmithv1.ProbeUserModelResponse{}); !res.OK || res.Message != "Probe done. The stored capabilities already match." {
		t.Errorf("empty probe = %+v", res)
	}
}
