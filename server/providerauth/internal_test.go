package providerauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

var fixedNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// stub is a provider whose every answer the test sets, for the responses the
// well-behaved authtest fake never gives.
type stub struct {
	srv *httptest.Server
	ec  *ecdsa.PrivateKey
	rsa *rsa.PrivateKey

	mu              sync.Mutex
	tokenStatus     int
	tokenBody       string
	tokenForms      []url.Values
	discoveryStatus int
	noRevocation    bool
	jwksStatus      int
	jwksFetches     int
	// kid names the EC key in the key set; changing it is a key rotation.
	kid          string
	revokeStatus int
	revokeBody   string
	revokeForms  []url.Values
	keysStatus   int
	keysBody     string
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func newStub(t *testing.T) (*stub, *Manager) {
	t.Helper()
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := &stub{
		ec: ec, rsa: rk, kid: "ec-1",
		tokenStatus: http.StatusOK, discoveryStatus: http.StatusOK, jwksStatus: http.StatusOK,
		revokeStatus: http.StatusOK, keysStatus: http.StatusOK,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/discovery", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.WriteHeader(s.discoveryStatus)
		doc := map[string]string{"issuer": s.srv.URL, "jwks_uri": s.srv.URL + "/jwks"}
		if !s.noRevocation {
			doc["revocation_endpoint"] = s.srv.URL + "/revoke"
		}
		json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.jwksFetches++
		w.WriteHeader(s.jwksStatus)
		x, y := make([]byte, 32), make([]byte, 32)
		s.ec.X.FillBytes(x)
		s.ec.Y.FillBytes(y)
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "EC", "kid": s.kid, "crv": "P-256", "x": b64(x), "y": b64(y)},
			{"kty": "RSA", "kid": "rsa-1", "n": b64(s.rsa.N.Bytes()), "e": b64([]byte{1, 0, 1})},
			// Keys this server can't use; they must be skipped, not fatal.
			{"kty": "EC", "kid": "p384", "crv": "P-384", "x": b64(x), "y": b64(y)},
			{"kty": "OKP", "kid": "ed"},
			{"kty": "RSA", "kid": "broken", "n": "!!!", "e": "AQAB"},
		}})
	})
	form := func(into *[]url.Values, status *int, body *string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			r.ParseForm()
			*into = append(*into, r.PostForm)
			w.WriteHeader(*status)
			w.Write([]byte(*body))
		}
	}
	mux.HandleFunc("/token", form(&s.tokenForms, &s.tokenStatus, &s.tokenBody))
	mux.HandleFunc("/revoke", form(&s.revokeForms, &s.revokeStatus, &s.revokeBody))
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.WriteHeader(s.keysStatus)
		w.Write([]byte(s.keysBody))
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	m := &Manager{
		Endpoints: Endpoints{
			OpenRouterAuthorize: s.srv.URL + "/or-auth",
			OpenRouterExchange:  s.srv.URL + "/keys",
			ChatGPTAuthorize:    s.srv.URL + "/authorize",
			ChatGPTToken:        s.srv.URL + "/token",
			ChatGPTDiscovery:    s.srv.URL + "/discovery",
		},
		HTTP:  s.srv.Client(),
		Now:   func() time.Time { return fixedNow },
		flows: map[string]*Flow{},
	}
	return s, m
}

func (s *stub) set(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func encodeJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b64(b)
}

func (s *stub) claims(clientID, nonce string) map[string]any {
	return map[string]any{
		"iss": s.srv.URL, "sub": "acct-1", "aud": clientID, "email": "pat@example.com",
		"nonce": nonce, "exp": fixedNow.Add(time.Hour).Unix(),
	}
}

// es256 signs with the stub's EC key under the given key id.
func (s *stub) es256(t *testing.T, kid string, claims any) string {
	t.Helper()
	signed := encodeJSON(t, map[string]string{"alg": "ES256", "kid": kid}) + "." + encodeJSON(t, claims)
	return signed + "." + s.ecSig(t, signed)
}

func (s *stub) ecSig(t *testing.T, signed string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(signed))
	r, sv, err := ecdsa.Sign(rand.Reader, s.ec, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	sv.FillBytes(sig[32:])
	return b64(sig)
}

func (s *stub) rs256(t *testing.T, claims any) string {
	t.Helper()
	signed := encodeJSON(t, map[string]string{"alg": "RS256", "kid": "rsa-1"}) + "." + encodeJSON(t, claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.rsa, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + b64(sig)
}

func chatGPTFlow(prev OAuth) *Flow {
	return &Flow{
		Kind: KindChatGPT, RedirectURI: ChatGPTDefaultRedirect,
		verifier: "verifier", state: "state", nonce: "nonce", previous: prev,
	}
}

func wantErr(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want one containing %q", err, substr)
	}
}

func TestExchangeChatGPT_ClientIDMustBeKnownAndConsistent(t *testing.T) {
	s, m := newStub(t)
	_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}), callback{code: "c"})
	wantErr(t, err, "didn't finish registering")

	_, err = m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{ClientID: "mine"}), callback{code: "c", clientID: "theirs"})
	wantErr(t, err, "different registration")

	if n := len(s.tokenForms); n != 0 {
		t.Errorf("%d token requests sent for sign-ins refused up front", n)
	}
}

