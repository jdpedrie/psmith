package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/providerauth/authtest"
)

// Connecting a provider by signing in, driven with real clicks through the
// whole round trip: this page, the provider's sign-in (a stand-in), the
// redirect back, and the provider page it ends on.

const signInProviderPath = `/^\/settings\/providers\/[0-9a-f-]{36}$/.test(location.pathname) && document.readyState === "complete"`

func newSignInBrowser(t *testing.T) (*browserEnv, *authtest.Fake) {
	t.Helper()
	if testing.Short() || chromePath() == "" {
		t.Skip("browser test")
	}
	fake := authtest.New(t)
	return newBrowserEnvAuth(t, fake.Manager()), fake
}

// signInWait is waitUntil with each look at the page bounded. A sign-in that
// goes wrong can leave the tab on an address nothing answers, where an
// unbounded look would wait until the whole suite times out.
func signInWait(t *testing.T, e *browserEnv, what, js string, timeout time.Duration) {
	t.Helper()
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		ctx, cancel := context.WithTimeout(e.ctx, 2*time.Second)
		var ok bool
		err := chromedp.Run(ctx, chromedp.Evaluate(js, &ok))
		cancel()
		if err == nil && ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: %s never became true", what, js)
}

// port is the port the test server listens on.
func (e *browserEnv) port() string {
	return e.srv.URL[strings.LastIndexByte(e.srv.URL, ':')+1:]
}

// openAt opens a page by another name for this server, signed in there too.
func (e *browserEnv) openAt(t *testing.T, host, path string) {
	t.Helper()
	var token string
	if err := chromedp.Run(e.ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			cookies, err := network.GetCookies().WithUrls([]string{e.srv.URL}).Do(ctx)
			for _, c := range cookies {
				if c.Name == sessionCookie {
					token = c.Value
				}
			}
			return err
		}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			return network.SetCookie(sessionCookie, token).WithDomain(host).WithPath("/").Do(ctx)
		}),
		chromedp.Navigate("http://"+host+":"+e.port()+path), chromedp.WaitReady("body"),
	); err != nil {
		t.Fatalf("open %s at %s: %v", path, host, err)
	}
}

func (e *browserEnv) storedProviderConfig(t *testing.T, id string) map[string]any {
	t.Helper()
	row, err := e.q.GetUserModelProvider(context.Background(), uuid.MustParse(id))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(row.ConfigEncrypted, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Connect with OpenRouter, from the Add provider page, ends on the new
// provider's page with the key OpenRouter issued saved on the server.
func TestBrowserSignIn_OpenRouterConnect(t *testing.T) {
	e, _ := newSignInBrowser(t)
	e.open(t, "/settings/providers/new?t=openrouter")
	e.setaClick(t, `button[form="si-start"]`)
	signInWait(t, e, "the provider page", signInProviderPath, 15*time.Second)

	id := eval[string](t, e, `location.pathname.split("/").pop()`)
	if key, _ := e.storedProviderConfig(t, id)["api_key"].(string); !strings.HasPrefix(key, "sk-or-v1") {
		t.Errorf("stored key %q", key)
	}
	got := eval[string](t, e, `document.querySelector("h2").textContent + "|" + document.querySelector("#keyrow .secret").textContent + "|" + !!document.querySelector("#signin")`)
	// The key shows masked like a pasted one, and the page is the ordinary
	// key provider page: no sign-in group.
	if !strings.HasPrefix(got, "OpenRouter|sk-or-••••") || !strings.HasSuffix(got, "|false") {
		e.setaShot(t, "openrouter")
		t.Errorf("provider page: %q", got)
	}
}

// Return in the key field still adds the provider by its key: the Connect
// button sits above the field but must not become the form's default.
func TestBrowserSignIn_ReturnInKeyFieldDoesNotStartSignIn(t *testing.T) {
	e, _ := newSignInBrowser(t)
	e.open(t, "/settings/providers/new?t=openrouter")
	// Nothing listens there, so the connection test after adding fails at
	// once instead of reaching for the real OpenRouter.
	e.setaType(t, "#purl", "http://127.0.0.1:1/v1")
	e.setaType(t, "#pkey", "sk-or-typed")
	if err := chromedp.Run(e.ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatal(err)
	}
	signInWait(t, e, "leave the Add provider page", `/^\/settings\/providers\/[0-9a-f-]{36}/.test(location.pathname)`, 15*time.Second)
	id := eval[string](t, e, `location.pathname.split("/")[3]`)
	if key, _ := e.storedProviderConfig(t, id)["api_key"].(string); key != "sk-or-typed" {
		t.Errorf("stored key %q, want the typed one", key)
	}
}

// Continue with ChatGPT on this machine, browsing by localhost: ChatGPT sends
// the browser to 127.0.0.1, where it has no session, and it still ends
// signed in on the provider's page at localhost.
func TestBrowserSignIn_ChatGPTOnLoopback(t *testing.T) {
	e, _ := newSignInBrowser(t)
	e.openAt(t, "localhost", "/settings/providers/new?t=chatgpt")
	// The session is for localhost only, as it is for someone who signed in
	// there: the callback on 127.0.0.1 has to work without one.
	if err := chromedp.Run(e.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return network.DeleteCookies(sessionCookie).WithDomain("127.0.0.1").Do(ctx)
	})); err != nil {
		t.Fatal(err)
	}
	if got := eval[string](t, e, `String(!!document.querySelector('[name="api_key"]')) + "|" + document.querySelector('section[aria-labelledby="signin"] button').textContent`); got != "false|Continue with ChatGPT" {
		t.Fatalf("ChatGPT panel: %q", got)
	}
	e.setaClick(t, `section[aria-labelledby="signin"] button[type="submit"]`)
	signInWait(t, e, "the provider page", signInProviderPath, 15*time.Second)

	got := eval[string](t, e, `location.host + "|" + document.querySelector("h2").textContent + "|" + document.querySelector(".si-stat").textContent + "|" + document.querySelector("section[aria-labelledby=signin] .val").textContent + "|" + !!document.querySelector("#keyrow")`)
	want := "localhost:" + e.port() + "|ChatGPT|Signed in. Psmith renews it automatically.|pat@example.com|false"
	if got != want {
		e.setaShot(t, "chatgpt")
		t.Errorf("provider page: %q, want %q", got, want)
	}
}

