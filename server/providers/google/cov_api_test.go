package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/providers"
)

// assertJSONEqual compares two JSON documents structurally.
func assertJSONEqual(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("got is not JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want is not JSON: %v\n%s", err, want)
	}
	gb, _ := json.MarshalIndent(g, "", "  ")
	wb, _ := json.MarshalIndent(w, "", "  ")
	if !bytes.Equal(gb, wb) {
		t.Errorf("JSON mismatch\n got: %s\nwant: %s", gb, wb)
	}
}

type recordedRequest struct {
	method string
	path   string
	query  string
	header http.Header
	body   string
}

// recordingServer answers every request with the given status and body
// and records what it was sent.
func recordingServer(t *testing.T, status int, response string) (*httptest.Server, *[]recordedRequest) {
	t.Helper()
	var reqs []recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqs = append(reqs, recordedRequest{
			method: r.Method,
			path:   r.URL.Path,
			query:  r.URL.RawQuery,
			header: r.Header.Clone(),
			body:   string(b),
		})
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

// ---------- cachedContents ----------------------------------------------

func TestCreateCachedContent_TranslatesEveryRole(t *testing.T) {
	t.Parallel()
	srv, reqs := recordingServer(t, http.StatusOK, `{"name":"cachedContents/c1","model":"models/gemini-test"}`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	cc, err := d.CreateCachedContent(context.Background(), CreateCachedContentRequest{
		ModelID:           "gemini-test",
		DisplayName:       "conv 7",
		SystemInstruction: "base rules",
		Messages: []providers.WireMessage{
			{Role: "system", Content: "more rules"},
			{Role: "user", Content: "question"},
			{Role: "assistant", Content: "answer"},
		},
		TTL: "300s",
	})
	if err != nil {
		t.Fatalf("CreateCachedContent: %v", err)
	}
	if cc.Name != "cachedContents/c1" {
		t.Errorf("Name=%q want cachedContents/c1", cc.Name)
	}
	if len(*reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(*reqs))
	}
	r := (*reqs)[0]
	if r.method != http.MethodPost || r.path != "/v1beta/cachedContents" || r.query != "" {
		t.Errorf("request=%s %s?%s, want POST /v1beta/cachedContents", r.method, r.path, r.query)
	}
	if got := r.header.Get("x-goog-api-key"); got != "test-key" {
		t.Errorf("x-goog-api-key=%q want test-key", got)
	}
	if got := r.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type=%q want application/json", got)
	}
	assertJSONEqual(t, r.body, `{
		"model": "models/gemini-test",
		"displayName": "conv 7",
		"ttl": "300s",
		"systemInstruction": {"parts": [{"text": "base rules"}, {"text": "more rules"}]},
		"contents": [
			{"role": "user", "parts": [{"text": "question"}]},
			{"role": "model", "parts": [{"text": "answer"}]}
		]
	}`)
}

