package openaicompat

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/server/speech"
)

func drain(frames <-chan speech.Frame, errs <-chan error) ([]byte, error) {
	var out []byte
	for f := range frames {
		out = append(out, f.PCM...)
	}
	return out, <-errs
}

func oneSegment(s string) <-chan string {
	in := make(chan string, 1)
	in <- s
	close(in)
	return in
}

func TestNew_ConfigHandling(t *testing.T) {
	t.Parallel()
	if _, err := New(json.RawMessage(`{not json`)); err == nil || !strings.Contains(err.Error(), "openai-compatible speech config") {
		t.Errorf("malformed config: err=%v", err)
	}
	d, err := New(nil)
	if err != nil {
		t.Fatalf("New(nil): %v; a keyless default config is valid", err)
	}
	if d.cfg.BaseURL != "https://api.openai.com" || d.cfg.APIKey != "" {
		t.Errorf("defaults=%+v", d.cfg)
	}
}

func TestRegisteredKind(t *testing.T) {
	t.Parallel()
	if _, err := speech.Build("openai-compatible", json.RawMessage(`[]`)); err == nil {
		t.Error("Build must surface New's config error")
	}
	srv, reqs := newCaptureServer(t, []byte{7, 8})
	defer srv.Close()
	cfg, _ := json.Marshal(Config{APIKey: "via-registry", BaseURL: srv.URL})
	syn, err := speech.Build("openai-compatible", cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	audio, err := drain(syn.Synthesize(t.Context(), speech.Request{Voice: "af_sky"}, oneSegment("Hello there.")))
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if string(audio) != "\x07\x08" {
		t.Errorf("audio=%v", audio)
	}
	got := reqs()
	if len(got) != 1 || got[0].auth != "Bearer via-registry" || got[0].Voice != "af_sky" || got[0].Input != "Hello there." {
		t.Errorf("request=%+v", got)
	}
}

func TestSynthesize_ProviderStatusSurfacesTyped(t *testing.T) {
	t.Parallel()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type=%q", ct)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`model not found`))
	}))
	defer srv.Close()
	cfg, _ := json.Marshal(Config{BaseURL: srv.URL})
	d, _ := New(cfg)
	_, err := drain(d.Synthesize(t.Context(), speech.Request{}, oneSegment("Hi.")))
	pse, ok := err.(*speech.ProviderStatusError)
	if !ok || pse.StatusCode != 404 || pse.Excerpt != "model not found" {
		t.Fatalf("err=%v", err)
	}
	if calls != 1 {
		t.Errorf("a 404 must not be retried; calls=%d", calls)
	}
}

// The handler cancels the request context before dropping the connection so
// the shared engine's retry loop stops at once.
func TestSynthesize_TransportErrorWrapped(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer srv.Close()
	cfg, _ := json.Marshal(Config{BaseURL: srv.URL})
	d, _ := New(cfg)
	_, err := drain(d.Synthesize(ctx, speech.Request{}, oneSegment("Hi.")))
	if err == nil || !strings.HasPrefix(err.Error(), "openai-compatible speech: ") {
		t.Errorf("err=%v", err)
	}
}

func TestSynthesize_InvalidBaseURLFailsBeforeSending(t *testing.T) {
	t.Parallel()
	d, err := New(json.RawMessage(`{"base_url":"http://bad\u007fhost"}`))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = drain(d.Synthesize(t.Context(), speech.Request{}, oneSegment("Hi.")))
	if err == nil || !strings.Contains(err.Error(), "invalid control character in URL") {
		t.Fatalf("err=%v", err)
	}
}

// Speed passes through unclamped, so a non-finite value can't be encoded and
// no request is sent.
func TestSynthesize_UnencodableSpeedFailsBeforeSending(t *testing.T) {
	t.Parallel()
	srv, reqs := newCaptureServer(t, []byte{1})
	defer srv.Close()
	cfg, _ := json.Marshal(Config{BaseURL: srv.URL})
	d, _ := New(cfg)
	_, err := drain(d.Synthesize(t.Context(), speech.Request{Speed: math.Inf(1)}, oneSegment("Hi.")))
	if err == nil || !strings.Contains(err.Error(), "unsupported value") {
		t.Fatalf("err=%v", err)
	}
	if n := len(reqs()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}
