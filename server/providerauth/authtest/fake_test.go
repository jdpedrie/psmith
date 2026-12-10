package authtest_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/providerauth"
	"github.com/jdpedrie/psmith/server/providerauth/authtest"
)

const (
	loopback = "http://127.0.0.1:1455/auth/callback"
	resource = "https://api.openai.com/v1"
)

func challengeFor(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func getJSON(t *testing.T, target string, header http.Header) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	return doJSON(t, req)
}

func doJSON(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return res.StatusCode, out
}

func postForm(t *testing.T, target string, form url.Values) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return doJSON(t, req)
}

func postJSON(t *testing.T, target, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	return doJSON(t, req)
}

// authorize plays the browser on the ChatGPT authorize page and returns the
// query of the redirect it was sent to.
func authorize(t *testing.T, f *authtest.Fake, q url.Values) url.Values {
	t.Helper()
	loc := f.Approve(t, f.Server.URL+"/chatgpt/authorize?"+q.Encode())
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("redirect %q: %v", loc, err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != q.Get("redirect_uri") {
		t.Fatalf("redirected to %q, want the requested redirect_uri", got)
	}
	return u.Query()
}

func newClientQuery(verifier string) url.Values {
	return url.Values{
		"client_id": {"dynamic_agent_client"}, "redirect_uri": {loopback}, "state": {"st"},
		"nonce": {"n1"}, "code_challenge": {challengeFor(verifier)},
	}
}

func codeForm(clientID, code, verifier string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {loopback}, "resource": {resource},
	}
}