func TestCreateCachedContent_SystemMessageAloneBecomesSystemInstruction(t *testing.T) {
	t.Parallel()
	srv, reqs := recordingServer(t, http.StatusOK, `{"name":"cachedContents/c2"}`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	_, err := d.CreateCachedContent(context.Background(), CreateCachedContentRequest{
		ModelID:  "gemini-test",
		Messages: []providers.WireMessage{{Role: "system", Content: "only rules"}},
	})
	if err != nil {
		t.Fatalf("CreateCachedContent: %v", err)
	}
	assertJSONEqual(t, (*reqs)[0].body, `{
		"model": "models/gemini-test",
		"systemInstruction": {"parts": [{"text": "only rules"}]}
	}`)
}

func TestCreateCachedContent_Failures(t *testing.T) {
	t.Parallel()
	valid := CreateCachedContentRequest{
		ModelID:  "gemini-test",
		Messages: []providers.WireMessage{{Role: "user", Content: "q"}},
	}

	t.Run("unsupported role sends nothing", func(t *testing.T) {
		t.Parallel()
		srv, reqs := recordingServer(t, http.StatusOK, `{}`)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		_, err := d.CreateCachedContent(context.Background(), CreateCachedContentRequest{
			ModelID:  "gemini-test",
			Messages: []providers.WireMessage{{Role: "tool", Content: "x"}},
		})
		if err == nil || !strings.Contains(err.Error(), `unsupported wire role "tool"`) {
			t.Fatalf("err=%v, want unsupported wire role", err)
		}
		if len(*reqs) != 0 {
			t.Errorf("sent %d requests for an invalid role", len(*reqs))
		}
	})
	t.Run("unparseable base url", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, badBaseURL, providers.Deps{})
		_, err := d.CreateCachedContent(context.Background(), valid)
		if err == nil || !strings.Contains(err.Error(), "build cached_content URL") {
			t.Fatalf("err=%v, want a URL build error", err)
		}
	})
	t.Run("transport error", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, closedServerURL(t)+"/v1beta", providers.Deps{})
		_, err := d.CreateCachedContent(context.Background(), valid)
		if err == nil || !strings.Contains(err.Error(), "google: cached_content create:") {
			t.Fatalf("err=%v, want a wrapped transport error", err)
		}
		if strings.Contains(err.Error(), "test-key") {
			t.Errorf("error leaks the API key: %v", err)
		}
	})
	t.Run("response is not json", func(t *testing.T) {
		t.Parallel()
		srv, _ := recordingServer(t, http.StatusOK, `<html>`)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		cc, err := d.CreateCachedContent(context.Background(), valid)
		if err == nil || !strings.Contains(err.Error(), "decode cached_content response") {
			t.Fatalf("cc=%v err=%v, want a decode error", cc, err)
		}
	})
}

func TestGetCachedContent_Failures(t *testing.T) {
	t.Parallel()
	t.Run("http error carries status and body", func(t *testing.T) {
		t.Parallel()
		srv, reqs := recordingServer(t, http.StatusNotFound, ` {"error":"gone"} `)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		_, err := d.GetCachedContent(context.Background(), "cachedContents/c1")
		if err == nil || !strings.Contains(err.Error(), `HTTP 404: {"error":"gone"}`) {
			t.Fatalf("err=%v, want HTTP 404 with the trimmed body", err)
		}
		r := (*reqs)[0]
		if r.method != http.MethodGet || r.path != "/v1beta/cachedContents/c1" {
			t.Errorf("request=%s %s, want GET /v1beta/cachedContents/c1", r.method, r.path)
		}
		if r.header.Get("x-goog-api-key") != "test-key" {
			t.Errorf("missing x-goog-api-key header")
		}
	})
	t.Run("response is not json", func(t *testing.T) {
		t.Parallel()
		srv, _ := recordingServer(t, http.StatusOK, `nope`)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		_, err := d.GetCachedContent(context.Background(), "cachedContents/c1")
		if err == nil || !strings.Contains(err.Error(), "decode cached_content") {
			t.Fatalf("err=%v, want a decode error", err)
		}
	})
	t.Run("unparseable base url", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, badBaseURL, providers.Deps{})
		_, err := d.GetCachedContent(context.Background(), "cachedContents/c1")
		if err == nil || !strings.Contains(err.Error(), "build cached_content URL") {
			t.Fatalf("err=%v, want a URL build error", err)
		}
	})
	t.Run("transport error", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, closedServerURL(t)+"/v1beta", providers.Deps{})
		_, err := d.GetCachedContent(context.Background(), "cachedContents/c1")
		if err == nil || !strings.Contains(err.Error(), "google: cached_content get:") {
			t.Fatalf("err=%v, want a wrapped transport error", err)
		}
	})
}