func TestExchangeChatGPT_Success_ES256AndFallbacks(t *testing.T) {
	s, m := newStub(t)
	idToken := s.es256(t, "ec-1", s.claims("client-9", "nonce"))
	// No scope and no lifetime in the answer: the callback's scope and a
	// one-hour default stand in.
	s.tokenBody = `{"access_token":"at","refresh_token":"rt","id_token":"` + idToken + `"}`

	res, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}),
		callback{code: "the-code", clientID: "client-9", scope: "openid " + chatGPTPlanScope})
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	want := Result{APIKey: "at", OAuth: OAuth{
		Kind: KindChatGPT, ClientID: "client-9", RefreshToken: "rt", IDToken: idToken,
		ExpiresAt: fixedNow.Add(time.Hour), Scopes: "openid " + chatGPTPlanScope,
		AccountSub: "acct-1", AccountEmail: "pat@example.com",
	}}
	if res != want {
		t.Errorf("result = %+v\nwant     %+v", res, want)
	}
	form := s.tokenForms[0]
	for k, v := range map[string]string{
		"grant_type": "authorization_code", "client_id": "client-9", "code": "the-code",
		"code_verifier": "verifier", "redirect_uri": ChatGPTDefaultRedirect, "resource": chatGPTResource,
	} {
		if form.Get(k) != v {
			t.Errorf("token request %s = %q, want %q", k, form.Get(k), v)
		}
	}
}

func TestExchangeChatGPT_Failures(t *testing.T) {
	cb := callback{code: "c", clientID: "client-9", scope: chatGPTPlanScope}

	t.Run("refused with the provider's reason", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenStatus, s.tokenBody = http.StatusBadRequest, `{"error":"invalid_grant","error_description":"code already used"}`
		_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}), cb)
		wantErr(t, err, "refused the code (400): code already used")
	})
	for name, body := range map[string]string{
		"not json":         `<html>`,
		"no access token":  `{"refresh_token":"rt"}`,
		"no refresh token": `{"access_token":"at"}`,
	} {
		t.Run("no tokens: "+name, func(t *testing.T) {
			s, m := newStub(t)
			s.tokenBody = body
			_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}), cb)
			wantErr(t, err, "returned no tokens")
		})
	}
	t.Run("plan scope granted nowhere", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenBody = `{"access_token":"at","refresh_token":"rt"}`
		_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}), callback{code: "c", clientID: "client-9", scope: "openid"})
		wantErr(t, err, "didn't grant plan usage")
	})
	t.Run("the answer's scope outranks the callback's", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenBody = `{"access_token":"at","refresh_token":"rt","scope":"openid"}`
		_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}), cb)
		wantErr(t, err, "didn't grant plan usage")
	})
	t.Run("unreachable", func(t *testing.T) {
		s, m := newStub(t)
		s.srv.Close()
		_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}), cb)
		wantErr(t, err, "reach ChatGPT")
	})
	t.Run("malformed token address", func(t *testing.T) {
		_, m := newStub(t)
		m.Endpoints.ChatGPTToken = "http://bad host/"
		_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{}), cb)
		wantErr(t, err, "reach ChatGPT")
	})
}

func TestVerifyIDToken(t *testing.T) {
	s, m := newStub(t)
	ctx := context.Background()
	good := s.claims("client-9", "nonce")
	with := func(k string, v any) map[string]any {
		c := s.claims("client-9", "nonce")
		c[k] = v
		return c
	}

	t.Run("ES256", func(t *testing.T) {
		claims, err := m.verifyIDToken(ctx, s.es256(t, "ec-1", good), "client-9", "nonce")
		if err != nil {
			t.Fatalf("verify: %v", err)
		}
		if claims.Sub != "acct-1" || claims.Email != "pat@example.com" {
			t.Errorf("claims = %+v", claims)
		}
	})
	t.Run("RS256", func(t *testing.T) {
		if _, err := m.verifyIDToken(ctx, s.rs256(t, good), "client-9", "nonce"); err != nil {
			t.Fatalf("verify: %v", err)
		}
	})
	t.Run("audience list naming this registration", func(t *testing.T) {
		tok := s.es256(t, "ec-1", with("aud", []string{"someone-else", "client-9"}))
		if _, err := m.verifyIDToken(ctx, tok, "client-9", "nonce"); err != nil {
			t.Fatalf("verify: %v", err)
		}
	})

	header := func(alg, kid string) string { return encodeJSON(t, map[string]string{"alg": alg, "kid": kid}) }
	goodPayload := encodeJSON(t, good)
	esHeaderPayload := header("ES256", "ec-1") + "." + goodPayload
	validSig := s.ecSig(t, esHeaderPayload)
	garbagePayload := header("ES256", "ec-1") + "." + b64([]byte("not json"))

	cases := []struct{ name, token, want string }{
		{"two parts", "a.b", "not a signed token"},
		{"header not base64", "!!!." + goodPayload + "." + validSig, "unreadable token header"},
		{"header not json", b64([]byte("nope")) + "." + goodPayload + "." + validSig, "unreadable token header"},
		{"signature not base64", esHeaderPayload + ".!!!", "unreadable token signature"},
		{"unknown key", s.es256(t, "retired", good), `no signing key "retired"`},
		{"unusable key in the set", header("ES256", "p384") + "." + goodPayload + "." + validSig, `no signing key "p384"`},
		{"signature over other bytes", header("ES256", "ec-1") + "." + encodeJSON(t, with("sub", "attacker")) + "." + validSig, "bad signature"},
		{"short ES256 signature", esHeaderPayload + "." + b64([]byte("short")), "bad signature"},
		{"RS256 claimed for an EC key", header("RS256", "ec-1") + "." + goodPayload + "." + validSig, "bad signature"},
		{"ES256 claimed for an RSA key", header("ES256", "rsa-1") + "." + goodPayload + "." + validSig, "bad signature"},
		{"HS256", header("HS256", "ec-1") + "." + goodPayload + "." + validSig, `unsupported signature algorithm "HS256"`},
		{"signed garbage claims", garbagePayload + "." + s.ecSig(t, garbagePayload), "unreadable token claims"},
		{"audience list without this registration", s.es256(t, "ec-1", with("aud", []string{"a", "b"})), "different registration"},
		{"audience of the wrong type", s.es256(t, "ec-1", with("aud", 7)), "different registration"},
		{"expires this second", s.es256(t, "ec-1", with("exp", fixedNow.Unix())), "expired"},
		{"wrong issuer", s.es256(t, "ec-1", with("iss", "https://elsewhere.example")), "wrong issuer"},
		{"wrong nonce", s.es256(t, "ec-1", with("nonce", "other")), "different sign-in"},
		{"no subject", s.es256(t, "ec-1", with("sub", "")), "names no account"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.verifyIDToken(ctx, tc.token, "client-9", "nonce")
			wantErr(t, err, tc.want)
		})
	}
}

