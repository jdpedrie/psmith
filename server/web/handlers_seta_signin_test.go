package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/providerauth/authtest"
	"github.com/jdpedrie/psmith/server/store"
)

// Connecting a provider by signing in, against the stand-in for OpenRouter
// and ChatGPT. Requests name the host the browser used, because which host
// that is decides who catches the provider's redirect.

type signInEnv struct {
	*saEnv
	fake *authtest.Fake
}

func newSignInEnv(t *testing.T) *signInEnv {
	t.Helper()
	fake := authtest.New(t)
	return &signInEnv{saEnv: newSAEnvAuth(t, false, fake.Manager()), fake: fake}
}

// at runs a signed-in request as a browser that reached psmithd by host.
func (e *saEnv) at(host, method, target string, form url.Values) *httptest.ResponseRecorder {
	e.t.Helper()
	body := ""
	if form != nil {
		body = form.Encode()
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body)).WithContext(e.ctx)
	req.Host = host
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	mux := http.NewServeMux()
	e.h.mountSettingsAWith(mux, func(next http.HandlerFunc) http.HandlerFunc { return next })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// callback delivers a provider's redirect the way a browser does: through
// the routes as mounted, with no session.
func (e *saEnv) callback(host, target string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest("GET", target, nil)
	req.Host = host
	mux := http.NewServeMux()
	e.h.Mount(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// pathOf is the path and query of an address the provider redirected to.
func pathOf(t *testing.T, raw string) (host, target string) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host, u.RequestURI()
}

func (e *saEnv) providers() []*psmithv1.UserModelProvider {
	e.t.Helper()
	resp, err := e.models.ListUserModelProviders(e.ctx, connect.NewRequest(&psmithv1.ListUserModelProvidersRequest{}))
	if err != nil {
		e.t.Fatal(err)
	}
	return resp.Msg.GetProviders()
}

// storedConfig is a provider's config as the server keeps it, tokens and all.
func (e *saEnv) storedConfig(id string) map[string]any {
	e.t.Helper()
	row, err := e.q.GetUserModelProvider(e.ctx, uuid.MustParse(id))
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(row.ConfigEncrypted, &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// signInChatGPT connects ChatGPT from a browser on this machine and returns
// the new provider's id.
func (e *signInEnv) signInChatGPT() string {
	e.t.Helper()
	rec := e.at("localhost:8123", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
	authorize := e.mustRedirect(rec, e.fake.Server.URL+"/chatgpt/authorize")
	host, target := pathOf(e.t, e.fake.Approve(e.t, authorize))
	loc := e.mustRedirect(e.callback(host, target), "http://localhost:8123/settings/providers/")
	return strings.TrimPrefix(loc, "http://localhost:8123/settings/providers/")
}

// signOut marks a provider's stored sign-in as rejected for good, which is
// what a refused refresh leaves behind.
func (e *saEnv) signOut(id string) {
	e.t.Helper()
	cfg := e.storedConfig(id)
	cfg["oauth"].(map[string]any)["needs_sign_in"] = true
	raw, _ := json.Marshal(cfg)
	if err := e.q.UpdateUserModelProviderEncryptedConfig(e.ctx, store.UpdateUserModelProviderEncryptedConfigParams{ID: uuid.MustParse(id), ConfigEncrypted: raw}); err != nil {
		e.t.Fatal(err)
	}
}

func TestSignIn_RedirectChoice(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind, host string
		tls        bool
		want       string
		caught     bool
	}{
		{"openrouter", "psmith.home", false, "http://psmith.home/auth/callback", true},
		{"openrouter", "psmith.home:8443", true, "https://psmith.home:8443/auth/callback", true},
		{"openrouter", "localhost:8080", false, "http://localhost:8080/auth/callback", true},
		{"chatgpt", "127.0.0.1:8080", false, "http://127.0.0.1:8080/auth/callback", true},
		{"chatgpt", "localhost:8080", false, "http://127.0.0.1:8080/auth/callback", true},
		{"chatgpt", "LocalHost:8080", false, "http://127.0.0.1:8080/auth/callback", true},
		{"chatgpt", "[::1]:8080", false, "http://127.0.0.1:8080/auth/callback", true},
		{"chatgpt", "psmith.home:8080", false, "", false},
		{"chatgpt", "127.0.0.1.evil.example:8080", false, "", false},
		{"chatgpt", "localhost", false, "", false},
		{"chatgpt", "localhost:8443", true, "", false},
	}
	for _, c := range cases {
		target := "http://" + c.host + "/"
		if c.tls {
			target = "https://" + c.host + "/"
		}
		got, caught := signInRedirect(c.kind, httptest.NewRequest("POST", target, nil))
		if got != c.want || caught != c.caught {
			t.Errorf("%s at %s (tls %v): got %q caught %v, want %q caught %v", c.kind, c.host, c.tls, got, caught, c.want, c.caught)
		}
	}
}

func TestSignIn_BookForgetsOldEntries(t *testing.T) {
	t.Parallel()
	b := &signInBook{}
	b.put("a", signInPending{origin: "http://a"})
	if p, ok := b.get("a"); !ok || p.origin != "http://a" {
		t.Fatalf("fresh entry: %+v %v", p, ok)
	}
	b.mu.Lock()
	p := b.m["a"]
	p.expires = time.Now().Add(-time.Second)
	b.m["a"] = p
	b.mu.Unlock()
	if _, ok := b.get("a"); ok {
		t.Error("an expired entry is still returned")
	}
	b.put("b", signInPending{})
	b.mu.Lock()
	_, kept := b.m["a"]
	b.mu.Unlock()
	if kept {
		t.Error("an expired entry is still held after the next put")
	}
	if _, ok := b.fail("gone", "x"); ok {
		t.Error("fail reports an entry it never had")
	}
}

// The Add provider page marks the templates that offer sign-in, gives
// ChatGPT a panel with no key fields, and puts OpenRouter's button above its
// key form.
func TestSignIn_AddProviderPage(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)

	body := e.mustOK(e.at("localhost:8123", "GET", "/settings/providers/new?t=anthropic", nil),
		`<b class="tsign"><span>ChatGPT</span><span class="ttag">Sign in</span></b>`,
		`<b class="tsign"><span>OpenRouter</span><span class="ttag">Sign in</span></b>`,
		`<b>Anthropic</b>`, `name="api_key"`)
	if n := strings.Count(body, `class="ttag"`); n != 2 {
		t.Errorf("%d tiles carry the Sign in tag, want 2", n)
	}
	if strings.Contains(body, "Connect with") || strings.Contains(body, "Continue with") {
		t.Error("a key-only provider offers sign-in")
	}

	body = e.mustOK(e.at("localhost:8123", "GET", "/settings/providers/new?t=chatgpt", nil),
		`action="/settings/providers/sign-in"`, `name="kind" value="chatgpt"`, `>Continue with ChatGPT</button>`,
		"Use the usage in your ChatGPT Plus or Pro plan. There is no API key.",
		"Opens chatgpt.com. Psmith never sees your password.",
		"What plan usage can’t do", "No temperature or output-length settings", "chatgpt.com/settings/usage")
	for _, no := range []string{`name="api_key"`, `name="base_url"`, `name="label"`, "Add provider<kbd>", "data-signin-tab", "paste-url"} {
		if strings.Contains(body, no) {
			t.Errorf("ChatGPT panel on this machine contains %q", no)
		}
	}

	// Reached from another machine, the sign-in has to open in a new tab.
	e.mustOK(e.at("psmith.home", "GET", "/settings/providers/new?t=chatgpt", nil),
		`data-signin-tab>Continue with ChatGPT</button>`, "Opens chatgpt.com in a new tab. Psmith never sees your password.")

	body = e.mustOK(e.at("psmith.home", "GET", "/settings/providers/new?t=openrouter", nil),
		`form="si-start">Connect with OpenRouter</button>`, "Creates a key in your OpenRouter account and saves it here.",
		`role="separator">or paste a key</div>`, `name="api_key"`, `action="/settings/providers"`,
		`<form id="si-start" method="post" action="/settings/providers/sign-in" hidden>`, `name="kind" value="openrouter"`,
		"Add provider<kbd>")
	if strings.Contains(body, "What plan usage can’t do") || strings.Contains(body, "data-signin-tab") {
		t.Error("OpenRouter's form carries ChatGPT's panel")
	}
	if strings.Index(body, "Connect with OpenRouter") > strings.Index(body, `name="api_key"`) {
		t.Error("the Connect button is below the key form")
	}
}

// OpenRouter comes back to this psmithd at the address the browser used.
func TestSignIn_StartOpenRouter(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	rec := e.at("psmith.home:8080", "POST", "/settings/providers/sign-in", url.Values{"kind": {"openrouter"}, "t": {"openrouter"}})
	u, err := url.Parse(e.mustRedirect(rec, e.fake.Server.URL+"/openrouter/auth?"))
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("callback_url"); got != "http://psmith.home:8080/auth/callback" {
		t.Errorf("callback_url %q", got)
	}
	if u.Query().Get("state") == "" || u.Query().Get("code_challenge") == "" {
		t.Errorf("authorize address lacks state or challenge: %s", u)
	}
}

// ChatGPT only redirects to 127.0.0.1. On this machine psmithd catches that
// itself, on the port the browser used, whatever name it browsed by.
func TestSignIn_StartChatGPTOnLoopback(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	for _, host := range []string{"localhost:8123", "127.0.0.1:8123", "[::1]:8123"} {
		rec := e.at(host, "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
		u, err := url.Parse(e.mustRedirect(rec, e.fake.Server.URL+"/chatgpt/authorize?"))
		if err != nil {
			t.Fatal(err)
		}
		if got := u.Query().Get("redirect_uri"); got != "http://127.0.0.1:8123/auth/callback" {
			t.Errorf("at %s: redirect_uri %q", host, got)
		}
	}
}

// From another machine nothing can catch ChatGPT's redirect: the flow starts
// with the default address and the page moves to the paste card.
func TestSignIn_StartChatGPTRemote(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	rec := e.at("psmith.home", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
	loc := e.mustRedirect(rec, "/settings/providers/new?t=chatgpt&flow=")
	flow := strings.TrimPrefix(loc, "/settings/providers/new?t=chatgpt&flow=")
	if flow == "" {
		t.Fatal("no flow id")
	}

	body := e.mustOK(e.at("psmith.home", "GET", loc, nil),
		"Finish in the other tab", "ChatGPT ends on a page that won’t load. That’s expected.",
		`<form id="si-finish" method="post" action="/settings/providers/sign-in/finish" hidden>`,
		`name="flow" value="`+flow+`"`, `name="t" value="chatgpt"`,
		`id="paste-url" form="si-finish" name="callback"`, `form="si-finish">Finish sign-in</button>`,
		`href="/settings/providers/new?t=chatgpt">Cancel</a>`, `target="_blank" rel="noopener">Open the sign-in page</a>`)
	if strings.Contains(body, "Continue with ChatGPT") || strings.Contains(body, `role="alert"`) {
		t.Error("the paste card shows the start button or an error before anything was pasted")
	}
	i := strings.Index(body, e.fake.Server.URL+"/chatgpt/authorize?")
	if i < 0 {
		t.Fatal("the card doesn't link to the sign-in page")
	}
	if !strings.Contains(body[i:], url.QueryEscape("http://127.0.0.1:1455/auth/callback")) {
		t.Error("the sign-in doesn't use the default paste-back address")
	}

	// Someone else opening the same address gets the card but not the link.
	other := *e.saEnv
	oid, _ := uuid.NewV7()
	other.ctx = auth.ContextWithUser(e.ctx, auth.User{ID: oid, Username: "other"})
	if body := other.mustOK(other.at("psmith.home", "GET", loc, nil)); strings.Contains(body, "/chatgpt/authorize") {
		t.Error("another user sees the sign-in address")
	}

	// A page with scripting asks for both addresses so it can open the tab.
	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}, "tab": {"1"}})
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("tab=1: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
		Next         string `json:"next"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.AuthorizeURL, e.fake.Server.URL+"/chatgpt/authorize?") || !strings.HasPrefix(out.Next, "/settings/providers/new?t=chatgpt&flow=") {
		t.Errorf("tab=1 answered %+v", out)
	}
}

// The callback finishes the sign-in with no session and adds the provider.
func TestSignIn_CallbackCreatesOpenRouterProvider(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	rec := e.at("psmith.home:8080", "POST", "/settings/providers/sign-in", url.Values{"kind": {"openrouter"}, "t": {"openrouter"}})
	host, target := pathOf(t, e.fake.Approve(t, e.mustRedirect(rec, e.fake.Server.URL)))
	if host != "psmith.home:8080" || !strings.HasPrefix(target, "/auth/callback?") {
		t.Fatalf("provider redirected to %s%s", host, target)
	}
	loc := e.mustRedirect(e.callback(host, target), "http://psmith.home:8080/settings/providers/")
	id := strings.TrimPrefix(loc, "http://psmith.home:8080/settings/providers/")

	provs := e.providers()
	if len(provs) != 1 || provs[0].GetId() != id || provs[0].GetLabel() != "OpenRouter" || provs[0].GetSignIn().GetKind() != "openrouter" {
		t.Fatalf("providers after callback: %v", provs)
	}
	if key, _ := e.storedConfig(id)["api_key"].(string); !strings.HasPrefix(key, "sk-or-v1") {
		t.Errorf("stored key %q", key)
	}

	// It is an ordinary key provider from here on: the key page, with a key.
	body := e.mustOK(e.at("psmith.home:8080", "GET", "/settings/providers/"+id, nil), `<span class="lbl">API key</span>`, "••••••••", `name="base_url"`, "Remove provider")
	for _, no := range []string{"Not set", `id="signin"`, "Sign in again", "Disconnect"} {
		if strings.Contains(body, no) {
			t.Errorf("OpenRouter's page contains %q", no)
		}
	}

	// The state is spent.
	if rec := e.callback(host, target); rec.Code != http.StatusGone {
		t.Errorf("replayed callback: %d", rec.Code)
	}
}

// Browsing by localhost, ChatGPT's redirect lands on 127.0.0.1 where there is
// no session. The provider is still added, and the browser goes back to the
// host it started on.
func TestSignIn_CallbackCreatesChatGPTProvider(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	rec := e.at("localhost:8123", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
	host, target := pathOf(t, e.fake.Approve(t, e.mustRedirect(rec, e.fake.Server.URL)))
	if host != "127.0.0.1:8123" {
		t.Fatalf("provider redirected to %s", host)
	}
	loc := e.mustRedirect(e.callback(host, target), "http://localhost:8123/settings/providers/")
	id := strings.TrimPrefix(loc, "http://localhost:8123/settings/providers/")
	provs := e.providers()
	if len(provs) != 1 || provs[0].GetId() != id {
		t.Fatalf("providers after callback: %v", provs)
	}
	si := provs[0].GetSignIn()
	if si.GetKind() != "chatgpt" || si.GetAccountEmail() != "pat@example.com" || si.GetNeedsSignIn() {
		t.Errorf("sign-in %v", si)
	}
}

func TestSignIn_CallbackUnknownState(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	for _, target := range []string{"/auth/callback", "/auth/callback?code=x&state=nobody-started-this"} {
		rec := e.callback("127.0.0.1:8123", target)
		body := rec.Body.String()
		if rec.Code != http.StatusGone || !strings.Contains(body, "This sign-in expired") || !strings.Contains(body, `href="/settings/providers"`) {
			t.Errorf("%s: %d\n%s", target, rec.Code, body)
		}
	}
	if len(e.providers()) != 0 {
		t.Error("a provider was added")
	}

	// With sign-in not set up the address still answers, with the same page.
	bare := newSAEnv(t, false)
	if rec := bare.callback("127.0.0.1:8123", "/auth/callback?code=x&state=y"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "This sign-in expired") {
		t.Errorf("no manager: %d", rec.Code)
	}
}

// Where the browser goes after the callback comes from what the server
// remembered at the start, never from the request.
func TestSignIn_CallbackIsNotAnOpenRedirect(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	for _, deny := range []bool{false, true} {
		e.fake.Locked(func() { e.fake.DenyAuthorize = deny })
		rec := e.at("localhost:8123", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
		_, target := pathOf(t, e.fake.Approve(t, e.mustRedirect(rec, e.fake.Server.URL)))
		for _, p := range []string{"next", "origin", "redirect", "return_to", "host", "t"} {
			target += "&" + p + "=" + url.QueryEscape("https://evil.example/x")
		}
		req := httptest.NewRequest("GET", target, nil)
		req.Host = "evil.example"
		req.Header.Set("X-Forwarded-Host", "evil.example")
		req.Header.Set("Referer", "https://evil.example/")
		mux := http.NewServeMux()
		e.h.Mount(mux)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		loc := out.Header().Get("Location")
		if out.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "http://localhost:8123/settings/providers/") || strings.Contains(loc, "evil") {
			t.Errorf("deny %v: %d Location %q", deny, out.Code, loc)
		}
	}
}

// A sign-in the user declines comes back to the Add provider page with the
// reason, shown only to the user who started it.
func TestSignIn_CallbackFailureShowsOnAddPage(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	e.fake.Locked(func() { e.fake.DenyAuthorize = true })
	rec := e.at("localhost:8123", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
	host, target := pathOf(t, e.fake.Approve(t, e.mustRedirect(rec, e.fake.Server.URL)))
	loc := e.mustRedirect(e.callback(host, target), "http://localhost:8123/settings/providers/new?t=chatgpt&failed=")
	_, back := pathOf(t, loc)

	e.mustOK(e.at("localhost:8123", "GET", back, nil), `<p role="alert" class="result bad"><span class="dot"></span>The sign-in was cancelled.</p>`, "Continue with ChatGPT")
	if len(e.providers()) != 0 {
		t.Error("a declined sign-in added a provider")
	}

	other := *e.saEnv
	oid, _ := uuid.NewV7()
	other.ctx = auth.ContextWithUser(e.ctx, auth.User{ID: oid, Username: "other"})
	if body := other.mustOK(other.at("localhost:8123", "GET", back, nil)); strings.Contains(body, "cancelled") {
		t.Error("another user sees the failure")
	}
}

// The paste path: the address the browser ended on finishes the sign-in as
// the signed-in user.
func TestSignIn_PasteFinishes(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	rec := e.at("psmith.home", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}, "tab": {"1"}})
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
		Next         string `json:"next"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	flow := strings.TrimPrefix(out.Next, "/settings/providers/new?t=chatgpt&flow=")
	landed := e.fake.Approve(t, out.AuthorizeURL)
	if !strings.HasPrefix(landed, "http://127.0.0.1:1455/auth/callback?") {
		t.Fatalf("provider redirected to %s", landed)
	}

	// Nothing pasted: the card says so and the sign-in is still good.
	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {flow}, "t": {"chatgpt"}, "callback": {"  "}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Paste the address of the page that didn’t load.") {
		t.Fatalf("empty paste: %d\n%s", rec.Code, rec.Body.String())
	}

	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {flow}, "t": {"chatgpt"}, "callback": {" " + landed + "\n"}})
	loc := e.mustRedirect(rec, "/settings/providers/")
	provs := e.providers()
	if len(provs) != 1 || "/settings/providers/"+provs[0].GetId() != loc || provs[0].GetSignIn().GetKind() != "chatgpt" {
		t.Fatalf("after paste: Location %q, providers %v", loc, provs)
	}
}