func TestDeleteCachedContent_Failures(t *testing.T) {
	t.Parallel()
	t.Run("bare id sends nothing", func(t *testing.T) {
		t.Parallel()
		srv, reqs := recordingServer(t, http.StatusOK, ``)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		err := d.DeleteCachedContent(context.Background(), "c1")
		if err == nil || !strings.Contains(err.Error(), "must start with 'cachedContents/'") {
			t.Fatalf("err=%v, want a name-shape error", err)
		}
		if len(*reqs) != 0 {
			t.Errorf("sent %d requests for a malformed name", len(*reqs))
		}
	})
	t.Run("unparseable base url", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, badBaseURL, providers.Deps{})
		err := d.DeleteCachedContent(context.Background(), "cachedContents/c1")
		if err == nil || !strings.Contains(err.Error(), "build cached_content URL") {
			t.Fatalf("err=%v, want a URL build error", err)
		}
	})
	t.Run("transport error", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, closedServerURL(t)+"/v1beta", providers.Deps{})
		err := d.DeleteCachedContent(context.Background(), "cachedContents/c1")
		if err == nil || !strings.Contains(err.Error(), "google: cached_content delete:") {
			t.Fatalf("err=%v, want a wrapped transport error", err)
		}
	})
}

// ---------- explicit cache refs -----------------------------------------