// Providers rotate signing keys: a key id the cache doesn't know triggers one
// refetch, and a known one triggers none.
func TestSigningKey_RefetchesOnlyForAnUnknownKeyID(t *testing.T) {
	s, m := newStub(t)
	ctx := context.Background()
	if _, err := m.verifyIDToken(ctx, s.es256(t, "ec-1", s.claims("c", "n")), "c", "n"); err != nil {
		t.Fatalf("first verify: %v", err)
	}
	if _, err := m.verifyIDToken(ctx, s.es256(t, "ec-1", s.claims("c", "n")), "c", "n"); err != nil {
		t.Fatalf("second verify: %v", err)
	}
	if s.jwksFetches != 1 {
		t.Fatalf("key set fetched %d times for one key id, want 1", s.jwksFetches)
	}

	s.set(func() { s.kid = "ec-2" })
	if _, err := m.verifyIDToken(ctx, s.es256(t, "ec-2", s.claims("c", "n")), "c", "n"); err != nil {
		t.Fatalf("verify after rotation: %v", err)
	}
	if s.jwksFetches != 2 {
		t.Errorf("key set fetched %d times after a rotation, want 2", s.jwksFetches)
	}
	// The rotated-out key is gone with the old set.
	_, err := m.verifyIDToken(ctx, s.es256(t, "ec-1", s.claims("c", "n")), "c", "n")
	wantErr(t, err, `no signing key "ec-1"`)
}

func TestVerifyIDToken_ProviderConfigurationUnavailable(t *testing.T) {
	t.Run("discovery down", func(t *testing.T) {
		s, m := newStub(t)
		s.discoveryStatus = http.StatusServiceUnavailable
		_, err := m.verifyIDToken(context.Background(), s.es256(t, "ec-1", s.claims("c", "n")), "c", "n")
		wantErr(t, err, "read ChatGPT's sign-in configuration")
		wantErr(t, err, "answered 503")
	})
	t.Run("key set down", func(t *testing.T) {
		s, m := newStub(t)
		s.jwksStatus = http.StatusInternalServerError
		_, err := m.verifyIDToken(context.Background(), s.es256(t, "ec-1", s.claims("c", "n")), "c", "n")
		wantErr(t, err, "read ChatGPT's signing keys")
	})
	t.Run("discovery unreachable", func(t *testing.T) {
		s, m := newStub(t)
		tok := s.es256(t, "ec-1", s.claims("c", "n"))
		s.srv.Close()
		_, err := m.verifyIDToken(context.Background(), tok, "c", "n")
		wantErr(t, err, "read ChatGPT's sign-in configuration")
	})
	t.Run("malformed discovery address", func(t *testing.T) {
		s, m := newStub(t)
		m.Endpoints.ChatGPTDiscovery = "http://bad host/"
		_, err := m.verifyIDToken(context.Background(), s.es256(t, "ec-1", s.claims("c", "n")), "c", "n")
		wantErr(t, err, "read ChatGPT's sign-in configuration")
	})
}

func TestExchangeChatGPT_SigningInAgainAsAnotherAccountIsRefused(t *testing.T) {
	s, m := newStub(t)
	s.tokenBody = `{"access_token":"at","refresh_token":"rt","scope":"` + chatGPTPlanScope + `","id_token":"` +
		s.es256(t, "ec-1", s.claims("client-9", "nonce")) + `"}`
	_, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{ClientID: "client-9", AccountSub: "acct-other"}), callback{code: "c"})
	wantErr(t, err, "different ChatGPT account")

	// The same account, with the registration known only from the stored state.
	res, err := m.exchangeChatGPT(context.Background(), chatGPTFlow(OAuth{ClientID: "client-9", AccountSub: "acct-1"}), callback{code: "c"})
	if err != nil {
		t.Fatalf("same account: %v", err)
	}
	if res.OAuth.ClientID != "client-9" || res.OAuth.Scopes != chatGPTPlanScope {
		t.Errorf("oauth = %+v", res.OAuth)
	}
}