func TestFake_EndToEndThroughAManager(t *testing.T) {
	f := authtest.New(t)
	m := f.Manager()
	if m.Endpoints != providerauth.EndpointsAt(f.Server.URL) {
		t.Fatalf("manager endpoints = %+v", m.Endpoints)
	}
	flow, addr, err := m.Start(providerauth.StartParams{
		Kind: providerauth.KindChatGPT, UserID: uuid.New(), RedirectURI: loopback, HostID: "host",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	res, err := m.Complete(context.Background(), flow, f.Approve(t, addr))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.OAuth.AccountSub != "user-1" || res.OAuth.AccountEmail != "pat@example.com" || res.OAuth.ClientID != "client-1" {
		t.Errorf("signed in as %+v", res.OAuth)
	}
	f.Locked(func() {
		if len(f.AuthorizeQueries) != 1 || f.AuthorizeQueries[0].Get("ext_agent_host_id") != "host" {
			t.Errorf("authorize queries = %v", f.AuthorizeQueries)
		}
	})
}

func TestFake_ClaimOverridesChangeTheIssuedIDToken(t *testing.T) {
	f := authtest.New(t)
	f.ClaimOverrides = map[string]any{"sub": "someone-else", "extra": "x"}
	q := authorize(t, f, newClientQuery("v"))
	status, tok := postForm(t, f.Server.URL+"/chatgpt/token", codeForm(q.Get("client_id"), q.Get("code"), "v"))
	if status != http.StatusOK {
		t.Fatalf("token status = %d (%v)", status, tok)
	}
	parts := strings.Split(tok["id_token"].(string), ".")
	if len(parts) != 3 {
		t.Fatalf("id token has %d parts", len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["sub"] != "someone-else" || claims["extra"] != "x" || claims["nonce"] != "n1" ||
		claims["aud"] != q.Get("client_id") || claims["iss"] != f.Server.URL {
		t.Errorf("claims = %v", claims)
	}
}

func TestFake_AuthorizationCodeStrictness(t *testing.T) {
	f := authtest.New(t)
	tokenURL := f.Server.URL + "/chatgpt/token"

	breakOne := map[string]func(url.Values){
		"wrong verifier": func(v url.Values) { v.Set("code_verifier", "other") },
		"wrong client":   func(v url.Values) { v.Set("client_id", "client-999") },
		"wrong redirect": func(v url.Values) { v.Set("redirect_uri", "http://127.0.0.1:9/auth/callback") },
		"wrong resource": func(v url.Values) { v.Set("resource", "https://elsewhere.example") },
		"unknown code":   func(v url.Values) { v.Set("code", "code-never-issued") },
	}
	for name, mutate := range breakOne {
		q := authorize(t, f, newClientQuery("v"))
		form := codeForm(q.Get("client_id"), q.Get("code"), "v")
		mutate(form)
		status, body := postForm(t, tokenURL, form)
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Errorf("%s: %d %v, want 400 invalid_grant", name, status, body)
		}
		// A failed attempt burns the code, as the real provider does.
		if name != "unknown code" {
			status, _ = postForm(t, tokenURL, codeForm(q.Get("client_id"), q.Get("code"), "v"))
			if status != http.StatusBadRequest {
				t.Errorf("%s: the code still worked after a failed exchange", name)
			}
		}
	}

	q := authorize(t, f, newClientQuery("v"))
	if q.Get("state") != "st" || !strings.HasPrefix(q.Get("client_id"), "client-") {
		t.Fatalf("redirect query = %v", q)
	}
	form := codeForm(q.Get("client_id"), q.Get("code"), "v")
	status, tok := postForm(t, tokenURL, form)
	if status != http.StatusOK || tok["access_token"] == "" || tok["refresh_token"] == "" || tok["id_token"] == "" {
		t.Fatalf("exchange: %d %v", status, tok)
	}
	if tok["expires_in"] != float64(3600) || !strings.Contains(tok["scope"].(string), "chatgpt.tokens.use.direct") {
		t.Errorf("token answer = %v", tok)
	}
	if status, body := postForm(t, tokenURL, form); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Errorf("second use of a code: %d %v", status, body)
	}

	if status, body := postForm(t, tokenURL, url.Values{"grant_type": {"password"}}); status != http.StatusBadRequest || body["error"] != "unsupported_grant_type" {
		t.Errorf("password grant: %d %v", status, body)
	}
}

func TestFake_AnExistingRegistrationIsNotReissued(t *testing.T) {
	f := authtest.New(t)
	q := newClientQuery("v")
	q.Set("client_id", "client-known")
	out := authorize(t, f, q)
	if out.Has("client_id") {
		t.Errorf("redirect carries client_id %q for a registration the caller already has", out.Get("client_id"))
	}
	status, _ := postForm(t, f.Server.URL+"/chatgpt/token", codeForm("client-known", out.Get("code"), "v"))
	if status != http.StatusOK {
		t.Errorf("exchange under the existing registration: %d", status)
	}
}

func TestFake_DeniedAuthorizeAndDeclinedPlan(t *testing.T) {
	f := authtest.New(t)
	f.Locked(func() { f.DenyAuthorize = true })
	q := authorize(t, f, newClientQuery("v"))
	if q.Get("error") != "access_denied" || q.Get("state") != "st" || q.Has("code") {
		t.Errorf("denied redirect = %v", q)
	}

	f.Locked(func() { f.DenyAuthorize = false; f.GrantPlanScope = false; f.ExpiresIn = 90 })
	q = authorize(t, f, newClientQuery("v"))
	_, tok := postForm(t, f.Server.URL+"/chatgpt/token", codeForm(q.Get("client_id"), q.Get("code"), "v"))
	if strings.Contains(tok["scope"].(string), "chatgpt.tokens.use.direct") {
		t.Errorf("scope = %v with plan usage declined", tok["scope"])
	}
	if tok["expires_in"] != float64(90) {
		t.Errorf("expires_in = %v, want 90", tok["expires_in"])
	}
}

func TestFake_RefreshRotatesAndRevokeKills(t *testing.T) {
	f := authtest.New(t)
	tokenURL := f.Server.URL + "/chatgpt/token"
	q := authorize(t, f, newClientQuery("v"))
	client := q.Get("client_id")
	_, tok := postForm(t, tokenURL, codeForm(client, q.Get("code"), "v"))
	first := tok["refresh_token"].(string)
	refresh := func(token, clientID string) (int, map[string]any) {
		return postForm(t, tokenURL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {clientID}})
	}

	status, next := refresh(first, client)
	if status != http.StatusOK || next["refresh_token"] == first || next["access_token"] == tok["access_token"] {
		t.Fatalf("refresh: %d %v", status, next)
	}
	if _, has := next["id_token"]; has {
		t.Error("a refresh issued an id token")
	}
	second := next["refresh_token"].(string)

	if status, body := refresh(first, client); status != http.StatusBadRequest || body["error"] != "refresh_token_reused" {
		t.Errorf("rotated-away token: %d %v", status, body)
	}
	if status, body := refresh(second, "another-client"); status != http.StatusBadRequest || body["error"] != "refresh_token_reused" {
		t.Errorf("token under another client: %d %v", status, body)
	}
	if status, body := refresh(second, ""); status != http.StatusBadRequest || body["error"] != "refresh_token_reused" {
		t.Errorf("token with no client: %d %v", status, body)
	}

	f.Locked(func() { f.RefreshError = "invalid_grant" })
	if status, body := refresh(second, client); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Errorf("forced refresh error: %d %v", status, body)
	}
	f.Locked(func() { f.RefreshError = "" })

	if status, _ := postForm(t, f.Server.URL+"/chatgpt/revoke", url.Values{"token": {second}}); status != http.StatusOK {
		t.Fatalf("revoke status = %d", status)
	}
	if status, _ := refresh(second, client); status != http.StatusBadRequest {
		t.Error("a revoked token still refreshes")
	}
	f.Locked(func() {
		if len(f.Revoked) != 1 || f.Revoked[0] != second {
			t.Errorf("Revoked = %v", f.Revoked)
		}
		if f.RefreshCalls != 6 {
			t.Errorf("RefreshCalls = %d, want 6", f.RefreshCalls)
		}
	})
}