func TestCreateExplicitCacheRef_RequestsOneHourAndReportsExpiry(t *testing.T) {
	t.Parallel()
	srv, reqs := recordingServer(t, http.StatusOK, `{"name":"cachedContents/ref1"}`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	before := time.Now()
	name, expires, err := d.CreateExplicitCacheRef(context.Background(), "gemini-test", []providers.WireMessage{
		{Role: "system", Content: "rules"},
		{Role: "user", Content: "long prefix"},
	})
	after := time.Now()
	if err != nil {
		t.Fatalf("CreateExplicitCacheRef: %v", err)
	}
	if name != "cachedContents/ref1" {
		t.Errorf("name=%q want cachedContents/ref1", name)
	}
	if expires.Before(before.Add(time.Hour)) || expires.After(after.Add(time.Hour)) {
		t.Errorf("expires=%v, want one hour after the call (between %v and %v)",
			expires, before.Add(time.Hour), after.Add(time.Hour))
	}
	assertJSONEqual(t, (*reqs)[0].body, `{
		"model": "models/gemini-test",
		"ttl": "3600s",
		"systemInstruction": {"parts": [{"text": "rules"}]},
		"contents": [{"role": "user", "parts": [{"text": "long prefix"}]}]
	}`)
}

func TestCreateExplicitCacheRef_PropagatesUpstreamRejection(t *testing.T) {
	t.Parallel()
	srv, _ := recordingServer(t, http.StatusBadRequest, `prefix too short`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	name, expires, err := d.CreateExplicitCacheRef(context.Background(), "gemini-test",
		[]providers.WireMessage{{Role: "user", Content: "hi"}})
	if err == nil || !strings.Contains(err.Error(), "HTTP 400: prefix too short") {
		t.Fatalf("err=%v, want the upstream 400", err)
	}
	if name != "" || !expires.IsZero() {
		t.Errorf("name=%q expires=%v, want zero values on error", name, expires)
	}
}

func TestApplyExplicitCacheRef(t *testing.T) {
	t.Parallel()
	d := newDriverWithBaseURL(t, "http://unused/v1beta", providers.Deps{})
	msgs := func() []providers.WireMessage {
		return []providers.WireMessage{
			{Role: "system", Content: "s"},
			{Role: "user", Content: "u1"},
			{Role: "assistant", Content: "a1"},
			{Role: "user", Content: "u2"},
		}
	}
	cases := []struct {
		name        string
		prefixCount int
		wantTail    []string
	}{
		{"trims the cached prefix", 3, []string{"u2"}},
		{"prefix covering every message leaves none", 4, []string{}},
		{"zero prefix keeps everything", 0, []string{"s", "u1", "a1", "u2"}},
		{"negative prefix keeps everything", -1, []string{"s", "u1", "a1", "u2"}},
		{"prefix longer than the history keeps everything", 5, []string{"s", "u1", "a1", "u2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := providers.SendRequest{Messages: msgs()}
			d.ApplyExplicitCacheRef(&req, "cachedContents/ref1", tc.prefixCount)

			got := []string{}
			for _, m := range req.Messages {
				got = append(got, m.Content)
			}
			if strings.Join(got, ",") != strings.Join(tc.wantTail, ",") {
				t.Errorf("messages=%v want %v", got, tc.wantTail)
			}
			if req.Settings.Google == nil || req.Settings.Google.CachedContent == nil ||
				*req.Settings.Google.CachedContent != "cachedContents/ref1" {
				t.Errorf("CachedContent not set on Google extras: %+v", req.Settings.Google)
			}
		})
	}

	t.Run("keeps existing google extras", func(t *testing.T) {
		t.Parallel()
		n := 2
		req := providers.SendRequest{
			Messages: msgs(),
			Settings: providers.CallSettings{Google: &providers.GoogleExtras{CandidateCount: &n}},
		}
		d.ApplyExplicitCacheRef(&req, "cachedContents/ref2", 1)
		if req.Settings.Google.CandidateCount == nil || *req.Settings.Google.CandidateCount != 2 {
			t.Errorf("CandidateCount was dropped: %+v", req.Settings.Google)
		}
		if *req.Settings.Google.CachedContent != "cachedContents/ref2" {
			t.Errorf("CachedContent=%q want cachedContents/ref2", *req.Settings.Google.CachedContent)
		}
	})
}

func TestDeleteExplicitCacheRef(t *testing.T) {
	t.Parallel()
	srv, reqs := recordingServer(t, http.StatusOK, `{}`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	if err := d.DeleteExplicitCacheRef(context.Background(), "cachedContents/ref1"); err != nil {
		t.Fatalf("DeleteExplicitCacheRef: %v", err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(*reqs))
	}
	r := (*reqs)[0]
	if r.method != http.MethodDelete || r.path != "/v1beta/cachedContents/ref1" {
		t.Errorf("request=%s %s, want DELETE /v1beta/cachedContents/ref1", r.method, r.path)
	}

	if err := d.DeleteExplicitCacheRef(context.Background(), "ref1"); err == nil {
		t.Error("want an error for a ref without the cachedContents/ prefix")
	}
}

// ---------- countTokens --------------------------------------------------

func TestCountTokens_Failures(t *testing.T) {
	t.Parallel()
	user := []providers.WireMessage{{Role: "user", Content: "hi"}}

	t.Run("unsupported role sends nothing", func(t *testing.T) {
		t.Parallel()
		srv, reqs := recordingServer(t, http.StatusOK, `{"totalTokens":1}`)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		n, err := d.CountTokens(context.Background(), "gemini-test",
			[]providers.WireMessage{{Role: "tool", Content: "x"}})
		if err == nil || !strings.Contains(err.Error(), `unsupported wire role "tool"`) || n != 0 {
			t.Fatalf("n=%d err=%v, want unsupported wire role", n, err)
		}
		if len(*reqs) != 0 {
			t.Errorf("sent %d requests for an invalid role", len(*reqs))
		}
	})
	t.Run("tool input that is not json cannot be encoded", func(t *testing.T) {
		t.Parallel()
		srv, reqs := recordingServer(t, http.StatusOK, `{"totalTokens":1}`)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		_, err := d.CountTokens(context.Background(), "gemini-test", []providers.WireMessage{{
			Role:     "assistant",
			ToolUses: []providers.ToolUseBlock{{ID: "x", Name: "f", Input: json.RawMessage(`{broken`)}},
		}})
		if err == nil || !strings.Contains(err.Error(), "marshal count_tokens request") {
			t.Fatalf("err=%v, want a marshal error", err)
		}
		if len(*reqs) != 0 {
			t.Errorf("sent %d requests with an unencodable body", len(*reqs))
		}
	})
	t.Run("unparseable base url", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, badBaseURL, providers.Deps{})
		_, err := d.CountTokens(context.Background(), "gemini-test", user)
		if err == nil || !strings.Contains(err.Error(), "build count_tokens URL") {
			t.Fatalf("err=%v, want a URL build error", err)
		}
	})
	t.Run("transport error", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, closedServerURL(t)+"/v1beta", providers.Deps{})
		_, err := d.CountTokens(context.Background(), "gemini-test", user)
		if err == nil || !strings.Contains(err.Error(), "google: count_tokens:") {
			t.Fatalf("err=%v, want a wrapped transport error", err)
		}
	})
	t.Run("response is not json", func(t *testing.T) {
		t.Parallel()
		srv, _ := recordingServer(t, http.StatusOK, `<html>`)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		n, err := d.CountTokens(context.Background(), "gemini-test", user)
		if err == nil || !strings.Contains(err.Error(), "decode count_tokens") || n != 0 {
			t.Fatalf("n=%d err=%v, want a decode error", n, err)
		}
	})
}