// From another machine nothing can catch ChatGPT's redirect. Continue opens
// the sign-in in a new tab and this page moves to the paste card; pasting
// the address that tab ended on finishes the sign-in. Disconnect then asks
// in place and removes the provider.
func TestBrowserSignIn_ChatGPTPasteFromAnotherMachine(t *testing.T) {
	e, fake := newSignInBrowser(t)
	e.openAt(t, browserTestHost, "/settings/providers/new?t=chatgpt")
	start := `section[aria-labelledby="signin"] button[type="submit"]`
	if !eval[bool](t, e, `document.querySelector('`+start+`').hasAttribute("data-signin-tab")`) {
		t.Fatal("reached by another name, Continue isn't set to open a new tab")
	}
	e.setaClick(t, start)
	signInWait(t, e, "the paste card", `!!document.querySelector("#paste-url") && new URLSearchParams(location.search).has("flow")`, 15*time.Second)

	// The other tab went through the sign-in and was sent to the default
	// loopback address, which is where the code is.
	var landed string
	end := time.Now().Add(15 * time.Second)
	for landed == "" && time.Now().Before(end) {
		infos, err := chromedp.Targets(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range infos {
			if in.Type == "page" && strings.HasPrefix(in.URL, "http://127.0.0.1:1455/auth/callback?") {
				landed = in.URL
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if landed == "" {
		t.Fatal("no tab ended on the paste-back address")
	}
	var authorized int
	fake.Locked(func() { authorized = len(fake.AuthorizeQueries) })
	if authorized != 1 {
		t.Errorf("the sign-in page was opened %d times, want once", authorized)
	}

	e.setaType(t, "#paste-url", landed)
	if err := chromedp.Run(e.ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatal(err)
	}
	signInWait(t, e, "the provider page", signInProviderPath, 15*time.Second)
	if got := eval[string](t, e, `document.querySelector(".si-stat").textContent`); got != "Signed in. Psmith renews it automatically." {
		t.Errorf("status %q", got)
	}

	e.setaClick(t, "#pdisc a.btn.danger")
	signInWait(t, e, "the confirm", `/^Disconnect ChatGPT\?/.test((document.querySelector("#pdisc .q") || {}).textContent || "")`, 5*time.Second)
	if got := eval[string](t, e, `location.search`); got != "" {
		t.Errorf("the confirm reloaded the page: %q", got)
	}
	e.setaClick(t, "#pdisc button.destructive")
	e.setaWaitPath(t, "/settings/providers")
	if got := eval[bool](t, e, `[...document.querySelectorAll(".prow b")].some(b => b.textContent === "ChatGPT")`); got {
		t.Error("ChatGPT is still listed after Disconnect")
	}
}