// A paste that can't finish shows why under the field, keeps what was
// pasted, and adds nothing.
func TestSignIn_PasteErrors(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	start := func() (flow, landed string) {
		rec := e.at("psmith.home", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}, "tab": {"1"}})
		var out struct {
			AuthorizeURL string `json:"authorize_url"`
			Next         string `json:"next"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(out.Next, "/settings/providers/new?t=chatgpt&flow="), e.fake.Approve(t, out.AuthorizeURL)
	}
	_, landed := start()

	// A flow that doesn't exist, as an expired one doesn't.
	rec := e.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {"no-such-flow"}, "t": {"chatgpt"}, "callback": {landed}})
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	for _, want := range []string{
		`aria-invalid="true" aria-describedby="paste-error"`, `id="paste-error" role="alert" class="si-err"`,
		"That sign-in has expired. Start it again.", `value="http://127.0.0.1:1455/auth/callback?`, "Finish in the other tab",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	if i, j := strings.Index(body, `id="paste-url"`), strings.Index(body, `id="paste-error"`); i < 0 || j < i {
		t.Error("the error isn't under the field")
	}

	// Another user's flow reads as expired too.
	flow, landed := start()
	other := *e.saEnv
	oid, _ := uuid.NewV7()
	other.ctx = auth.ContextWithUser(e.ctx, auth.User{ID: oid, Username: "other"})
	rec = other.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {flow}, "t": {"chatgpt"}, "callback": {landed}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "That sign-in has expired.") {
		t.Errorf("another user's flow: %d", rec.Code)
	}

	// An address from a different sign-in.
	flow, _ = start()
	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {flow}, "t": {"chatgpt"}, "callback": {"http://127.0.0.1:1455/auth/callback?code=x&state=other"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `id="paste-error"`) || strings.Contains(rec.Body.String(), "/chatgpt/authorize") {
		t.Errorf("mismatched state: %d\n%s", rec.Code, rec.Body.String())
	}
	if len(e.providers()) != 0 {
		t.Error("a failed paste added a provider")
	}
}

