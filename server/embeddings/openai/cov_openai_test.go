package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/embeddings"
)

func TestNewEmbedder_ConfigErrorsAndFallbacks(t *testing.T) {
	t.Parallel()
	if _, err := newEmbedder([]byte(`{bad`)); err == nil || !strings.Contains(err.Error(), "openai: parse config") {
		t.Errorf("malformed JSON: err=%v", err)
	}

	// Explicit zero values fall back to the defaults instead of sticking.
	e, err := newEmbedder([]byte(`{"base_url":"","model":"","dimensions":-4,"timeout":"250ms"}`))
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	em := e.(*embedder)
	if em.cfg.BaseURL != defaultBaseURL || em.Model() != defaultModel || em.Dimensions() != defaultDimensions {
		t.Errorf("cfg=%+v", em.cfg)
	}
	if em.client.Timeout != 250*time.Millisecond {
		t.Errorf("timeout=%v want 250ms", em.client.Timeout)
	}

	e, err = newEmbedder(nil)
	if err != nil {
		t.Fatalf("newEmbedder(nil): %v", err)
	}
	if e.(*embedder).client.Timeout != defaultTimeout {
		t.Errorf("default timeout=%v", e.(*embedder).client.Timeout)
	}
}

func TestRegisteredUnderStableName(t *testing.T) {
	t.Parallel()
	if !embeddings.IsRegistered("openai") {
		t.Fatal(`"openai" is not registered; existing config rows would be orphaned`)
	}
	e, err := embeddings.Build("openai", []byte(`{"model":"m","dimensions":5}`))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if e.Model() != "m" || e.Dimensions() != 5 {
		t.Errorf("model=%q dims=%d", e.Model(), e.Dimensions())
	}
	if _, err := embeddings.Build("openai", []byte(`{"timeout":"soon"}`)); err == nil {
		t.Error("Build must surface constructor errors")
	}
}

func TestEmbed_TransportAndRequestErrors(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	e := newWithConfig(t, url, nil)
	if _, err := e.Embed(t.Context(), []string{"a"}); err == nil || !strings.HasPrefix(err.Error(), "openai: HTTP: ") {
		t.Errorf("closed server: err=%v", err)
	}

	e = newWithConfig(t, "http://bad\x7fhost", nil)
	if _, err := e.Embed(t.Context(), []string{"a"}); err == nil || !strings.HasPrefix(err.Error(), "openai: build request: ") {
		t.Errorf("invalid base URL: err=%v", err)
	}

	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer hang.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e = newWithConfig(t, hang.URL, nil)
	if _, err := e.Embed(ctx, []string{"a"}); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("cancelled context: err=%v", err)
	}
}

func TestEmbed_MalformedResponseBody(t *testing.T) {
	t.Parallel()
	srv := fakeOpenAI(t, http.StatusOK, `{"data":[{"embedding":"not a vector"}]}`, nil, nil)
	e := newWithConfig(t, srv.URL, nil)
	if _, err := e.Embed(t.Context(), []string{"a"}); err == nil || !strings.HasPrefix(err.Error(), "openai: decode response: ") {
		t.Errorf("err=%v", err)
	}

	srv = fakeOpenAI(t, http.StatusOK, `<html>gateway</html>`, nil, nil)
	e = newWithConfig(t, srv.URL, nil)
	if _, err := e.Embed(t.Context(), []string{"a"}); err == nil || !strings.HasPrefix(err.Error(), "openai: decode response: ") {
		t.Errorf("html body: err=%v", err)
	}
}

func TestEmbed_NonOKStatusCarriesBody(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusCreated, http.StatusUnauthorized, http.StatusTooManyRequests} {
		srv := fakeOpenAI(t, status, `{"error":"quota"}`, nil, nil)
		e := newWithConfig(t, srv.URL, nil)
		_, err := e.Embed(t.Context(), []string{"a"})
		if want := fmt.Sprintf(`openai: HTTP %d: {"error":"quota"}`, status); err == nil || err.Error() != want {
			t.Errorf("status %d: err=%v", status, err)
		}
	}
}
