package openai

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/providers"
)

type failingCatalog struct {
	fakeCatalog
	err error
}

func (f *failingCatalog) LookupModel(context.Context, string, string) (*modelmeta.Model, error) {
	return nil, f.err
}

func driverWithDeps(t *testing.T, cfg Config, deps providers.Deps) *Driver {
	t.Helper()
	d := newOpenAIDriverForTest(t, cfg)
	d.deps = deps
	return d
}

func TestDiscoverModels_CatalogFailureIsLoggedAndTolerated(t *testing.T) {
	srv := httptest.NewServer(modelsHandler(t, "gpt-x"))
	defer srv.Close()

	var logs bytes.Buffer
	d := driverWithDeps(t, Config{APIKey: "k", BaseURL: srv.URL + "/v1", CatalogProviderID: "openai"}, providers.Deps{
		Catalog: &failingCatalog{err: errors.New("catalog db down")},
		Logger:  slog.New(slog.NewTextHandler(&logs, nil)),
	})
	models, err := d.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 1 || models[0].ID != "gpt-x" || models[0].MetadataSource != modelmeta.SourceDriver {
		t.Fatalf("models=%+v", models)
	}
	out := logs.String()
	for _, want := range []string{"catalog lookup failed", "provider_id=openai", "model_id=gpt-x", "catalog db down"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q missing %q", out, want)
		}
	}
}

// Quirk-sourced fields win; the catalog only fills what the endpoint
// left blank.
func TestDiscoverModels_QuirkModelsMergeWithCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/language-models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer xai-key" {
			t.Errorf("Authorization=%q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept=%q", got)
		}
		_, _ = w.Write([]byte(`{"models":[
			{"id":"grok-priced","prompt_text_token_price":200,"completion_text_token_price":1000,"input_modalities":["text"]},
			{"id":"grok-bare"},
			{"id":"grok-unknown"}
		]}`))
	}))
	defer srv.Close()

	cutoff := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	catModel := func(id string) *modelmeta.Model {
		return &modelmeta.Model{
			ID: id, DisplayName: "Catalog " + id,
			ContextWindow: 256_000, MaxOutputTokens: 8_000,
			Pricing:         &modelmeta.Pricing{InputPerMillion: 99, OutputPerMillion: 199},
			Capabilities:    modelmeta.Capabilities{Streaming: true, Thinking: true, ToolUse: true, Vision: true, PromptCaching: true},
			Modalities:      []string{"text", "image"},
			KnowledgeCutoff: &cutoff,
		}
	}
	d := driverWithDeps(t, Config{APIKey: "xai-key", BaseURL: srv.URL + "/v1", PresetID: PresetXAI, CatalogProviderID: "xai"}, providers.Deps{
		Catalog: &fakeCatalog{models: map[string]*modelmeta.Model{
			"grok-priced": catModel("grok-priced"),
			"grok-bare":   catModel("grok-bare"),
		}},
	})

	models, err := d.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("got %d models: %+v", len(models), models)
	}

	priced := models[0]
	if priced.DisplayName != "Catalog grok-priced" {
		t.Errorf("display name=%q; an id-as-name placeholder should yield to the catalog", priced.DisplayName)
	}
	if priced.Pricing == nil || priced.Pricing.InputPerMillion != 2 || priced.Pricing.OutputPerMillion != 10 {
		t.Errorf("pricing=%+v, want the endpoint's own 2/10 kept over the catalog's", priced.Pricing)
	}
	if !reflect.DeepEqual(priced.Modalities, []string{"text"}) {
		t.Errorf("modalities=%v, want the endpoint's", priced.Modalities)
	}
	if priced.ContextWindow != 256_000 || priced.MaxOutputTokens != 8_000 || priced.KnowledgeCutoff != "2025-06-01" {
		t.Errorf("catalog fill-ins missing: %+v", priced)
	}
	wantCaps := providers.ModelCapabilities{Streaming: true, Thinking: true, ToolUse: true, Vision: true, PromptCaching: true}
	if priced.Capabilities != wantCaps {
		t.Errorf("capabilities=%+v want %+v", priced.Capabilities, wantCaps)
	}
	if priced.MetadataSource != modelmeta.SourceCatalog {
		t.Errorf("source=%q want catalog", priced.MetadataSource)
	}

	bare := models[1]
	if bare.Pricing == nil || bare.Pricing.InputPerMillion != 99 {
		t.Errorf("bare model pricing=%+v, want the catalog's", bare.Pricing)
	}
	if !reflect.DeepEqual(bare.Modalities, []string{"text", "image"}) {
		t.Errorf("bare modalities=%v, want the catalog's", bare.Modalities)
	}

	unknown := models[2]
	if unknown.MetadataSource != modelmeta.SourceDriver || unknown.ContextWindow != 0 || unknown.Pricing != nil {
		t.Errorf("catalog miss should stay driver-sourced and unfilled: %+v", unknown)
	}
	if unknown.DisplayName != "grok-unknown" || !unknown.Capabilities.Streaming {
		t.Errorf("catalog miss lost the endpoint's own fields: %+v", unknown)
	}
}