func TestFake_DiscoveryAndKeys(t *testing.T) {
	f := authtest.New(t)
	status, doc := getJSON(t, f.Server.URL+"/.well-known/openid-configuration", nil)
	if status != http.StatusOK || doc["issuer"] != f.Server.URL || doc["jwks_uri"] != f.Server.URL+"/jwks" ||
		doc["revocation_endpoint"] != f.Server.URL+"/chatgpt/revoke" {
		t.Errorf("discovery = %d %v", status, doc)
	}
	status, set := getJSON(t, f.Server.URL+"/jwks", nil)
	keys, _ := set["keys"].([]any)
	if status != http.StatusOK || len(keys) != 1 {
		t.Fatalf("jwks = %d %v", status, set)
	}
	key := keys[0].(map[string]any)
	if key["kty"] != "RSA" || key["kid"] != "k1" || key["e"] != "AQAB" || key["n"] == "" {
		t.Errorf("key = %v", key)
	}
}

func TestFake_ModelsNeedABearerToken(t *testing.T) {
	f := authtest.New(t)
	for _, path := range []string{"/chatgpt/api/v1/models", "/openrouter/api/v1/models"} {
		if status, _ := getJSON(t, f.Server.URL+path, nil); status != http.StatusUnauthorized {
			t.Errorf("%s without a token: %d, want 401", path, status)
		}
		if status, _ := getJSON(t, f.Server.URL+path, http.Header{"Authorization": {"Basic abc"}}); status != http.StatusUnauthorized {
			t.Errorf("%s with basic auth: %d, want 401", path, status)
		}
		status, body := getJSON(t, f.Server.URL+path, http.Header{"Authorization": {"Bearer anything"}})
		models, _ := body["models"].([]any)
		if status != http.StatusOK || len(models) != 3 {
			t.Fatalf("%s: %d %v", path, status, body)
		}
		visibility := map[string]string{}
		for _, m := range models {
			mm := m.(map[string]any)
			visibility[mm["slug"].(string)] = mm["visibility"].(string)
		}
		if visibility["stand-in-large"] != "list" || visibility["stand-in-small"] != "list" || visibility["stand-in-hidden"] != "hide" {
			t.Errorf("%s: models = %v", path, visibility)
		}
	}
}