func TestCountTokens_EscapesModelIDAndOmitsGenerationFields(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.EscapedPath(); got != "/v1beta/models/tuned%2Fmodel:countTokens" {
			t.Errorf("escaped path=%q, want the slash in the model id escaped", got)
		}
		b, _ := io.ReadAll(r.Body)
		assertJSONEqual(t, string(b), `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		_, _ = io.WriteString(w, `{"totalTokens":7}`)
	}))
	defer srv.Close()
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	n, err := d.CountTokens(context.Background(), "tuned/model",
		[]providers.WireMessage{{Role: "user", Content: "hi"}})
	if err != nil || n != 7 {
		t.Fatalf("n=%d err=%v, want 7", n, err)
	}
}

// ---------- model discovery ---------------------------------------------

func TestDiscoverModels_FollowsPagination(t *testing.T) {
	t.Parallel()
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" {
			t.Errorf("path=%q want /v1beta/models", r.URL.Path)
		}
		if got := r.URL.Query().Get("pageSize"); got != "1000" {
			t.Errorf("pageSize=%q want 1000", got)
		}
		tok := r.URL.Query().Get("pageToken")
		tokens = append(tokens, tok)
		switch tok {
		case "":
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-a","displayName":"A"}],"nextPageToken":"p2"}`)
		case "p2":
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-b"}]}`)
		default:
			t.Errorf("unexpected pageToken %q", tok)
		}
	}))
	defer srv.Close()
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	models, err := d.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if strings.Join(tokens, ",") != ",p2" {
		t.Errorf("page tokens requested=%q, want first page then p2", tokens)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2: %+v", len(models), models)
	}
	if models[0].ID != "gemini-a" || models[0].DisplayName != "A" {
		t.Errorf("models[0]=%+v, want gemini-a / A", models[0])
	}
	// No displayName upstream: the id stands in.
	if models[1].ID != "gemini-b" || models[1].DisplayName != "gemini-b" {
		t.Errorf("models[1]=%+v, want gemini-b with its id as display name", models[1])
	}
}

func TestDiscoverModels_SecondPageFailureFailsTheWholeListing(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-a"}],"nextPageToken":"p2"}`)
			return
		}
		http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	models, err := d.DiscoverModels(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 503: backend unavailable") {
		t.Fatalf("err=%v, want the second page's 503", err)
	}
	if models != nil {
		t.Errorf("models=%+v, want none when a page fails", models)
	}
}