// Without a manager the sign-in RPCs answer Unimplemented; the page says so.
func TestSignIn_NotSetUp(t *testing.T) {
	t.Parallel()
	e := newSAEnv(t, false)
	rec := e.at("localhost:8123", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `<p role="alert" class="result bad"><span class="dot"></span>Sign-in isn’t set up on this server.</p>`) {
		t.Fatalf("start: %d\n%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Continue with ChatGPT") {
		t.Error("the page lost its panel")
	}
	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in", url.Values{"kind": {"chatgpt"}, "t": {"chatgpt"}, "tab": {"1"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"error":"Sign-in isn’t set up on this server."`) {
		t.Errorf("tab=1: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {"f"}, "t": {"chatgpt"}, "callback": {"code"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Sign-in isn’t set up on this server.") {
		t.Errorf("finish: %d", rec.Code)
	}
	rec = e.at("localhost:8123", "POST", "/settings/providers/sign-in", url.Values{"t": {"anthropic"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Pick a provider that offers sign-in.") {
		t.Errorf("no kind: %d", rec.Code)
	}
}

// A signed-in provider's page has the Sign-in group where the key would be.
func TestSignIn_ProviderPage(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	id := e.signInChatGPT()
	base := "/settings/providers/" + id

	body := e.mustOK(e.at("localhost:8123", "GET", base, nil),
		`<h3 id="signin" class="sec-title">Sign-in</h3>`,
		`<span class="lbl">Account</span>`, `<span class="val">pat@example.com</span>`,
		`<span class="val">Your ChatGPT plan</span>`, `<a class="si-link" href="https://chatgpt.com/settings/usage">Manage usage</a>`,
		`<span class="val si-stat ok"><span class="dot s7"></span>Signed in. Psmith renews it automatically.</span>`,
		`formaction="`+base+`/sign-in">Sign in again</button>`, `href="`+base+`?disconnect=1#signin"`,
		"The sign-in stays on this server. Browsers and apps never see it.", "Test connection", "Discover")
	for _, no := range []string{"API key", `name="api_key"`, `name="base_url"`, `name="label"`, "Remove provider", "Defaults for this provider",
		"data-savebar", "Disconnect ChatGPT?", "signed this provider out", "Sign in needed", "data-signin-tab", "access-", "refresh-"} {
		if strings.Contains(body, no) {
			t.Errorf("signed-in page contains %q", no)
		}
	}
	if list := e.mustOK(e.at("localhost:8123", "GET", "/settings/providers", nil), "ChatGPT"); strings.Contains(list, "Sign in needed") {
		t.Error("the list says a signed-in provider needs sign-in")
	}

	// From another machine, signing in again has to open a tab.
	e.mustOK(e.at("psmith.home", "GET", base, nil), `formaction="`+base+`/sign-in" data-signin-tab>Sign in again</button>`)

	// Disconnect asks in place.
	body = e.mustOK(e.at("localhost:8123", "GET", base+"?disconnect=1", nil),
		`role="group" aria-label="Confirm disconnect"`, "<b>Disconnect ChatGPT?</b>", "Psmith forgets the sign-in and asks ChatGPT to revoke it.",
		`formaction="`+base+`/delete">Disconnect</button>`, `href="`+base+`" hx-get="`+base+`" hx-select="#pdisc"`)
	if strings.Contains(body, "Sign in again") {
		t.Error("the confirm still shows Sign in again")
	}
}

func TestSignIn_ProviderPageSignedOut(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	id := e.signInChatGPT()
	e.signOut(id)
	base := "/settings/providers/" + id

	e.mustOK(e.at("localhost:8123", "GET", base, nil),
		`<div class="si-alert" role="alert">`, "ChatGPT signed this provider out. Sign in again to keep using it.",
		`formaction="`+base+`/sign-in">Continue with ChatGPT</button>`,
		`<span class="val si-stat warn"><span class="dot s7"></span>Sign in needed</span>`,
		"pat@example.com", "Sign in again")
	if body := e.mustOK(e.at("localhost:8123", "GET", base, nil)); strings.Contains(body, "Psmith renews it automatically") {
		t.Error("a signed-out provider reads as signed in")
	}
	e.mustOK(e.at("localhost:8123", "GET", "/settings/providers", nil), `<span class="pstat bad"><span class="dot"></span>Sign in needed</span>`)
}

// Disconnect deletes the provider and asks ChatGPT to revoke the sign-in.
func TestSignIn_Disconnect(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	id := e.signInChatGPT()
	refresh, _ := e.storedConfig(id)["oauth"].(map[string]any)["refresh_token"].(string)
	if refresh == "" {
		t.Fatal("no refresh token stored")
	}
	e.mustRedirect(e.at("localhost:8123", "POST", "/settings/providers/"+id+"/delete", nil), "/settings/providers")
	if len(e.providers()) != 0 {
		t.Error("the provider is still there")
	}
	var revoked []string
	e.fake.Locked(func() { revoked = append(revoked, e.fake.Revoked...) })
	if len(revoked) != 1 || revoked[0] != refresh {
		t.Errorf("revoked %v, want %q", revoked, refresh)
	}
}

// Sign in again renews the same provider instead of adding one.
func TestSignIn_Again(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	id := e.signInChatGPT()
	e.signOut(id)
	base := "/settings/providers/" + id
	clientID, _ := e.storedConfig(id)["oauth"].(map[string]any)["client_id"].(string)

	rec := e.at("localhost:8123", "POST", base+"/sign-in", url.Values{})
	authorize := e.mustRedirect(rec, e.fake.Server.URL+"/chatgpt/authorize?")
	u, _ := url.Parse(authorize)
	if got := u.Query().Get("client_id"); got == "" || got != clientID {
		t.Errorf("signing in again used client %q, want the stored %q", got, clientID)
	}
	if got := u.Query().Get("redirect_uri"); got != "http://127.0.0.1:8123/auth/callback" {
		t.Errorf("redirect_uri %q", got)
	}
	host, target := pathOf(t, e.fake.Approve(t, authorize))
	if loc := e.mustRedirect(e.callback(host, target), "http://localhost:8123"+base); loc != "http://localhost:8123"+base {
		t.Errorf("Location %q", loc)
	}
	provs := e.providers()
	if len(provs) != 1 || provs[0].GetId() != id || provs[0].GetSignIn().GetNeedsSignIn() {
		t.Fatalf("after signing in again: %v", provs)
	}

	// From another machine the provider's own page takes the pasted address.
	e.signOut(id)
	rec = e.at("psmith.home", "POST", base+"/sign-in", url.Values{})
	loc := e.mustRedirect(rec, base+"?flow=")
	flow := strings.TrimPrefix(loc, base+"?flow=")
	body := e.mustOK(e.at("psmith.home", "GET", loc, nil), "Finish in the other tab", `name="flow" value="`+flow+`"`, `name="provider" value="`+id+`"`,
		`href="`+base+`">Cancel</a>`, "Sign in needed")
	if strings.Contains(body, "signed this provider out") {
		t.Error("the notice and the paste card both ask for a sign-in")
	}
	i := strings.Index(body, e.fake.Server.URL+"/chatgpt/authorize?")
	if i < 0 {
		t.Fatal("no sign-in link on the card")
	}
	link := strings.ReplaceAll(body[i:i+strings.Index(body[i:], `"`)], "&amp;", "&")
	landed := e.fake.Approve(t, link)

	// A bad paste stays on the provider's page.
	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {"nope"}, "provider": {id}, "callback": {landed}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "That sign-in has expired. Start it again.") || !strings.Contains(rec.Body.String(), `<h3 id="signin"`) {
		t.Errorf("bad paste on the provider page: %d", rec.Code)
	}

	rec = e.at("psmith.home", "POST", "/settings/providers/sign-in/finish", url.Values{"flow": {flow}, "provider": {id}, "callback": {landed}})
	if got := e.mustRedirect(rec, base); got != base {
		t.Errorf("Location %q", got)
	}
	provs = e.providers()
	if len(provs) != 1 || provs[0].GetSignIn().GetNeedsSignIn() {
		t.Fatalf("after pasting: %v", provs)
	}

	// A provider with a key has nothing to sign in to again.
	key := e.provider("anthropic", "Mine", `{"api_key":"k"}`)
	rec = e.at("localhost:8123", "POST", "/settings/providers/"+key+"/sign-in", url.Values{})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "This provider wasn’t connected by signing in.") {
		t.Errorf("key provider: %d", rec.Code)
	}
	if rec := e.at("localhost:8123", "POST", "/settings/providers/"+uuid.NewString()+"/sign-in", url.Values{}); rec.Code != http.StatusNotFound {
		t.Errorf("unknown provider: %d", rec.Code)
	}
}

// A failed sign-in again comes back to the provider's page with the reason.
func TestSignIn_AgainFailureShowsOnProviderPage(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t)
	id := e.signInChatGPT()
	base := "/settings/providers/" + id
	e.fake.Locked(func() { e.fake.DenyAuthorize = true })
	rec := e.at("localhost:8123", "POST", base+"/sign-in", url.Values{})
	host, target := pathOf(t, e.fake.Approve(t, e.mustRedirect(rec, e.fake.Server.URL)))
	loc := e.mustRedirect(e.callback(host, target), "http://localhost:8123"+base+"?failed=")
	_, back := pathOf(t, loc)
	e.mustOK(e.at("localhost:8123", "GET", back, nil), `<p role="alert" class="result bad"><span class="dot"></span>The sign-in was cancelled.</p>`)
}

// Behind a TLS-terminating proxy psmithd sees plain HTTP. The callback has
// to go back to the address the browser is actually on.
func TestSignIn_OriginFollowsTheProxysScheme(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "http://psmith.example.com/settings/providers/sign-in", nil)
	if got := requestOrigin(r); got != "http://psmith.example.com" {
		t.Errorf("plain request: %q", got)
	}
	r.Header.Set("X-Forwarded-Proto", "https")
	if got := requestOrigin(r); got != "https://psmith.example.com" {
		t.Errorf("behind a TLS proxy: %q", got)
	}
	// The header never changes the host.
	r.Header.Set("X-Forwarded-Host", "evil.example")
	if got := requestOrigin(r); got != "https://psmith.example.com" {
		t.Errorf("forwarded host was trusted: %q", got)
	}
}