func TestFake_Control(t *testing.T) {
	f := authtest.New(t)
	status, state := getJSON(t, f.Server.URL+"/control", nil)
	if status != http.StatusOK || state["sub"] != "user-1" || state["email"] != "pat@example.com" ||
		state["grant_plan_scope"] != true || state["deny_authorize"] != false || state["refresh_error"] != "" ||
		state["expires_in"] != float64(3600) || state["refresh_calls"] != float64(0) || state["authorize_count"] != float64(0) {
		t.Fatalf("initial state = %d %v", status, state)
	}

	status, state = postJSON(t, f.Server.URL+"/control",
		`{"sub":"user-2","email":"sam@example.com","grant_plan_scope":false,"deny_authorize":true,"refresh_error":"invalid_grant","expires_in":30}`)
	if status != http.StatusOK || state["sub"] != "user-2" || state["deny_authorize"] != true {
		t.Fatalf("after POST = %d %v", status, state)
	}
	f.Locked(func() {
		if f.Sub != "user-2" || f.Email != "sam@example.com" || f.GrantPlanScope || !f.DenyAuthorize || f.RefreshError != "invalid_grant" || f.ExpiresIn != 30 {
			t.Errorf("fake = sub %q email %q plan %v deny %v refresh %q expires %d", f.Sub, f.Email, f.GrantPlanScope, f.DenyAuthorize, f.RefreshError, f.ExpiresIn)
		}
	})

	// A partial POST changes only what it names.
	_, state = postJSON(t, f.Server.URL+"/control", `{"deny_authorize":false}`)
	if state["deny_authorize"] != false || state["sub"] != "user-2" || state["expires_in"] != float64(30) {
		t.Errorf("after partial POST = %v", state)
	}

	if status, _ := postJSON(t, f.Server.URL+"/control", `{"sub":`); status != http.StatusBadRequest {
		t.Errorf("malformed POST: %d, want 400", status)
	}
	f.Locked(func() {
		if f.Sub != "user-2" {
			t.Errorf("a malformed POST changed sub to %q", f.Sub)
		}
	})

	authorize(t, f, newClientQuery("v"))
	_, state = getJSON(t, f.Server.URL+"/control", nil)
	if state["authorize_count"] != float64(1) {
		t.Errorf("authorize_count = %v, want 1", state["authorize_count"])
	}
}