func TestRefresh(t *testing.T) {
	old := OAuth{
		Kind: KindChatGPT, ClientID: "client-9", RefreshToken: "rt-old", IDToken: "id-old",
		Scopes: "old scopes", ExpiresAt: fixedNow, AccountSub: "acct-1",
	}

	t.Run("a sparse answer keeps what it doesn't replace", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenBody = `{"access_token":"at-new","expires_in":120}`
		token, next, err := m.Refresh(context.Background(), old)
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		want := old
		want.ExpiresAt = fixedNow.Add(2 * time.Minute)
		if token != "at-new" || next != want {
			t.Errorf("token = %q, next = %+v\nwant %+v", token, next, want)
		}
		form := s.tokenForms[0]
		if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "rt-old" ||
			form.Get("client_id") != "client-9" || form.Get("resource") != chatGPTResource {
			t.Errorf("refresh request = %v", form)
		}
	})
	t.Run("a full answer replaces tokens and scope", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenBody = `{"access_token":"at-new","refresh_token":"rt-new","id_token":"id-new","scope":"new scopes","expires_in":60}`
		_, next, err := m.Refresh(context.Background(), old)
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if next.RefreshToken != "rt-new" || next.IDToken != "id-new" || next.Scopes != "new scopes" || next.AccountSub != "acct-1" {
			t.Errorf("next = %+v", next)
		}
	})
	t.Run("a dead token reported in the nested error shape", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenStatus, s.tokenBody = http.StatusUnauthorized, `{"error":{"code":"refresh_token_expired","message":"expired"}}`
		token, next, err := m.Refresh(context.Background(), old)
		if !errors.Is(err, ErrSignInRequired) {
			t.Fatalf("err = %v, want ErrSignInRequired", err)
		}
		if token != "" || next.RefreshToken != "" || !next.NeedsSignIn || next.ClientID != "client-9" {
			t.Errorf("token = %q, next = %+v; want the tokens cleared and the registration kept", token, next)
		}
	})
	t.Run("the error type stands in for a missing code", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenStatus, s.tokenBody = http.StatusBadRequest, `{"error":{"type":"invalid_grant"}}`
		_, _, err := m.Refresh(context.Background(), old)
		if !errors.Is(err, ErrSignInRequired) {
			t.Fatalf("err = %v, want ErrSignInRequired", err)
		}
	})
	t.Run("a temporary refusal keeps the state", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenStatus, s.tokenBody = http.StatusServiceUnavailable, `{"error":"temporarily_unavailable"}`
		_, next, err := m.Refresh(context.Background(), old)
		wantErr(t, err, "refused to refresh the sign-in (503): temporarily_unavailable")
		if errors.Is(err, ErrSignInRequired) || next != old {
			t.Errorf("err = %v, next = %+v; a temporary failure must not clear the sign-in", err, next)
		}
	})
	for name, body := range map[string]string{"not json": `oops`, "no access token": `{"refresh_token":"rt-new"}`} {
		t.Run("200 with "+name, func(t *testing.T) {
			s, m := newStub(t)
			s.tokenBody = body
			_, next, err := m.Refresh(context.Background(), old)
			wantErr(t, err, "returned no token on refresh")
			if next != old {
				t.Errorf("next = %+v, want the state untouched", next)
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		s, m := newStub(t)
		s.srv.Close()
		_, next, err := m.Refresh(context.Background(), old)
		wantErr(t, err, "reach ChatGPT to refresh the sign-in")
		if next != old {
			t.Errorf("next = %+v, want the state untouched", next)
		}
	})
}

func TestRevoke(t *testing.T) {
	live := OAuth{Kind: KindChatGPT, ClientID: "client-9", RefreshToken: "rt"}

	t.Run("sends the token to the discovered endpoint", func(t *testing.T) {
		s, m := newStub(t)
		if err := m.Revoke(context.Background(), live); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		if len(s.revokeForms) != 1 {
			t.Fatalf("%d revoke requests, want 1", len(s.revokeForms))
		}
		f := s.revokeForms[0]
		if f.Get("token") != "rt" || f.Get("token_type_hint") != "refresh_token" || f.Get("client_id") != "client-9" {
			t.Errorf("revoke request = %v", f)
		}
	})
	t.Run("nothing to revoke asks nobody", func(t *testing.T) {
		s, m := newStub(t)
		s.discoveryStatus = http.StatusInternalServerError
		for _, o := range []OAuth{
			{Kind: KindOpenRouter, RefreshToken: "rt"},
			{Kind: KindChatGPT},
		} {
			if err := m.Revoke(context.Background(), o); err != nil {
				t.Errorf("Revoke(%+v) = %v, want nil without contacting the provider", o, err)
			}
		}
		if len(s.revokeForms) != 0 {
			t.Errorf("%d revoke requests sent", len(s.revokeForms))
		}
	})
	t.Run("discovery down", func(t *testing.T) {
		s, m := newStub(t)
		s.discoveryStatus = http.StatusInternalServerError
		wantErr(t, m.Revoke(context.Background(), live), "read ChatGPT's sign-in configuration")
	})
	t.Run("no revocation endpoint listed", func(t *testing.T) {
		s, m := newStub(t)
		s.noRevocation = true
		wantErr(t, m.Revoke(context.Background(), live), "lists no revocation endpoint")
	})
	t.Run("refused", func(t *testing.T) {
		s, m := newStub(t)
		s.revokeStatus, s.revokeBody = http.StatusForbidden, `{"error":{"message":"not your token"}}`
		wantErr(t, m.Revoke(context.Background(), live), "revocation refused (403): not your token")
	})
	t.Run("endpoint unreachable", func(t *testing.T) {
		_, m := newStub(t)
		m.discovery = &discoveryDoc{Revocation: "http://127.0.0.1:1/revoke"}
		if err := m.Revoke(context.Background(), live); err == nil {
			t.Fatal("Revoke succeeded against a dead endpoint")
		}
	})
}

func TestNeedsRefresh(t *testing.T) {
	_, m := newStub(t)
	base := OAuth{Kind: KindChatGPT, ExpiresAt: fixedNow.Add(refreshWindow + time.Second)}
	if m.NeedsRefresh(base) {
		t.Error("refresh wanted with more than the window left")
	}
	soon := base
	soon.ExpiresAt = fixedNow.Add(refreshWindow - time.Second)
	if !m.NeedsRefresh(soon) {
		t.Error("no refresh wanted inside the window")
	}
	dead := soon
	dead.NeedsSignIn = true
	if m.NeedsRefresh(dead) {
		t.Error("refresh wanted for a sign-in already known dead")
	}
	or := soon
	or.Kind = KindOpenRouter
	if m.NeedsRefresh(or) {
		t.Error("refresh wanted for an OpenRouter key, which never expires")
	}
}

func TestParseCallback(t *testing.T) {
	ok := []struct {
		name, raw string
		want      callback
	}{
		{"bare code", "  abc123\n", callback{code: "abc123"}},
		{"full address", "http://127.0.0.1:1455/auth/callback?code=c&state=s&client_id=cl&scope=a+b", callback{code: "c", state: "s", clientID: "cl", scope: "a b"}},
		{"fragment dropped", "http://x/cb?code=c&state=s#frag=1", callback{code: "c", state: "s"}},
		{"query alone", "code=c&state=s", callback{code: "c", state: "s"}},
	}
	for _, tc := range ok {
		got, err := parseCallback(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	bad := []struct{ name, raw, want string }{
		{"empty", "   ", "nothing to finish the sign-in with"},
		{"unparseable", "http://x/cb?code=%zz", "can't read that address"},
		{"cancelled", "http://x/cb?error=access_denied&state=s", "was cancelled"},
		{"refused with a description", "http://x/cb?error=server_error&error_description=try+later", "refused the sign-in: try later"},
		{"refused with a code only", "http://x/cb?error=server_error", "refused the sign-in: server_error"},
		{"no code", "http://x/cb?state=s", "no sign-in code"},
	}
	for _, tc := range bad {
		_, err := parseCallback(tc.raw)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one containing %q", tc.name, err, tc.want)
		}
	}
}

func TestErrorText(t *testing.T) {
	long := strings.Repeat("x", 300)
	cases := []struct{ name, body, want string }{
		{"flat code", `{"error":"invalid_grant"}`, "invalid_grant"},
		{"flat with description", `{"error":"invalid_grant","error_description":"used"}`, "used"},
		{"top-level message", `{"message":"nope"}`, "nope"},
		{"nested message", `{"error":{"code":"c","message":"nested"}}`, "nested"},
		{"nested code only", `{"error":{"code":"c"}}`, "c"},
		{"nested type only", `{"error":{"type":"t"}}`, "t"},
		{"not json", "  Bad Gateway\n", "Bad Gateway"},
		{"json without an error", `{"ok":false}`, `{"ok":false}`},
		{"long body cut", long, long[:200]},
	}
	for _, tc := range cases {
		if got := errorText([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: errorText = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestHasScope(t *testing.T) {
	if !hasScope("a  b\tc", "b") {
		t.Error("b not found among whitespace-separated scopes")
	}
	if hasScope("abc ab", "a") || hasScope("", "a") {
		t.Error("a prefix or an empty list matched")
	}
}

func TestEndpoints(t *testing.T) {
	e := EndpointsAt("http://fake")
	if e.APIBase(KindChatGPT) != "http://fake/chatgpt/api/v1" || e.APIBase(KindOpenRouter) != "http://fake/openrouter/api/v1" {
		t.Errorf("API bases = %q, %q", e.APIBase(KindChatGPT), e.APIBase(KindOpenRouter))
	}
	d := DefaultEndpoints()
	if d.APIBase(KindChatGPT) != "" || d.APIBase(KindOpenRouter) != "" {
		t.Error("production endpoints override the provider's own API address")
	}
	for name, u := range map[string]string{
		"openrouter authorize": d.OpenRouterAuthorize, "openrouter exchange": d.OpenRouterExchange,
		"chatgpt authorize": d.ChatGPTAuthorize, "chatgpt token": d.ChatGPTToken, "chatgpt discovery": d.ChatGPTDiscovery,
	} {
		if !strings.HasPrefix(u, "https://") {
			t.Errorf("%s = %q, want https", name, u)
		}
	}
	m := NewManager()
	if m.Endpoints != d || m.HTTP == nil || m.HTTP.Timeout == 0 || m.Now == nil || m.flows == nil {
		t.Errorf("NewManager = %+v", m)
	}
}

func TestStart_Validation(t *testing.T) {
	_, m := newStub(t)
	user := uuid.New()

	_, _, err := m.Start(StartParams{Kind: KindOpenRouter, UserID: user, RedirectURI: "not a url"})
	wantErr(t, err, "redirect_uri")
	_, _, err = m.Start(StartParams{Kind: KindChatGPT, UserID: user})
	wantErr(t, err, "host id is required")
	_, _, err = m.Start(StartParams{Kind: "github", UserID: user})
	wantErr(t, err, `unknown sign-in kind "github"`)
	for _, redirect := range []string{
		"https://127.0.0.1:1455/auth/callback",
		"http://localhost:1455/auth/callback",
		"http://127.0.0.1/auth/callback",
		"http://127.0.0.1:1455/other",
		"http://127.0.0.1:1455/auth/callback\x7f",
	} {
		_, _, err = m.Start(StartParams{Kind: KindChatGPT, UserID: user, HostID: "h", RedirectURI: redirect})
		wantErr(t, err, "ChatGPT only redirects to")
	}
	if len(m.flows) != 0 {
		t.Errorf("%d flows kept from refused starts", len(m.flows))
	}
}

func TestStart_ChatGPTDefaultsAndHints(t *testing.T) {
	_, m := newStub(t)
	f, authorize, err := m.Start(StartParams{Kind: KindChatGPT, UserID: uuid.New(), HostID: "host-1"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if f.RedirectURI != ChatGPTDefaultRedirect {
		t.Errorf("redirect = %q, want the default", f.RedirectURI)
	}
	if !f.ExpiresAt.Equal(fixedNow.Add(flowTTL)) {
		t.Errorf("expires at %v", f.ExpiresAt)
	}
	u, _ := url.Parse(authorize)
	q := u.Query()
	if q.Get("client_id") != chatGPTNewClient || q.Get("agent_name_hint") != "Psmith" || q.Get("ext_agent_host_id") != "host-1" {
		t.Errorf("first sign-in query = %v", q)
	}
	if q.Has("id_token_hint") || q.Has("login_hint") {
		t.Errorf("hints sent on a first sign-in: %v", q)
	}
	if q.Get("code_challenge") != challenge(f.verifier) || q.Get("state") != f.state || q.Get("nonce") != f.nonce {
		t.Errorf("query doesn't carry this flow's challenge, state and nonce: %v", q)
	}

	_, authorize, err = m.Start(StartParams{Kind: KindChatGPT, UserID: uuid.New(), HostID: "host-1",
		Previous: OAuth{ClientID: "client-9", IDToken: "old-id", AccountEmail: "pat@example.com"}})
	if err != nil {
		t.Fatalf("Start again: %v", err)
	}
	u, _ = url.Parse(authorize)
	q = u.Query()
	if q.Get("client_id") != "client-9" || q.Get("id_token_hint") != "old-id" || q.Get("login_hint") != "pat@example.com" || q.Has("agent_name_hint") {
		t.Errorf("sign-in-again query = %v", q)
	}

	_, authorize, err = m.Start(StartParams{Kind: KindChatGPT, UserID: uuid.New(), HostID: "host-1", Previous: OAuth{ClientID: "client-9"}})
	if err != nil {
		t.Fatalf("Start again without hints: %v", err)
	}
	u, _ = url.Parse(authorize)
	if q = u.Query(); q.Has("id_token_hint") || q.Has("login_hint") {
		t.Errorf("empty hints sent: %v", q)
	}
}

func TestStart_PrunesExpiredFlows(t *testing.T) {
	_, m := newStub(t)
	now := fixedNow
	m.Now = func() time.Time { return now }
	old, _, err := m.Start(StartParams{Kind: KindOpenRouter, UserID: uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(flowTTL - time.Second)
	kept, _, err := m.Start(StartParams{Kind: KindOpenRouter, UserID: uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	now = fixedNow.Add(flowTTL + time.Second)
	fresh, _, err := m.Start(StartParams{Kind: KindOpenRouter, UserID: uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	if _, there := m.flows[old.ID]; there {
		t.Error("expired flow survived the next Start")
	}
	if len(m.flows) != 2 || m.flows[kept.ID] == nil || m.flows[fresh.ID] == nil {
		t.Errorf("flows = %d, want the two unexpired ones", len(m.flows))
	}
}

func TestTakeByState_UnknownOrEmpty(t *testing.T) {
	_, m := newStub(t)
	f, _, err := m.Start(StartParams{Kind: KindOpenRouter, UserID: uuid.New(), RedirectURI: "http://app/cb"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.TakeByState(""); !errors.Is(err, ErrFlowNotFound) {
		t.Errorf("empty state: err = %v", err)
	}
	if _, err := m.TakeByState("someone-else"); !errors.Is(err, ErrFlowNotFound) {
		t.Errorf("unknown state: err = %v", err)
	}
	got, err := m.TakeByState(f.state)
	if err != nil || got != f {
		t.Fatalf("TakeByState = %v, %v; the misses must not have consumed the flow", got, err)
	}
}

func TestComplete_UnknownKindAndEmptyCallback(t *testing.T) {
	_, m := newStub(t)
	_, err := m.Complete(context.Background(), &Flow{Kind: "github"}, "code")
	wantErr(t, err, `unknown sign-in kind "github"`)
	_, err = m.Complete(context.Background(), &Flow{Kind: KindOpenRouter}, "")
	wantErr(t, err, "nothing to finish the sign-in with")
}

func TestExchangeOpenRouter_Failures(t *testing.T) {
	flow := &Flow{Kind: KindOpenRouter, verifier: "v"}
	t.Run("answer without a key", func(t *testing.T) {
		s, m := newStub(t)
		s.keysBody = `{"user_id":"u"}`
		_, err := m.Complete(context.Background(), flow, "code")
		wantErr(t, err, "OpenRouter returned no key")
	})
	t.Run("answer that isn't json", func(t *testing.T) {
		s, m := newStub(t)
		s.keysBody = `<html>`
		_, err := m.Complete(context.Background(), flow, "code")
		wantErr(t, err, "OpenRouter returned no key")
	})
	t.Run("refused", func(t *testing.T) {
		s, m := newStub(t)
		s.keysStatus, s.keysBody = http.StatusForbidden, `{"error":{"message":"Invalid code"}}`
		_, err := m.Complete(context.Background(), flow, "code")
		wantErr(t, err, "OpenRouter refused the code (403): Invalid code")
	})
	t.Run("unreachable", func(t *testing.T) {
		s, m := newStub(t)
		s.srv.Close()
		_, err := m.Complete(context.Background(), flow, "code")
		wantErr(t, err, "reach OpenRouter")
	})
	t.Run("malformed exchange address", func(t *testing.T) {
		_, m := newStub(t)
		m.Endpoints.OpenRouterExchange = "http://bad host/"
		if _, err := m.Complete(context.Background(), flow, "code"); err == nil {
			t.Fatal("exchange succeeded against a malformed address")
		}
	})
	t.Run("key returned", func(t *testing.T) {
		s, m := newStub(t)
		s.keysBody = `{"key":"sk-or-1"}`
		res, err := m.Complete(context.Background(), flow, "code")
		if err != nil || res.APIKey != "sk-or-1" || res.OAuth != (OAuth{Kind: KindOpenRouter}) {
			t.Errorf("res = %+v, %v", res, err)
		}
	})
}

func TestReadOAuth(t *testing.T) {
	for name, cfg := range map[string]string{
		"not json": `nope`, "no oauth": `{"api_key":"k"}`, "null oauth": `{"oauth":null}`, "kindless oauth": `{"oauth":{"client_id":"c"}}`,
	} {
		if o, ok := ReadOAuth([]byte(cfg)); ok || o != (OAuth{}) {
			t.Errorf("%s: ReadOAuth = %+v, %v; want none", name, o, ok)
		}
	}
	o, ok := ReadOAuth([]byte(`{"oauth":{"kind":"chatgpt","client_id":"c","needs_sign_in":true}}`))
	if !ok || o.Kind != KindChatGPT || o.ClientID != "c" || !o.NeedsSignIn {
		t.Errorf("ReadOAuth = %+v, %v", o, ok)
	}
}

func TestWriteResult(t *testing.T) {
	if _, err := WriteResult([]byte(`[1,2]`), "k", OAuth{Kind: KindChatGPT}); err == nil {
		t.Error("a config that isn't an object was accepted")
	}

	out, err := WriteResult(nil, "key-1", OAuth{Kind: KindOpenRouter})
	if err != nil {
		t.Fatalf("WriteResult(nil): %v", err)
	}
	var fresh map[string]json.RawMessage
	if err := json.Unmarshal(out, &fresh); err != nil || string(fresh["api_key"]) != `"key-1"` || len(fresh) != 2 {
		t.Errorf("config from nothing = %s (%v)", out, err)
	}

	out, err = WriteResult([]byte(`{"base_url":"http://x","api_key":"old","oauth":{"kind":"chatgpt","refresh_token":"old-rt"}}`),
		"new", OAuth{Kind: KindChatGPT, RefreshToken: "new-rt"})
	if err != nil {
		t.Fatalf("WriteResult: %v", err)
	}
	var got struct {
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
		OAuth   OAuth  `json:"oauth"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.BaseURL != "http://x" || got.APIKey != "new" || got.OAuth.RefreshToken != "new-rt" {
		t.Errorf("config = %s", out)
	}
}

func TestRedact_ByKind(t *testing.T) {
	plain := []byte(`{"api_key":"pasted","base_url":"http://x"}`)
	if got := Redact(plain); string(got) != string(plain) {
		t.Errorf("a pasted-key config changed: %s", got)
	}
	or := Redact([]byte(`{"api_key":"sk-or","oauth":{"kind":"openrouter"}}`))
	if string(or) != `{"api_key":"sk-or"}` {
		t.Errorf("OpenRouter config = %s, want the key kept and the sign-in state gone", or)
	}
	cg := Redact([]byte(`{"api_key":"access","base_url":"http://x","oauth":{"kind":"chatgpt","refresh_token":"rt"}}`))
	if string(cg) != `{"base_url":"http://x"}` {
		t.Errorf("ChatGPT config = %s, want neither token", cg)
	}
}

func TestEnsureFresh(t *testing.T) {
	cfgWith := func(t *testing.T, o OAuth) []byte {
		t.Helper()
		out, err := WriteResult([]byte(`{"base_url":"http://x"}`), "access-old", o)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	expiring := OAuth{Kind: KindChatGPT, ClientID: "client-9", RefreshToken: "rt-old", ExpiresAt: fixedNow.Add(time.Minute)}

	t.Run("configs with nothing to refresh pass through untouched", func(t *testing.T) {
		s, m := newStub(t)
		for name, cfg := range map[string][]byte{
			"pasted key":   []byte(`{"api_key":"k"}`),
			"openrouter":   cfgWith(t, OAuth{Kind: KindOpenRouter}),
			"long to live": cfgWith(t, OAuth{Kind: KindChatGPT, RefreshToken: "rt", ExpiresAt: fixedNow.Add(time.Hour)}),
		} {
			out, changed, err := m.EnsureFresh(context.Background(), cfg)
			if err != nil || changed || string(out) != string(cfg) {
				t.Errorf("%s: out = %s, changed = %v, err = %v", name, out, changed, err)
			}
		}
		if len(s.tokenForms) != 0 {
			t.Errorf("%d refresh requests sent", len(s.tokenForms))
		}
	})
	t.Run("a sign-in known dead fails without asking again", func(t *testing.T) {
		s, m := newStub(t)
		cfg := cfgWith(t, OAuth{Kind: KindChatGPT, ClientID: "c", NeedsSignIn: true})
		out, changed, err := m.EnsureFresh(context.Background(), cfg)
		if !errors.Is(err, ErrSignInRequired) || changed || string(out) != string(cfg) {
			t.Errorf("out = %s, changed = %v, err = %v", out, changed, err)
		}
		if len(s.tokenForms) != 0 {
			t.Errorf("%d refresh requests sent", len(s.tokenForms))
		}
	})
	t.Run("near expiry it refreshes and rewrites the credential", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenBody = `{"access_token":"access-new","refresh_token":"rt-new","expires_in":3600}`
		out, changed, err := m.EnsureFresh(context.Background(), cfgWith(t, expiring))
		if err != nil || !changed {
			t.Fatalf("changed = %v, err = %v", changed, err)
		}
		var got struct {
			BaseURL string `json:"base_url"`
			APIKey  string `json:"api_key"`
		}
		json.Unmarshal(out, &got)
		o, _ := ReadOAuth(out)
		if got.APIKey != "access-new" || got.BaseURL != "http://x" || o.RefreshToken != "rt-new" || !o.ExpiresAt.Equal(fixedNow.Add(time.Hour)) {
			t.Errorf("config = %s", out)
		}
	})
	t.Run("a dead refresh token is cleared and the change must be stored", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenStatus, s.tokenBody = http.StatusBadRequest, `{"error":"invalid_grant"}`
		out, changed, err := m.EnsureFresh(context.Background(), cfgWith(t, expiring))
		if !errors.Is(err, ErrSignInRequired) || !changed {
			t.Fatalf("changed = %v, err = %v", changed, err)
		}
		o, ok := ReadOAuth(out)
		if !ok || !o.NeedsSignIn || o.RefreshToken != "" {
			t.Errorf("stored state = %+v", o)
		}
		if strings.Contains(string(out), "access-old") {
			t.Errorf("the dead access token is still in the config: %s", out)
		}
	})
	t.Run("a temporary failure changes nothing", func(t *testing.T) {
		s, m := newStub(t)
		s.tokenStatus, s.tokenBody = http.StatusBadGateway, `upstream`
		cfg := cfgWith(t, expiring)
		out, changed, err := m.EnsureFresh(context.Background(), cfg)
		if err == nil || errors.Is(err, ErrSignInRequired) || changed || string(out) != string(cfg) {
			t.Errorf("out = %s, changed = %v, err = %v", out, changed, err)
		}
	})
}

func TestJWKPublic(t *testing.T) {
	for name, k := range map[string]jwk{
		"rsa bad modulus":  {Kty: "RSA", N: "!!!", E: "AQAB"},
		"rsa bad exponent": {Kty: "RSA", N: "AQAB", E: "!!!"},
		"ec bad x":         {Kty: "EC", Crv: "P-256", X: "!!!", Y: "AQ"},
		"ec bad y":         {Kty: "EC", Crv: "P-256", X: "AQ", Y: "!!!"},
		"ec other curve":   {Kty: "EC", Crv: "P-521", X: "AQ", Y: "AQ"},
		"unknown key type": {Kty: "oct"},
		"missing key type": {},
	} {
		if pub, err := k.public(); err == nil {
			t.Errorf("%s: got key %v, want an error", name, pub)
		}
	}
	pub, err := jwk{Kty: "RSA", N: b64([]byte{0x01, 0x00, 0x01}), E: "AQAB"}.public()
	if err != nil {
		t.Fatalf("rsa: %v", err)
	}
	if rk := pub.(*rsa.PublicKey); rk.E != 65537 || rk.N.Int64() != 65537 {
		t.Errorf("rsa key = %+v", rk)
	}
	pub, err = jwk{Kty: "EC", Crv: "P-256", X: "AQ", Y: "Ag"}.public()
	if err != nil {
		t.Fatalf("ec: %v", err)
	}
	if ek := pub.(*ecdsa.PublicKey); ek.Curve != elliptic.P256() || ek.X.Int64() != 1 || ek.Y.Int64() != 2 {
		t.Errorf("ec key = %+v", ek)
	}
}