func TestDiscoverModels_Failures(t *testing.T) {
	t.Parallel()
	t.Run("unparseable base url", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, badBaseURL, providers.Deps{})
		_, err := d.DiscoverModels(context.Background())
		if err == nil || !strings.Contains(err.Error(), "parse models URL") {
			t.Fatalf("err=%v, want a URL parse error", err)
		}
	})
	t.Run("transport error", func(t *testing.T) {
		t.Parallel()
		d := newDriverWithBaseURL(t, closedServerURL(t)+"/v1beta", providers.Deps{})
		_, err := d.DiscoverModels(context.Background())
		if err == nil || !strings.Contains(err.Error(), "google: list models:") {
			t.Fatalf("err=%v, want a wrapped transport error", err)
		}
		if strings.Contains(err.Error(), "test-key") {
			t.Errorf("error leaks the API key: %v", err)
		}
	})
	t.Run("response is not json", func(t *testing.T) {
		t.Parallel()
		srv, _ := recordingServer(t, http.StatusOK, `<html>`)
		d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})
		_, err := d.DiscoverModels(context.Background())
		if err == nil || !strings.Contains(err.Error(), "decode models") {
			t.Fatalf("err=%v, want a decode error", err)
		}
	})
}

// failingCatalog fails every model lookup with a non-NotFound error.
type failingCatalog struct {
	fakeCatalog
	err error
}

func (f *failingCatalog) LookupModel(context.Context, string, string) (*modelmeta.Model, error) {
	return nil, f.err
}

func TestDiscoverModels_CatalogFailureIsLoggedAndFallsBackToDriver(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(modelsHandler(t, []string{"gemini-a"}, nil))
	defer srv.Close()

	var logs bytes.Buffer
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{
		Catalog: &failingCatalog{err: errors.New("catalog db down")},
		Logger:  slog.New(slog.NewTextHandler(&logs, nil)),
	})

	models, err := d.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 1 || models[0].ID != "gemini-a" {
		t.Fatalf("models=%+v, want gemini-a", models)
	}
	if models[0].MetadataSource != modelmeta.SourceDriver {
		t.Errorf("MetadataSource=%q want driver", models[0].MetadataSource)
	}
	if models[0].DisplayName != "Gemini-a" || models[0].ContextWindow != 0 || models[0].Pricing != nil {
		t.Errorf("model carries catalog data despite the lookup failing: %+v", models[0])
	}
	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "catalog lookup failed") ||
		!strings.Contains(out, "model_id=gemini-a") || !strings.Contains(out, "catalog db down") {
		t.Errorf("warning not logged with model id and cause: %q", out)
	}
}

func TestDiscoverModels_CatalogMissIsNotLogged(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(modelsHandler(t, []string{"gemini-a"}, nil))
	defer srv.Close()

	var logs bytes.Buffer
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{
		Catalog: &fakeCatalog{},
		Logger:  slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if _, err := d.DiscoverModels(context.Background()); err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if logs.Len() != 0 {
		t.Errorf("a plain catalog miss should be silent, logged: %q", logs.String())
	}
}

func TestDiscoverModels_CatalogEntryWithoutOptionalFields(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(modelsHandler(t, []string{"gemini-a"}, nil))
	defer srv.Close()

	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{
		Catalog: &fakeCatalog{models: map[string]*modelmeta.Model{
			"gemini-a": {ContextWindow: 1000},
		}},
	})
	models, err := d.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	m := models[0]
	if m.MetadataSource != modelmeta.SourceCatalog || m.ContextWindow != 1000 {
		t.Errorf("model=%+v, want catalog-sourced with context window 1000", m)
	}
	// The catalog has no display name, pricing, modalities or cutoff, so
	// the upstream name stays and the rest is left empty.
	if m.DisplayName != "Gemini-a" || m.Pricing != nil || m.Modalities != nil || m.KnowledgeCutoff != "" {
		t.Errorf("optional fields should be untouched: %+v", m)
	}
}

func TestLogger_FallsBackToDefault(t *testing.T) {
	t.Parallel()
	d := newDriverWithBaseURL(t, "http://unused/v1beta", providers.Deps{})
	if d.logger() != slog.Default() {
		t.Error("logger() should return slog.Default() when none is injected")
	}
	injected := slog.New(slog.NewTextHandler(io.Discard, nil))
	d = newDriverWithBaseURL(t, "http://unused/v1beta", providers.Deps{Logger: injected})
	if d.logger() != injected {
		t.Error("logger() should return the injected logger")
	}
}