func TestDiscoverModels_HardcodedFallbackWhenListIsEmpty(t *testing.T) {
	srv := httptest.NewServer(modelsHandler(t))
	defer srv.Close()

	d := newOpenAIDriverForTest(t, Config{APIKey: "k", BaseURL: srv.URL + "/v1"})
	seed := []providers.Model{{ID: "seeded-a", DisplayName: "Seeded A"}, {ID: "seeded-b", MetadataSource: modelmeta.SourceCatalog}}
	d.quirks.HardcodedModels = seed

	models, err := d.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 2 || models[0].ID != "seeded-a" || models[0].DisplayName != "Seeded A" {
		t.Fatalf("models=%+v", models)
	}
	if models[0].MetadataSource != modelmeta.SourceDriver {
		t.Errorf("unsourced seed marked %q, want driver", models[0].MetadataSource)
	}
	if models[1].MetadataSource != modelmeta.SourceCatalog {
		t.Errorf("a seed's own source was overwritten: %q", models[1].MetadataSource)
	}
	if seed[0].MetadataSource != "" {
		t.Error("discovery mutated the preset's hardcoded list")
	}

	// With a catalog, a seed that only names the model takes everything
	// else from it.
	d = driverWithDeps(t, Config{APIKey: "k", BaseURL: srv.URL + "/v1", CatalogProviderID: "qwen"}, providers.Deps{
		Catalog: &fakeCatalog{models: map[string]*modelmeta.Model{
			"seeded-a": {ID: "seeded-a", DisplayName: "Catalog A", Capabilities: modelmeta.Capabilities{Streaming: true}},
		}},
	})
	d.quirks.HardcodedModels = []providers.Model{{ID: "seeded-a"}}
	models, err = d.DiscoverModels(context.Background())
	if err != nil || len(models) != 1 {
		t.Fatalf("models=%+v err=%v", models, err)
	}
	if models[0].DisplayName != "Catalog A" || !models[0].Capabilities.Streaming || models[0].MetadataSource != modelmeta.SourceCatalog {
		t.Errorf("seed not filled from the catalog: %+v", models[0])
	}

	// A live listing wins over the seed.
	live := httptest.NewServer(modelsHandler(t, "live-1"))
	defer live.Close()
	d = newOpenAIDriverForTest(t, Config{APIKey: "k", BaseURL: live.URL + "/v1"})
	d.quirks.HardcodedModels = seed
	models, err = d.DiscoverModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "live-1" {
		t.Errorf("models=%+v err=%v, want only the live listing", models, err)
	}
}

func TestQuirkDiscovery_Failures(t *testing.T) {
	presets := []struct {
		id     PresetID
		prefix string
	}{
		{PresetXAI, "xai: "},
		{PresetOllama, "ollama: "},
		{PresetChatGPT, "chatgpt: "},
	}
	for _, p := range presets {
		t.Run(string(p.id), func(t *testing.T) {
			discover := func(baseURL string, mutate func(*Driver)) error {
				d := newOpenAIDriverForTest(t, Config{APIKey: "k", BaseURL: baseURL, PresetID: p.id})
				if mutate != nil {
					mutate(d)
				}
				models, err := d.DiscoverModels(context.Background())
				if err == nil {
					t.Fatalf("no error; models=%+v", models)
				}
				if models != nil {
					t.Errorf("models=%+v alongside an error", models)
				}
				if !strings.HasPrefix(err.Error(), p.prefix) {
					t.Errorf("err=%q, want prefix %q", err, p.prefix)
				}
				return err
			}

			status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "nope", http.StatusForbidden)
			}))
			defer status.Close()
			if err := discover(status.URL+"/v1", nil); !strings.Contains(err.Error(), "HTTP 403") {
				t.Errorf("status error %q should name the code", err)
			}

			garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`<html>not json`))
			}))
			defer garbled.Close()
			if err := discover(garbled.URL+"/v1", nil); !strings.Contains(err.Error(), "decode") {
				t.Errorf("decode error %q", err)
			}

			dead := httptest.NewServer(http.NotFoundHandler())
			deadURL := dead.URL
			dead.Close()
			discover(deadURL+"/v1", nil)

			err := discover(status.URL, func(d *Driver) { d.cfg.BaseURL = "http://bad host/%zz" })
			if !strings.Contains(err.Error(), "parse base_url") {
				t.Errorf("parse error %q", err)
			}
		})
	}
}

