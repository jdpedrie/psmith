package modelmeta

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func snapshotOf(at time.Time, providers ...ProviderSnapshot) Snapshot {
	return Snapshot{FetchedAt: at, Providers: providers}
}

func providerWith(id string, modelIDs ...string) ProviderSnapshot {
	ps := ProviderSnapshot{Provider: Provider{ID: id, Name: strings.ToUpper(id)}}
	for _, m := range modelIDs {
		ps.Models = append(ps.Models, ModelSnapshot{Model: Model{ProviderID: id, ID: m, DisplayName: m}})
	}
	return ps
}

// countingCatalog serves status and body, counting requests.
func countingCatalog(t *testing.T, status int, body string) (*LiveCatalog, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewLiveCatalog(&Fetcher{URL: srv.URL, Client: srv.Client()}), &calls
}

func TestNewLiveCatalog_NilFetcherUsesModelsDev(t *testing.T) {
	c := NewLiveCatalog(nil)
	if c.fetcher == nil || c.fetcher.URL != ModelsDevURL || c.fetcher.Client == nil || c.fetcher.Client.Timeout <= 0 {
		t.Errorf("fetcher = %+v, want models.dev with a bounded timeout", c.fetcher)
	}
	if c.maxAge != defaultCatalogMaxAge {
		t.Errorf("maxAge = %s", c.maxAge)
	}
}

// With nothing cached there is nothing stale to serve: every read reports the
// fetch failure rather than an empty catalog.
func TestLiveCatalog_ColdFetchFailureSurfacesFromEveryRead(t *testing.T) {
	c, calls := countingCatalog(t, http.StatusBadGateway, "down")
	ctx := context.Background()

	if m, err := c.LookupModel(ctx, "openai", "gpt-5"); err == nil || !strings.Contains(err.Error(), "HTTP 502") || m != nil {
		t.Errorf("LookupModel = %v, %v", m, err)
	}
	if p, err := c.LookupProvider(ctx, "openai"); err == nil || errors.Is(err, ErrNotFound) || p != nil {
		t.Errorf("LookupProvider = %v, %v; an outage is not NotFound", p, err)
	}
	if ps, err := c.ListProviders(ctx); err == nil || ps != nil {
		t.Errorf("ListProviders = %v, %v", ps, err)
	}
	if ms, err := c.ListModelsByProvider(ctx, "openai"); err == nil || ms != nil {
		t.Errorf("ListModelsByProvider = %v, %v", ms, err)
	}
	if got := calls.Load(); got != 4 {
		t.Errorf("%d fetches, want one per read while nothing is cached", got)
	}
	st, _ := c.Status(ctx)
	if st.ProvidersCount != 0 || st.LastRefreshAt != nil {
		t.Errorf("status after failed fetches = %+v", st)
	}
}

func TestLiveCatalog_LoadSnapshotServesWithoutFetching(t *testing.T) {
	c, calls := countingCatalog(t, http.StatusOK, fakePayload)
	ctx := context.Background()
	c.LoadSnapshot(snapshotOf(time.Now(), providerWith("acme", "zeta", "alpha", "mid"), providerWith("empty")))

	models, err := c.ListModelsByProvider(ctx, "acme")
	if err != nil {
		t.Fatalf("ListModelsByProvider: %v", err)
	}
	var ids []string
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "alpha,mid,zeta" {
		t.Errorf("models = %v, want them alphabetised", ids)
	}
	if ms, err := c.ListModelsByProvider(ctx, "empty"); err != nil || len(ms) != 0 {
		t.Errorf("provider with no models: %v, %v", ms, err)
	}

	// Results are copies: changing one must not reach the cache.
	models[0].DisplayName = "scribbled"
	again, _ := c.LookupModel(ctx, "acme", "alpha")
	if again.DisplayName != "alpha" {
		t.Errorf("cache entry changed through a returned copy: %q", again.DisplayName)
	}
	again.DisplayName = "scribbled again"
	if third, _ := c.LookupModel(ctx, "acme", "alpha"); third.DisplayName != "alpha" {
		t.Errorf("cache entry changed through a looked-up copy: %q", third.DisplayName)
	}
	p, err := c.LookupProvider(ctx, "acme")
	if err != nil || p.Name != "ACME" {
		t.Fatalf("LookupProvider = %+v, %v", p, err)
	}
	p.Name = "scribbled"
	if q, _ := c.LookupProvider(ctx, "acme"); q.Name != "ACME" {
		t.Errorf("provider entry changed through a returned copy: %q", q.Name)
	}

	// A second load replaces rather than adds.
	c.LoadSnapshot(snapshotOf(time.Now(), providerWith("other", "one")))
	if _, err := c.LookupProvider(ctx, "acme"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a replaced provider is still there: %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("%d fetches for a catalog loaded from a snapshot", calls.Load())
	}
}

