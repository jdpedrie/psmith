package bravesearch

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func covBrave(t *testing.T, cfg string) *braveSearch {
	t.Helper()
	p, err := newBraveSearch(json.RawMessage(cfg))
	if err != nil {
		t.Fatalf("newBraveSearch: %v", err)
	}
	return p.(*braveSearch)
}

func TestBraveSearch_ConfigNormalisation(t *testing.T) {
	if _, err := newBraveSearch(json.RawMessage(`{"api_key":`)); err == nil || !strings.Contains(err.Error(), "parse config") {
		t.Errorf("malformed config: err = %v", err)
	}
	cases := []struct {
		cfg       string
		wantCount int
		wantSafe  string
	}{
		{`{}`, braveDefaultCount, "moderate"},
		{`{"default_count":0}`, braveDefaultCount, "moderate"},
		{`{"default_count":-4}`, braveDefaultCount, "moderate"},
		{`{"default_count":50}`, 20, "moderate"},
		{`{"default_count":7,"safesearch":""}`, 7, "moderate"},
		{`{"safesearch":"off"}`, braveDefaultCount, "off"},
		{`{"safesearch":"strict"}`, braveDefaultCount, "strict"},
	}
	for _, c := range cases {
		p := covBrave(t, c.cfg)
		if p.cfg.DefaultCount != c.wantCount || p.cfg.SafeSearch != c.wantSafe {
			t.Errorf("%s: count=%d safesearch=%q, want %d %q", c.cfg, p.cfg.DefaultCount, p.cfg.SafeSearch, c.wantCount, c.wantSafe)
		}
	}
}

func TestBraveSearch_ToolSchema(t *testing.T) {
	p := covBrave(t, `{}`)
	if p.DisplayName() != "Brave Search" || !strings.Contains(p.Description(), "web_search") {
		t.Errorf("descriptor = %q / %q", p.DisplayName(), p.Description())
	}
	tools := p.Tools()
	if len(tools) != 1 || tools[0].Name != "web_search" {
		t.Fatalf("tools = %+v", tools)
	}
	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(tools[0].InputSchema, &schema); err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	if !reflect.DeepEqual(schema.Required, []string{"query"}) {
		t.Errorf("required = %v", schema.Required)
	}
	for _, k := range []string{"query", "count", "freshness"} {
		if _, ok := schema.Properties[k]; !ok {
			t.Errorf("schema is missing %q", k)
		}
	}
}

func TestBraveSearch_QueryParameters(t *testing.T) {
	var got url.Values
	var accept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		accept = r.Header.Get("Accept")
		if r.Method != http.MethodGet {
			t.Errorf("method = %s", r.Method)
		}
		_, _ = io.WriteString(w, `{"web":{"results":[]}}`)
	}))
	defer srv.Close()

	cfg, _ := json.Marshal(map[string]any{
		"api_key": "k", "default_count": 4, "safesearch": "strict", "country": "GB", "endpoint_override": srv.URL,
	})
	p := covBrave(t, string(cfg))

	cases := []struct {
		input string
		want  url.Values
	}{
		{`{"query":"  go 1.24  "}`, url.Values{"q": {"go 1.24"}, "count": {"4"}, "safesearch": {"strict"}, "country": {"GB"}}},
		{`{"query":"x","count":0}`, url.Values{"q": {"x"}, "count": {"1"}, "safesearch": {"strict"}, "country": {"GB"}}},
		{`{"query":"x","count":99,"freshness":"pw"}`, url.Values{"q": {"x"}, "count": {"20"}, "safesearch": {"strict"}, "country": {"GB"}, "freshness": {"pw"}}},
	}
	for _, c := range cases {
		res, err := p.ExecuteTool(t.Context(), "web_search", json.RawMessage(c.input))
		if err != nil {
			t.Fatalf("%s: %v", c.input, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: query = %v, want %v", c.input, got, c.want)
		}
		if accept != "application/json" {
			t.Errorf("Accept = %q", accept)
		}
		var out braveSearchOutput
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatal(err)
		}
		if out.Query != c.want.Get("q") || len(out.Results) != 0 {
			t.Errorf("%s: output = %+v", c.input, out)
		}
	}
}

func TestBraveSearch_Failures(t *testing.T) {
	long := strings.Repeat("e", 300)
	cases := []struct {
		name    string
		status  int
		body    string
		input   string
		wantErr string
	}{
		{"malformed input", http.StatusOK, `{}`, `{"query":`, "parse input"},
		{"long error body is cut", http.StatusBadGateway, long, `{"query":"x"}`, "502 Bad Gateway — " + strings.Repeat("e", 240) + "…"},
		{"body is not JSON", http.StatusOK, `<html>`, `{"query":"x"}`, "decode response"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			defer srv.Close()
			cfg, _ := json.Marshal(map[string]any{"api_key": "k", "endpoint_override": srv.URL})
			res, err := covBrave(t, string(cfg)).ExecuteTool(t.Context(), "web_search", json.RawMessage(c.input))
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, c.wantErr)
			}
			if strings.Contains(err.Error(), strings.Repeat("e", 241)) {
				t.Error("error excerpt was not cut at 240 bytes")
			}
			if res.Output != nil {
				t.Errorf("output on failure: %s", res.Output)
			}
		})
	}
}

func TestBraveSearch_TransportAndRequestErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	dead := srv.URL
	srv.Close()
	cfg, _ := json.Marshal(map[string]any{"api_key": "k", "endpoint_override": dead})
	if _, err := covBrave(t, string(cfg)).ExecuteTool(t.Context(), "web_search", json.RawMessage(`{"query":"x"}`)); err == nil || !strings.Contains(err.Error(), "http call") {
		t.Errorf("dead upstream: err = %v", err)
	}
	cfg, _ = json.Marshal(map[string]any{"api_key": "k", "endpoint_override": "http://bad host/\x7f"})
	if _, err := covBrave(t, string(cfg)).ExecuteTool(t.Context(), "web_search", json.RawMessage(`{"query":"x"}`)); err == nil || !strings.Contains(err.Error(), "build request") {
		t.Errorf("invalid endpoint: err = %v", err)
	}
}
