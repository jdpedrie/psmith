package imagegen

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
)

// covResolver returns exactly what it is given, including an empty key or an
// error, which fakeResolver can't express.
type covResolver struct {
	model host.ResolvedModel
	err   error
}

func (r covResolver) ResolveModel(_ context.Context, _, modelID string) (host.ResolvedModel, error) {
	m := r.model
	if m.ModelID == "" {
		m.ModelID = modelID
	}
	return m, r.err
}

func covPlugin(t *testing.T, cfg imagegenConfig) pluginapi.ToolProvider {
	t.Helper()
	if cfg.Model.ProviderID == "" {
		cfg.Model = imagegenModelRef{ProviderID: "p", ModelID: "gpt-image-1"}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := newImagegen(raw)
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	return pl.(pluginapi.ToolProvider)
}

func covServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestImagegen_ConfigParsing(t *testing.T) {
	t.Parallel()
	if _, err := newImagegen(json.RawMessage(`{"size":`)); err == nil || !strings.Contains(err.Error(), "parse config") {
		t.Errorf("malformed config: err = %v", err)
	}
	// Explicit empty strings fall back to the defaults rather than sending
	// an empty size upstream.
	pl, err := newImagegen(json.RawMessage(`{"size":"","quality":""}`))
	if err != nil {
		t.Fatal(err)
	}
	got := pl.(*imagegen).cfg
	if got.Size != imagegenDefaultSize || got.Quality != imagegenDefaultQuality {
		t.Errorf("defaults not applied: size=%q quality=%q", got.Size, got.Quality)
	}
}

func TestImagegen_Descriptor(t *testing.T) {
	t.Parallel()
	d, err := pluginapi.Describe(Name)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if d.DisplayName != "Image Generation" || !strings.Contains(d.Description, "generate_image") {
		t.Errorf("descriptor = %q / %q", d.DisplayName, d.Description)
	}
	if !d.RequiredModelCapabilities.ToolUse {
		t.Error("a tool-providing plugin must require tool_use")
	}
}

func TestImagegen_ToolSchema(t *testing.T) {
	t.Parallel()
	tools := covPlugin(t, imagegenConfig{}).Tools()
	if len(tools) != 1 || tools[0].Name != "generate_image" {
		t.Fatalf("tools = %+v", tools)
	}
	var schema struct {
		Type       string                    `json:"type"`
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(tools[0].InputSchema, &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	if schema.Type != "object" || !reflect.DeepEqual(schema.Required, []string{"prompt"}) {
		t.Errorf("schema type/required = %q %v", schema.Type, schema.Required)
	}
	for _, k := range []string{"prompt", "size", "quality"} {
		if _, ok := schema.Properties[k]; !ok {
			t.Errorf("schema is missing property %q", k)
		}
	}
}

func TestImagegen_ExecuteTool_RejectsBeforeDispatch(t *testing.T) {
	t.Parallel()
	ok := covResolver{model: host.ResolvedModel{ProviderType: "openai-compatible", APIKey: "k"}}
	cases := []struct {
		name     string
		tool     string
		resolver covResolver
		input    string
		wantErr  string
	}{
		{"unknown tool", "draw", ok, `{"prompt":"x"}`, `unknown tool "draw"`},
		{"resolver error", "generate_image", covResolver{err: errors.New("no such model")}, `{"prompt":"x"}`, "resolve model: no such model"},
		{"no api key", "generate_image", covResolver{model: host.ResolvedModel{ProviderType: "google"}}, `{"prompt":"x"}`, `provider "google" has no api_key`},
		{"malformed input", "generate_image", ok, `{"prompt":`, "parse input"},
		{"blank prompt", "generate_image", ok, `{"prompt":"   "}`, "prompt is required"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// An endpoint that would fail the test if reached.
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("request reached the upstream")
			}))
			defer srv.Close()
			tp := covPlugin(t, imagegenConfig{EndpointOverride: srv.URL})
			ctx := host.WithProviderResolver(t.Context(), c.resolver)
			_, err := tp.ExecuteTool(ctx, c.tool, json.RawMessage(c.input))
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want containing %q", err, c.wantErr)
			}
		})
	}
}