func TestLiveCatalog_MergeSnapshotAddsWithoutRemoving(t *testing.T) {
	c, calls := countingCatalog(t, http.StatusOK, fakePayload)
	ctx := context.Background()
	early := time.Now().Add(-time.Hour)
	late := time.Now()

	// Into an empty catalog.
	c.MergeSnapshot(snapshotOf(late, providerWith("acme", "a1")))
	// An older snapshot adds entries but must not move the refresh time back.
	second := providerWith("acme", "a2")
	second.Provider.Name = "Acme Renamed"
	c.MergeSnapshot(snapshotOf(early, second, providerWith("globex", "g1")))

	for _, want := range [][2]string{{"acme", "a1"}, {"acme", "a2"}, {"globex", "g1"}} {
		if _, err := c.LookupModel(ctx, want[0], want[1]); err != nil {
			t.Errorf("%s/%s missing after merges: %v", want[0], want[1], err)
		}
	}
	if p, _ := c.LookupProvider(ctx, "acme"); p == nil || p.Name != "Acme Renamed" {
		t.Errorf("acme = %+v, want the later merge's provider entry", p)
	}
	st, _ := c.Status(ctx)
	if st.ProvidersCount != 2 || st.ModelsCount != 3 {
		t.Errorf("status = %+v, want 2 providers and 3 models", st)
	}
	if st.LastRefreshAt == nil || !st.LastRefreshAt.Equal(late) {
		t.Errorf("last refresh = %v, want %v (the newest snapshot merged)", st.LastRefreshAt, late)
	}
	if calls.Load() != 0 {
		t.Errorf("%d fetches for a catalog built by merging", calls.Load())
	}
}

func TestLiveCatalog_FailedRefreshKeepsTheCache(t *testing.T) {
	c, _ := countingCatalog(t, http.StatusInternalServerError, "")
	loadedAt := time.Now()
	c.LoadSnapshot(snapshotOf(loadedAt, providerWith("acme", "a1")))

	if err := c.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("Refresh err = %v", err)
	}
	if _, err := c.LookupModel(context.Background(), "acme", "a1"); err != nil {
		t.Errorf("cache lost to a failed refresh: %v", err)
	}
	st, _ := c.Status(context.Background())
	if st.LastRefreshAt == nil || !st.LastRefreshAt.Equal(loadedAt) {
		t.Errorf("last refresh = %v, want it unmoved by the failure", st.LastRefreshAt)
	}
}

// Past maxAge, a refresh is attempted at most once per backoff window: during
// an outage lookups must not each pay for a doomed request.
func TestLiveCatalog_StaleWithinRetryBackoffServesStaleWithoutFetching(t *testing.T) {
	c, calls := countingCatalog(t, http.StatusOK, fakePayload)
	c.LoadSnapshot(snapshotOf(time.Now().Add(-c.maxAge-time.Hour), providerWith("acme", "a1")))
	c.mu.Lock()
	c.lastAttempt = time.Now()
	c.mu.Unlock()

	if _, err := c.LookupModel(context.Background(), "acme", "a1"); err != nil {
		t.Fatalf("stale lookup: %v", err)
	}
	if _, err := c.LookupModel(context.Background(), "openai", "gpt-5"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v; the stale snapshot has no gpt-5 and no refresh should have brought it", err)
	}
	if calls.Load() != 0 {
		t.Errorf("%d fetches inside the retry backoff, want 0", calls.Load())
	}
}