func TestQuirkDiscovery_UsesPinnedHTTPClient(t *testing.T) {
	bodies := map[PresetID]string{
		PresetXAI:     `{"models":[{"id":"grok-free"}]}`,
		PresetOllama:  `{"models":[{"name":"plain"},{"name":"sized","details":{"parameter_size":"7B"}},{"name":"quant","details":{"quantization_level":"Q8_0"}}]}`,
		PresetChatGPT: `{"models":[{"slug":"gpt-plan"},{"slug":""}]}`,
	}
	want := map[PresetID][]string{
		PresetXAI:     {"grok-free=grok-free"},
		PresetOllama:  {"plain=plain", "sized=sized (7B)", "quant=quant (Q8_0)"},
		PresetChatGPT: {"gpt-plan=gpt-plan"},
	}
	for preset, body := range bodies {
		var hits int
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits++
			rec := httptest.NewRecorder()
			rec.WriteString(body)
			return rec.Result(), nil
		})}
		d := newOpenAIDriverForTest(t, Config{APIKey: "k", BaseURL: "http://discovery.invalid/v1", PresetID: preset})
		d.httpClient = client
		models, err := d.DiscoverModels(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", preset, err)
		}
		var got []string
		for _, m := range models {
			got = append(got, m.ID+"="+m.DisplayName)
		}
		if !reflect.DeepEqual(got, want[preset]) {
			t.Errorf("%s: models=%v want %v", preset, got, want[preset])
		}
		if hits != 1 {
			t.Errorf("%s: pinned client saw %d requests, want 1", preset, hits)
		}
		if preset == PresetXAI && models[0].Pricing != nil {
			t.Errorf("unpriced xAI model got pricing %+v", models[0].Pricing)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSingleSlashJoin(t *testing.T) {
	cases := []struct{ base, seg, want string }{
		{"", "models", "/models"},
		{"/v1", "models", "/v1/models"},
		{"/v1/", "models", "/v1/models"},
	}
	for _, tc := range cases {
		if got := singleSlashJoin(tc.base, tc.seg); got != tc.want {
			t.Errorf("singleSlashJoin(%q,%q)=%q want %q", tc.base, tc.seg, got, tc.want)
		}
	}
}

func TestNew_RoutingOnTheOfficialEndpoint(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want bool
	}{
		{"official, unset: responses", Config{APIKey: "k", BaseURL: "https://api.openai.com/v1"}, false},
		{"official, forced chat", Config{APIKey: "k", BaseURL: "https://API.OpenAI.com/v1/", UseChatCompletions: boolPtr(true)}, true},
		{"official, forced responses", Config{APIKey: "k", BaseURL: "https://api.openai.com/v1", UseChatCompletions: boolPtr(false)}, false},
		{"preset default base url", Config{APIKey: "k", PresetID: PresetOpenAI}, false},
		{"third party ignores a stored false", Config{APIKey: "k", BaseURL: "https://api.groq.com/openai/v1", UseChatCompletions: boolPtr(false)}, true},
		{"plan usage is always responses", Config{APIKey: "k", BaseURL: "https://example.test/codex", PresetID: PresetChatGPT, UseChatCompletions: boolPtr(true)}, false},
	}
	for _, tc := range cases {
		d := newOpenAIDriverForTest(t, tc.cfg)
		if d.chatCompletions != tc.want {
			t.Errorf("%s: chatCompletions=%v want %v", tc.name, d.chatCompletions, tc.want)
		}
	}

	p, _ := New(providers.Deps{}, validConfig(t, "http://localhost:1", ""))
	ForceResponsesAPIForTest(p)
	if p.(*Driver).chatCompletions {
		t.Error("ForceResponsesAPIForTest left the driver on chat completions")
	}
}