func TestImagegen_OpenAI_UpstreamFailures(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 300)
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"non-200 status", http.StatusTooManyRequests, "slow down", "openai 429 Too Many Requests — slow down"},
		{"long error body is cut", http.StatusInternalServerError, long, strings.Repeat("x", 240) + "…"},
		{"body is not JSON", http.StatusOK, "<html>", "decode response"},
		{"error envelope", http.StatusOK, `{"error":{"message":"content policy"}}`, "imagegen: content policy"},
		{"no data", http.StatusOK, `{"data":[]}`, "missing image data"},
		{"empty b64", http.StatusOK, `{"data":[{"b64_json":""}]}`, "missing image data"},
		{"bad base64", http.StatusOK, `{"data":[{"b64_json":"!!!"}]}`, "decode b64_json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := covServer(t, c.status, c.body)
			tp := covPlugin(t, imagegenConfig{EndpointOverride: srv.URL})
			ctx := host.WithProviderResolver(t.Context(), covResolver{model: host.ResolvedModel{ProviderType: "openai-compatible", APIKey: "k"}})
			res, err := tp.ExecuteTool(ctx, "generate_image", json.RawMessage(`{"prompt":"x"}`))
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, c.wantErr)
			}
			if len(res.Attachments) != 0 {
				t.Errorf("a failed call returned attachments: %+v", res.Attachments)
			}
			if c.name == "long error body is cut" && strings.Contains(err.Error(), strings.Repeat("x", 241)) {
				t.Error("error body was not truncated to 240 bytes")
			}
		})
	}
}

func TestImagegen_Google_UpstreamFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"non-200 status", http.StatusForbidden, "denied", "google 403 Forbidden — denied"},
		{"body is not JSON", http.StatusOK, "nope", "decode response"},
		{"error envelope", http.StatusOK, `{"error":{"message":"quota"}}`, "imagegen: quota"},
		{"text only", http.StatusOK, `{"candidates":[{"content":{"parts":[{"text":"I can't draw that"}]}}]}`, "no image parts"},
		{"undecodable image is skipped", http.StatusOK, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"!!!"}}]}}]}`, "no image parts"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := covServer(t, c.status, c.body)
			tp := covPlugin(t, imagegenConfig{EndpointOverride: srv.URL})
			ctx := host.WithProviderResolver(t.Context(), covResolver{model: host.ResolvedModel{ProviderType: "google", APIKey: "k"}})
			_, err := tp.ExecuteTool(ctx, "generate_image", json.RawMessage(`{"prompt":"x"}`))
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, c.wantErr)
			}
		})
	}
}

func TestImagegen_TransportErrorSurfaces(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	for _, providerType := range []string{"openai-compatible", "google"} {
		tp := covPlugin(t, imagegenConfig{EndpointOverride: url})
		ctx := host.WithProviderResolver(t.Context(), covResolver{model: host.ResolvedModel{ProviderType: providerType, APIKey: "k"}})
		_, err := tp.ExecuteTool(ctx, "generate_image", json.RawMessage(`{"prompt":"x"}`))
		if err == nil || !strings.Contains(err.Error(), "http call") {
			t.Errorf("%s: err = %v, want an http call error", providerType, err)
		}
	}
}

func TestImagegen_InvalidEndpointSurfaces(t *testing.T) {
	t.Parallel()
	for _, providerType := range []string{"openai-compatible", "google"} {
		tp := covPlugin(t, imagegenConfig{EndpointOverride: "http://bad host/\x7f"})
		ctx := host.WithProviderResolver(t.Context(), covResolver{model: host.ResolvedModel{ProviderType: providerType, APIKey: "k"}})
		_, err := tp.ExecuteTool(ctx, "generate_image", json.RawMessage(`{"prompt":"x"}`))
		if err == nil || !strings.Contains(err.Error(), "build request") {
			t.Errorf("%s: err = %v, want a build request error", providerType, err)
		}
	}
}

func TestImagegen_OpenAI_EndpointFromBaseURLAndPerCallOverrides(t *testing.T) {
	t.Parallel()
	var gotPath string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+base64.StdEncoding.EncodeToString([]byte("img"))+`"}]}`)
	}))
	defer srv.Close()

	tp := covPlugin(t, imagegenConfig{Size: "1024x1024", Quality: "high"})
	ctx := host.WithProviderResolver(t.Context(), covResolver{model: host.ResolvedModel{
		ProviderType: "openai-compatible", APIKey: "k", BaseURL: srv.URL + "/v1/",
	}})
	res, err := tp.ExecuteTool(ctx, "generate_image", json.RawMessage(`{"prompt":"  a dog  ","size":"1536x1024","quality":"low"}`))
	if err != nil {
		t.Fatalf("ExecuteTool: %v", err)
	}
	if gotPath != "/v1/images/generations" {
		t.Errorf("path = %q", gotPath)
	}
	want := map[string]any{"model": "gpt-image-1", "prompt": "a dog", "n": float64(1), "size": "1536x1024", "quality": "low"}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("request body = %v\nwant           %v", body, want)
	}
	var meta map[string]any
	if err := json.Unmarshal(res.Output, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["size"] != "1536x1024" || meta["quality"] != "low" {
		t.Errorf("output does not report the per-call overrides: %v", meta)
	}
	if _, has := meta["revised_prompt"]; has {
		t.Errorf("revised_prompt reported though upstream sent none: %v", meta)
	}
	// No usage block and not dall-e-3: cost is unknown, not zero.
	if res.CostUSD != nil {
		t.Errorf("CostUSD = %v, want nil", *res.CostUSD)
	}
}

