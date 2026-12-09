// Package authtest is a stand-in for OpenRouter's and ChatGPT's sign-in
// endpoints, strict about the things the real ones are strict about: PKCE,
// one-use codes, rotating refresh tokens, signed ID tokens.
package authtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/providerauth"
)

type grant struct {
	challenge, nonce, clientID, redirect string
}

// Fake serves both providers' endpoints from one test server.
type Fake struct {
	Server *httptest.Server
	key    *rsa.PrivateKey

	mu sync.Mutex
	// What the "user" is: change before authorizing to sign in as someone
	// else, or to decline plan usage.
	Sub, Email     string
	GrantPlanScope bool
	// DenyAuthorize makes the authorize pages answer access_denied.
	DenyAuthorize bool
	// RefreshError, when set, is the error code every refresh answers.
	RefreshError string
	// ExpiresIn is the access-token lifetime handed out, in seconds.
	ExpiresIn int64
	// ClaimOverrides replace claims in the ID tokens issued, which stay
	// correctly signed: for proving a claim is checked on its own.
	ClaimOverrides map[string]any

	codes         map[string]grant
	refreshTokens map[string]string // token -> client id
	openRouter    map[string]string // code -> challenge
	serial        int

	RefreshCalls int
	Revoked      []string
	// AuthorizeQueries are the query strings the ChatGPT authorize page
	// received, in order.
	AuthorizeQueries []url.Values
}

// New starts a fake and stops it when the test ends.
func New(t testing.TB) *Fake {
	t.Helper()
	f, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Server.Close)
	return f
}

// Start starts a fake outside a test, for cmd/fake-provider-auth. The caller
// closes f.Server.
func Start() (*Fake, error) {
	f, err := newFake()
	if err != nil {
		return nil, err
	}
	f.Server = httptest.NewServer(f.Handler())
	return f, nil
}

// StartOn is Start on a fixed address, so a script can know the URL before
// the process is up.
func StartOn(addr string) (*Fake, error) {
	f, err := newFake()
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	f.Server = httptest.NewUnstartedServer(f.Handler())
	f.Server.Listener.Close()
	f.Server.Listener = l
	f.Server.Start()
	return f, nil
}

func newFake() (*Fake, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	return &Fake{
		key: key, Sub: "user-1", Email: "pat@example.com", GrantPlanScope: true, ExpiresIn: 3600,
		codes: map[string]grant{}, refreshTokens: map[string]string{}, openRouter: map[string]string{},
	}, nil
}

// Handler serves every endpoint. /control lets a test in another process
// change who the "user" is and how the provider behaves.
func (f *Fake) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", f.discovery)
	mux.HandleFunc("GET /jwks", f.jwks)
	mux.HandleFunc("GET /chatgpt/authorize", f.chatGPTAuthorize)
	mux.HandleFunc("POST /chatgpt/token", f.chatGPTToken)
	mux.HandleFunc("POST /chatgpt/revoke", f.chatGPTRevoke)
	mux.HandleFunc("GET /openrouter/auth", f.openRouterAuthorize)
	mux.HandleFunc("POST /openrouter/keys", f.openRouterKeys)
	mux.HandleFunc("GET /chatgpt/api/v1/models", f.models)
	mux.HandleFunc("GET /openrouter/api/v1/models", f.models)
	mux.HandleFunc("POST /control", f.control)
	mux.HandleFunc("GET /control", f.control)
	return mux
}

// models stands in for both providers' model listing, so discovery on a
// provider signed in against the fake stays on the fake. It answers only a
// bearer token, as the real ones do.
func (f *Fake) models(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"models": []map[string]string{
		{"slug": "stand-in-large", "display_name": "Stand-in Large", "visibility": "list"},
		{"slug": "stand-in-small", "display_name": "Stand-in Small", "visibility": "list"},
		{"slug": "stand-in-hidden", "display_name": "Stand-in Hidden", "visibility": "hide"},
	}})
}