func TestLiveCatalog_StaleWhileAnotherCallerRefreshesServesStale(t *testing.T) {
	c, calls := countingCatalog(t, http.StatusOK, fakePayload)
	c.LoadSnapshot(snapshotOf(time.Now().Add(-c.maxAge-time.Hour), providerWith("acme", "a1")))
	c.mu.Lock()
	c.fetching = true
	c.mu.Unlock()

	if _, err := c.LookupModel(context.Background(), "acme", "a1"); err != nil {
		t.Fatalf("stale lookup: %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("%d fetches while another caller holds the refresh, want 0", calls.Load())
	}
	c.mu.RLock()
	stillFetching := c.fetching
	c.mu.RUnlock()
	if !stillFetching {
		t.Error("a caller that did not claim the refresh cleared the claim")
	}
}

// A non-positive maxAge means the snapshot never goes stale.
func TestLiveCatalog_ZeroMaxAgeNeverRefetches(t *testing.T) {
	c, calls := countingCatalog(t, http.StatusOK, fakePayload)
	c.maxAge = 0
	c.LoadSnapshot(snapshotOf(time.Now().Add(-1000*time.Hour), providerWith("acme", "a1")))
	if _, err := c.LookupModel(context.Background(), "acme", "a1"); err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("%d fetches with expiry disabled", calls.Load())
	}
}

func TestFetcher_Failures(t *testing.T) {
	ctx := context.Background()

	t.Run("malformed address", func(t *testing.T) {
		f := &Fetcher{URL: "http://bad host/", Client: http.DefaultClient}
		if _, err := f.Fetch(ctx); err == nil {
			t.Error("Fetch succeeded")
		}
	})
	t.Run("nothing listening", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()
		if _, err := (&Fetcher{URL: url, Client: http.DefaultClient}).Fetch(ctx); err == nil {
			t.Error("Fetch succeeded")
		}
	})
	t.Run("non-200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(fakePayload))
		}))
		defer srv.Close()
		snap, err := (&Fetcher{URL: srv.URL, Client: srv.Client()}).Fetch(ctx)
		if err == nil || !strings.Contains(err.Error(), "HTTP 429") {
			t.Errorf("err = %v", err)
		}
		if len(snap.Providers) != 0 {
			t.Error("a refused response's body was parsed anyway")
		}
	})
	t.Run("body cut short", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			// Promise more bytes than are sent.
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n{\"openai\":")
			_ = buf.Flush()
		}))
		defer srv.Close()
		if _, err := (&Fetcher{URL: srv.URL, Client: srv.Client()}).Fetch(ctx); err == nil {
			t.Error("Fetch succeeded on a truncated body")
		}
	})
	t.Run("not json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<html>maintenance</html>"))
		}))
		defer srv.Close()
		if _, err := (&Fetcher{URL: srv.URL, Client: srv.Client()}).Fetch(ctx); err == nil || !strings.Contains(err.Error(), "parse payload") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := (&Fetcher{URL: "http://" + l.Addr().String(), Client: http.DefaultClient}).Fetch(cctx); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

func TestFetcher_StampsTheSnapshotWithFetchTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(fakePayload))
	}))
	defer srv.Close()
	before := time.Now().UTC().Add(-time.Second)
	snap, err := (&Fetcher{URL: srv.URL, Client: srv.Client()}).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(snap.Providers) != 2 {
		t.Errorf("providers = %d, want 2", len(snap.Providers))
	}
	if snap.FetchedAt.Before(before) || snap.FetchedAt.After(time.Now().UTC().Add(time.Second)) || snap.FetchedAt.Location() != time.UTC {
		t.Errorf("FetchedAt = %v", snap.FetchedAt)
	}
}