func TestImagegen_Google_EndpointFromBaseURL(t *testing.T) {
	t.Parallel()
	var gotPath, gotKey string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotKey = r.URL.Path, r.Header.Get("x-goog-api-key")
		_ = json.NewDecoder(r.Body).Decode(&body)
		img := base64.StdEncoding.EncodeToString([]byte("img"))
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"one"},{"inlineData":{"data":"`+img+`"}},{"text":"two"}]}}]}`)
	}))
	defer srv.Close()

	tp := covPlugin(t, imagegenConfig{Model: imagegenModelRef{ProviderID: "p", ModelID: "gemini-img"}})
	ctx := host.WithProviderResolver(t.Context(), covResolver{model: host.ResolvedModel{
		ProviderType: "google", APIKey: "gk", BaseURL: srv.URL + "/",
	}})
	res, err := tp.ExecuteTool(ctx, "generate_image", json.RawMessage(`{"prompt":"a fox"}`))
	if err != nil {
		t.Fatalf("ExecuteTool: %v", err)
	}
	if gotPath != "/v1beta/models/gemini-img:generateContent" || gotKey != "gk" {
		t.Errorf("path = %q, key = %q", gotPath, gotKey)
	}
	want := map[string]any{
		"contents":         []any{map[string]any{"parts": []any{map[string]any{"text": "a fox"}}}},
		"generationConfig": map[string]any{"responseModalities": []any{"TEXT", "IMAGE"}},
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("request body = %v\nwant           %v", body, want)
	}
	if len(res.Attachments) != 1 || res.Attachments[0].MimeType != "image/png" || string(res.Attachments[0].Data) != "img" {
		t.Errorf("attachments = %+v (a missing mimeType defaults to image/png)", res.Attachments)
	}
	var meta map[string]any
	if err := json.Unmarshal(res.Output, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["narration"] != "one\ntwo" || meta["attachment_count"] != float64(1) {
		t.Errorf("output = %v", meta)
	}
	if res.CostUSD != nil {
		t.Errorf("CostUSD = %v with no usage metadata", *res.CostUSD)
	}
}

func TestImagegen_Google_ZeroPricingReportsNoCost(t *testing.T) {
	t.Parallel()
	img := base64.StdEncoding.EncodeToString([]byte("img"))
	srv := covServer(t, http.StatusOK, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/webp","data":"`+img+`"}}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1000}}`)
	tp := covPlugin(t, imagegenConfig{EndpointOverride: srv.URL})
	ctx := host.WithProviderResolver(t.Context(), covResolver{model: host.ResolvedModel{ProviderType: "google", APIKey: "k"}})
	res, err := tp.ExecuteTool(ctx, "generate_image", json.RawMessage(`{"prompt":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.CostUSD != nil {
		t.Errorf("CostUSD = %v, want nil when the model has no pricing", *res.CostUSD)
	}
	if res.Attachments[0].MimeType != "image/webp" {
		t.Errorf("mime = %q", res.Attachments[0].MimeType)
	}
	var meta map[string]any
	_ = json.Unmarshal(res.Output, &meta)
	if _, has := meta["narration"]; has {
		t.Errorf("narration reported with no text parts: %v", meta)
	}
}

func TestDalle3Cost(t *testing.T) {
	t.Parallel()
	cases := []struct {
		size, quality string
		want          float64
	}{
		{"1024x1024", "", 0.040},
		{"1024x1024", "hd", 0.080},
		{"1792x1024", "standard", 0.080},
		{"1024x1792", "hd", 0.120},
		{"1024x1024", "high", 0},
		{"512x512", "standard", 0},
	}
	for _, c := range cases {
		if got := dalle3Cost(c.size, c.quality); got != c.want {
			t.Errorf("dalle3Cost(%q, %q) = %v, want %v", c.size, c.quality, got, c.want)
		}
	}
}