func TestFake_OpenRouter(t *testing.T) {
	f := authtest.New(t)
	keysURL := f.Server.URL + "/openrouter/keys"
	exchange := func(code, verifier, method string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]string{"code": code, "code_verifier": verifier, "code_challenge_method": method})
		return postJSON(t, keysURL, string(body))
	}
	authURL := func(extra url.Values) string {
		q := url.Values{"code_challenge": {challengeFor("v")}}
		for k, v := range extra {
			q[k] = v
		}
		return f.Server.URL + "/openrouter/auth?" + q.Encode()
	}

	code := f.CopyCode(t, authURL(nil))
	status, body := exchange(code, "v", "S256")
	if status != http.StatusOK || !strings.HasPrefix(body["key"].(string), "sk-or-v1-") {
		t.Fatalf("exchange: %d %v", status, body)
	}
	if status, _ := exchange(code, "v", "S256"); status != http.StatusForbidden {
		t.Errorf("second use of a code: %d, want 403", status)
	}

	if status, body := exchange(f.CopyCode(t, authURL(nil)), "other", "S256"); status != http.StatusForbidden || body["error"].(map[string]any)["message"] != "Invalid code or code_verifier" {
		t.Errorf("wrong verifier: %d %v", status, body)
	}
	if status, _ := exchange(f.CopyCode(t, authURL(nil)), "v", "plain"); status != http.StatusForbidden {
		t.Errorf("plain challenge method: %d, want 403", status)
	}
	if status, _ := exchange("never-issued", "v", "S256"); status != http.StatusForbidden {
		t.Errorf("unknown code: %d, want 403", status)
	}

	loc, err := url.Parse(f.Approve(t, authURL(url.Values{"callback_url": {"http://app.test/cb"}, "state": {"s9"}})))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Host != "app.test" || loc.Path != "/cb" || loc.Query().Get("state") != "s9" || loc.Query().Get("code") == "" {
		t.Errorf("redirect = %s", loc)
	}
	if status, _ := exchange(loc.Query().Get("code"), "v", "S256"); status != http.StatusOK {
		t.Errorf("redirected code failed to exchange: %d", status)
	}

	loc, _ = url.Parse(f.Approve(t, authURL(url.Values{"callback_url": {"http://app.test/cb"}})))
	if loc.Query().Has("state") {
		t.Errorf("state invented on a redirect that sent none: %s", loc)
	}
}

func TestStartOn_ServesAtTheGivenAddress(t *testing.T) {
	// Reserve a port, release it, and hand it to StartOn.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	f, err := authtest.StartOn(addr)
	if err != nil {
		t.Fatalf("StartOn: %v", err)
	}
	defer f.Server.Close()
	if f.Server.URL != "http://"+addr {
		t.Errorf("URL = %q, want http://%s", f.Server.URL, addr)
	}
	status, doc := getJSON(t, "http://"+addr+"/.well-known/openid-configuration", nil)
	if status != http.StatusOK || doc["issuer"] != "http://"+addr {
		t.Errorf("discovery at the fixed address = %d %v", status, doc)
	}

	if second, err := authtest.StartOn(addr); err == nil {
		second.Server.Close()
		t.Error("StartOn succeeded on an address already in use")
	}
}

func TestStart_ReturnsARunningFake(t *testing.T) {
	f, err := authtest.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer f.Server.Close()
	if status, _ := getJSON(t, f.Server.URL+"/jwks", nil); status != http.StatusOK {
		t.Errorf("jwks status = %d", status)
	}
}

// fatalTB records a Fatalf and stops the calling goroutine's test logic the
// way testing.T does, without failing the real test.
type fatalTB struct {
	testing.TB
	msg string
}

var errFatal = errors.New("fatal")

func (f *fatalTB) Helper() {}
func (f *fatalTB) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	panic(errFatal)
}

func expectFatal(t *testing.T, want string, fn func(tb testing.TB)) {
	t.Helper()
	tb := &fatalTB{}
	func() {
		defer func() {
			if r := recover(); r != nil && r != errFatal {
				panic(r)
			}
		}()
		fn(tb)
	}()
	if !strings.Contains(tb.msg, want) {
		t.Errorf("fatal message = %q, want one containing %q", tb.msg, want)
	}
}

func TestApproveAndCopyCode_FailTheTestOnASurprise(t *testing.T) {
	f := authtest.New(t)
	expectFatal(t, "want a redirect", func(tb testing.TB) {
		f.Approve(tb, f.Server.URL+"/jwks")
	})
	expectFatal(t, "open authorize address", func(tb testing.TB) {
		f.Approve(tb, "http://127.0.0.1:1/nothing-listens-here")
	})
	expectFatal(t, "no code on the page", func(tb testing.TB) {
		f.CopyCode(tb, f.Server.URL+"/jwks")
	})
	expectFatal(t, "open authorize address", func(tb testing.TB) {
		f.CopyCode(tb, "http://127.0.0.1:1/nothing-listens-here")
	})
}