func TestNewFetcher_Defaults(t *testing.T) {
	f := NewFetcher()
	if f.URL != ModelsDevURL || f.Client == nil || f.Client.Timeout != 30*time.Second {
		t.Errorf("NewFetcher() = %+v", f)
	}
}

// One malformed entry must not cost the whole import.
func TestParseSnapshot_SkipsMalformedEntriesAndFillsIDsFromKeys(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	snap, err := ParseSnapshot([]byte(`{
		"broken-provider": 42,
		"keyed": {
			"name": "Keyed",
			"env": ["", "KEYED_API_KEY"],
			"api": "https://api.keyed.test",
			"doc": "https://docs.keyed.test",
			"npm": "@keyed/sdk",
			"models": {
				"broken-model": "nope",
				"model-from-key": {
					"name": "From Key",
					"knowledge": "2025-03",
					"reasoning": true,
					"tool_call": true,
					"modalities": {"input": ["text", "image"], "output": ["text", "image", "audio"]},
					"cost": {"input": 1, "output": 2, "cache_write": 3}
				},
				"undated": {"id": "explicit-id", "name": "Undated", "knowledge": "sometime last year"}
			}
		}
	}`), at)
	if err != nil {
		t.Fatalf("ParseSnapshot: %v", err)
	}
	if len(snap.Providers) != 1 {
		t.Fatalf("providers = %d, want the one parseable entry", len(snap.Providers))
	}
	ps := snap.Providers[0]
	want := Provider{ID: "keyed", Name: "Keyed", APIBase: "https://api.keyed.test", EnvKey: "KEYED_API_KEY",
		DocURL: "https://docs.keyed.test", NPM: "@keyed/sdk", FetchedAt: at}
	if ps.Provider != want {
		t.Errorf("provider = %+v\nwant       %+v", ps.Provider, want)
	}
	if len(ps.Models) != 2 {
		t.Fatalf("models = %d, want the two parseable ones", len(ps.Models))
	}
	byID := map[string]Model{}
	for _, m := range ps.Models {
		byID[m.Model.ID] = m.Model
		if len(m.RawJSON) == 0 {
			t.Errorf("%s: raw JSON not kept", m.Model.ID)
		}
	}
	m, ok := byID["model-from-key"]
	if !ok {
		t.Fatalf("model ids = %v, want the map key to stand in for a missing id", byID)
	}
	if m.ProviderID != "keyed" || m.KnowledgeCutoff == nil || !m.KnowledgeCutoff.Equal(time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("model = %+v, cutoff %v", m, m.KnowledgeCutoff)
	}
	caps := m.Capabilities
	if !caps.Streaming || !caps.Thinking || !caps.ToolUse || !caps.Vision || !caps.PromptCaching || !caps.GeneratesImages {
		t.Errorf("capabilities = %+v, want all set", caps)
	}
	if strings.Join(m.Modalities, ",") != "text,image,audio" {
		t.Errorf("modalities = %v, want each once", m.Modalities)
	}
	if m.Pricing == nil || m.Pricing.CacheWritePerMillion != 3 || m.Pricing.InputPerMillion != 1 {
		t.Errorf("pricing = %+v", m.Pricing)
	}
	u, ok := byID["explicit-id"]
	if !ok {
		t.Fatalf("model ids = %v, want an explicit id to beat the map key", byID)
	}
	if u.KnowledgeCutoff != nil {
		t.Errorf("cutoff = %v from an unparseable date, want none", u.KnowledgeCutoff)
	}
	if u.Capabilities.Vision || u.Capabilities.PromptCaching || u.Capabilities.Thinking {
		t.Errorf("capabilities invented for a bare model: %+v", u.Capabilities)
	}
}

func TestHasModality_UnknownDirection(t *testing.T) {
	m := &modelsDevModalities{Input: []string{"image"}, Output: []string{"image"}}
	if hasModality(m, "sideways", "image") {
		t.Error("an unknown direction matched")
	}
	if hasModality(nil, "input", "image") {
		t.Error("nil modalities matched")
	}
}
