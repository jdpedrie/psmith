package grok

import (
	"context"
	"encoding/json"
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
	if _, err := New(json.RawMessage(`{not json`)); err == nil || !strings.Contains(err.Error(), "grok speech config") {
		t.Errorf("malformed config: err=%v", err)
	}
	if _, err := New(nil); err == nil || !strings.Contains(err.Error(), "api_key is required") {
		t.Errorf("empty config: err=%v", err)
	}
	d, err := New(json.RawMessage(`{"api_key":"k"}`))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if d.cfg.BaseURL != "https://api.x.ai" {
		t.Errorf("default base URL=%q", d.cfg.BaseURL)
	}
	d, err = New(json.RawMessage(`{"api_key":"k","base_url":"http://proxy.test///"}`))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if d.cfg.BaseURL != "http://proxy.test" {
		t.Errorf("trailing slashes not trimmed: %q", d.cfg.BaseURL)
	}
}

// The package registers itself under "grok": speech.Build must reach New,
// including its validation.
func TestRegisteredKind(t *testing.T) {
	t.Parallel()
	if _, err := speech.Build("grok", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "api_key") {
		t.Errorf("Build with no key: err=%v", err)
	}
	srv, reqs := newCaptureServer(t, []byte{1, 2})
	defer srv.Close()
	cfg, _ := json.Marshal(Config{APIKey: "via-registry", BaseURL: srv.URL})
	syn, err := speech.Build("grok", cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	audio, err := drain(syn.Synthesize(t.Context(), speech.Request{Voice: "rex", Speed: 0.1}, oneSegment("Hello there.")))
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if string(audio) != "\x01\x02" {
		t.Errorf("audio=%v", audio)
	}
	got := reqs()
	if len(got) != 1 || got[0].auth != "Bearer via-registry" || got[0].VoiceID != "rex" || got[0].Language != "auto" {
		t.Fatalf("request=%+v", got)
	}
	if got[0].Speed != 0.7 {
		t.Errorf("speed=%v; values under the documented floor clamp to 0.7", got[0].Speed)
	}
	if got[0].OutputFormat.Codec != "pcm" || got[0].OutputFormat.SampleRate != speech.SampleRate {
		t.Errorf("output_format=%+v", got[0].OutputFormat)
	}
}

func TestSynthesize_UnsetSpeedOmitted(t *testing.T) {
	t.Parallel()
	var raw map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&raw)
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type=%q", ct)
		}
		_, _ = w.Write([]byte{1})
	}))
	defer srv.Close()
	cfg, _ := json.Marshal(Config{APIKey: "k", BaseURL: srv.URL})
	d, _ := New(cfg)
	if _, err := drain(d.Synthesize(t.Context(), speech.Request{}, oneSegment("Hi."))); err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if _, ok := raw["speed"]; ok {
		t.Errorf("speed sent when unset: %v", raw)
	}
	if raw["optimize_streaming_latency"] != float64(2) {
		t.Errorf("optimize_streaming_latency=%v", raw["optimize_streaming_latency"])
	}
}

func TestSynthesize_ProviderStatusSurfacesTyped(t *testing.T) {
	t.Parallel()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"no tts on this key"}`))
	}))
	defer srv.Close()
	cfg, _ := json.Marshal(Config{APIKey: "k", BaseURL: srv.URL})
	d, _ := New(cfg)
	_, err := drain(d.Synthesize(t.Context(), speech.Request{}, oneSegment("Hi.")))
	pse, ok := err.(*speech.ProviderStatusError)
	if !ok || pse.StatusCode != 403 || !strings.Contains(pse.Excerpt, "no tts on this key") {
		t.Fatalf("err=%v", err)
	}
	if calls != 1 {
		t.Errorf("a 403 must not be retried; calls=%d", calls)
	}
}

// A transport failure is wrapped with the driver's name. The handler cancels
// the request context before dropping the connection so the shared engine's
// retry loop stops at once.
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
	cfg, _ := json.Marshal(Config{APIKey: "k", BaseURL: srv.URL})
	d, _ := New(cfg)
	_, err := drain(d.Synthesize(ctx, speech.Request{}, oneSegment("Hi.")))
	if err == nil || !strings.HasPrefix(err.Error(), "grok speech: ") {
		t.Errorf("err=%v", err)
	}
}

func TestSynthesize_InvalidBaseURLFailsBeforeSending(t *testing.T) {
	t.Parallel()
	d, err := New(json.RawMessage(`{"api_key":"k","base_url":"http://bad\u007fhost"}`))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = drain(d.Synthesize(t.Context(), speech.Request{}, oneSegment("Hi.")))
	if err == nil || !strings.Contains(err.Error(), "invalid control character in URL") {
		t.Fatalf("err=%v", err)
	}
}