// control reads or changes the fake's behavior from another process. POST a
// JSON object with any of: sub, email, grant_plan_scope, deny_authorize,
// refresh_error, expires_in. Either method answers with the current state
// and counters.
func (f *Fake) control(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPost {
		var in struct {
			Sub            *string `json:"sub"`
			Email          *string `json:"email"`
			GrantPlanScope *bool   `json:"grant_plan_scope"`
			DenyAuthorize  *bool   `json:"deny_authorize"`
			RefreshError   *string `json:"refresh_error"`
			ExpiresIn      *int64  `json:"expires_in"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if in.Sub != nil {
			f.Sub = *in.Sub
		}
		if in.Email != nil {
			f.Email = *in.Email
		}
		if in.GrantPlanScope != nil {
			f.GrantPlanScope = *in.GrantPlanScope
		}
		if in.DenyAuthorize != nil {
			f.DenyAuthorize = *in.DenyAuthorize
		}
		if in.RefreshError != nil {
			f.RefreshError = *in.RefreshError
		}
		if in.ExpiresIn != nil {
			f.ExpiresIn = *in.ExpiresIn
		}
	}
	json.NewEncoder(w).Encode(map[string]any{
		"sub": f.Sub, "email": f.Email, "grant_plan_scope": f.GrantPlanScope,
		"deny_authorize": f.DenyAuthorize, "refresh_error": f.RefreshError, "expires_in": f.ExpiresIn,
		"refresh_calls": f.RefreshCalls, "revoked": f.Revoked, "authorize_count": len(f.AuthorizeQueries),
	})
}

// Endpoints points a Manager at the fake.
func (f *Fake) Endpoints() providerauth.Endpoints {
	return providerauth.EndpointsAt(f.Server.URL)
}

// Manager returns a Manager wired to the fake.
func (f *Fake) Manager() *providerauth.Manager {
	m := providerauth.NewManager()
	m.Endpoints = f.Endpoints()
	return m
}

// Approve plays the user: it opens the authorize address and returns where
// the provider sent the browser, without following it there.
func (f *Fake) Approve(t testing.TB, authorizeURL string) string {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(authorizeURL)
	if err != nil {
		t.Fatalf("open authorize address: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("authorize answered %d, want a redirect", res.StatusCode)
	}
	return res.Header.Get("Location")
}

// CopyCode plays the user on OpenRouter's copy-the-code page.
func (f *Fake) CopyCode(t testing.TB, authorizeURL string) string {
	t.Helper()
	res, err := http.Get(authorizeURL)
	if err != nil {
		t.Fatalf("open authorize address: %v", err)
	}
	defer res.Body.Close()
	var out struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || out.Code == "" {
		t.Fatalf("no code on the page: %v", err)
	}
	return out.Code
}

func (f *Fake) next(prefix string) string {
	f.serial++
	return fmt.Sprintf("%s-%d", prefix, f.serial)
}

func (f *Fake) discovery(w http.ResponseWriter, _ *http.Request) {
	json.NewEncoder(w).Encode(map[string]string{
		"issuer":              f.Server.URL,
		"jwks_uri":            f.Server.URL + "/jwks",
		"revocation_endpoint": f.Server.URL + "/chatgpt/revoke",
	})
}

func (f *Fake) jwks(w http.ResponseWriter, _ *http.Request) {
	pub := f.key.PublicKey
	json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": "k1", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
	}}})
}

func (f *Fake) chatGPTAuthorize(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	f.AuthorizeQueries = append(f.AuthorizeQueries, q)
	redirect, _ := url.Parse(q.Get("redirect_uri"))
	out := url.Values{"state": {q.Get("state")}}
	if f.DenyAuthorize {
		out.Set("error", "access_denied")
		redirect.RawQuery = out.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
		return
	}
	clientID := q.Get("client_id")
	if clientID == "dynamic_agent_client" {
		clientID = f.next("client")
		out.Set("client_id", clientID)
	}
	code := f.next("code")
	f.codes[code] = grant{
		challenge: q.Get("code_challenge"), nonce: q.Get("nonce"),
		clientID: clientID, redirect: q.Get("redirect_uri"),
	}
	out.Set("code", code)
	redirect.RawQuery = out.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func (f *Fake) scope() string {
	s := "openid profile email offline_access resource.invoke"
	if f.GrantPlanScope {
		s += " chatgpt.tokens.use.direct"
	}
	return s
}

func (f *Fake) idToken(clientID, nonce string) string {
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	claims := map[string]any{
		"iss": f.Server.URL, "sub": f.Sub, "aud": clientID, "email": f.Email,
		"nonce": nonce, "exp": time.Now().Add(time.Hour).Unix(),
	}
	for k, v := range f.ClaimOverrides {
		claims[k] = v
	}
	signed := enc(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"}) + "." + enc(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (f *Fake) chatGPTToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.ParseForm()
	clientID := r.Form.Get("client_id")
	issue := func(nonce string) {
		refresh := f.next("refresh")
		f.refreshTokens[refresh] = clientID
		out := map[string]any{
			"access_token": f.next("access"), "refresh_token": refresh, "token_type": "Bearer",
			"expires_in": f.ExpiresIn, "scope": f.scope(),
		}
		if nonce != "" {
			out["id_token"] = f.idToken(clientID, nonce)
		}
		json.NewEncoder(w).Encode(out)
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		g, ok := f.codes[r.Form.Get("code")]
		delete(f.codes, r.Form.Get("code"))
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		switch {
		case !ok, g.clientID != clientID, g.redirect != r.Form.Get("redirect_uri"),
			g.challenge != base64.RawURLEncoding.EncodeToString(sum[:]),
			r.Form.Get("resource") != "https://api.openai.com/v1":
			oauthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		issue(g.nonce)
	case "refresh_token":
		f.RefreshCalls++
		if f.RefreshError != "" {
			oauthError(w, http.StatusBadRequest, f.RefreshError)
			return
		}
		token := r.Form.Get("refresh_token")
		if f.refreshTokens[token] != clientID || clientID == "" {
			// A rotated-away token used again.
			oauthError(w, http.StatusBadRequest, "refresh_token_reused")
			return
		}
		delete(f.refreshTokens, token)
		issue("")
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
	}
}

func (f *Fake) chatGPTRevoke(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.ParseForm()
	token := r.Form.Get("token")
	f.Revoked = append(f.Revoked, token)
	delete(f.refreshTokens, token)
}

func (f *Fake) openRouterAuthorize(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	code := f.next("or-code")
	f.openRouter[code] = q.Get("code_challenge")
	cb := q.Get("callback_url")
	if cb == "" {
		json.NewEncoder(w).Encode(map[string]string{"code": code})
		return
	}
	redirect, _ := url.Parse(cb)
	out := url.Values{"code": {code}}
	if s := q.Get("state"); s != "" {
		out.Set("state", s)
	}
	redirect.RawQuery = out.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (f *Fake) openRouterKeys(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var in struct {
		Code     string `json:"code"`
		Verifier string `json:"code_verifier"`
		Method   string `json:"code_challenge_method"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	want, ok := f.openRouter[in.Code]
	delete(f.openRouter, in.Code)
	sum := sha256.Sum256([]byte(in.Verifier))
	if !ok || in.Method != "S256" || want != base64.RawURLEncoding.EncodeToString(sum[:]) {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": "Invalid code or code_verifier"}})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"key": f.next("sk-or-v1")})
}

// Locked runs fn with the fake's state held, for reading or changing it
// while requests may be in flight.
func (f *Fake) Locked(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}
