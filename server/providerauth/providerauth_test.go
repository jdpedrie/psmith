package providerauth_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/providerauth"
	"github.com/jdpedrie/psmith/server/providerauth/authtest"
)

const loopback = "http://127.0.0.1:1455/auth/callback"

func startChatGPT(t *testing.T, m *providerauth.Manager, prev providerauth.OAuth) (*providerauth.Flow, string) {
	t.Helper()
	f, authorize, err := m.Start(providerauth.StartParams{
		Kind: providerauth.KindChatGPT, UserID: uuid.New(), RedirectURI: loopback,
		HostID: "urn:uuid:" + uuid.NewString(), Previous: prev,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return f, authorize
}

func signIn(t *testing.T, fake *authtest.Fake, m *providerauth.Manager) providerauth.Result {
	t.Helper()
	f, authorize := startChatGPT(t, m, providerauth.OAuth{})
	res, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	return res
}

func TestChatGPT_SignInReturnsTokensAndTheAccount(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	res := signIn(t, fake, m)
	if res.APIKey == "" || res.OAuth.RefreshToken == "" || res.OAuth.IDToken == "" {
		t.Fatalf("missing tokens: %+v", res)
	}
	if res.OAuth.AccountEmail != "pat@example.com" || res.OAuth.AccountSub != "user-1" {
		t.Errorf("account = %q %q", res.OAuth.AccountEmail, res.OAuth.AccountSub)
	}
	if !strings.HasPrefix(res.OAuth.ClientID, "client-") {
		t.Errorf("client id = %q, want the one the provider issued, not the registration placeholder", res.OAuth.ClientID)
	}
	if d := time.Until(res.OAuth.ExpiresAt); d < 50*time.Minute || d > 70*time.Minute {
		t.Errorf("expires in %v, want about an hour", d)
	}
}

func TestChatGPT_AuthorizeAddressCarriesWhatTheProviderRequires(t *testing.T) {
	fake := authtest.New(t)
	_, authorize := startChatGPT(t, fake.Manager(), providerauth.OAuth{})
	u, _ := url.Parse(authorize)
	q := u.Query()
	for k, want := range map[string]string{
		"client_id": "dynamic_agent_client", "agent_name_hint": "Psmith", "response_type": "code",
		"redirect_uri": loopback, "resource": "https://api.openai.com/v1", "code_challenge_method": "S256",
		"scope": "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct",
	} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	for _, k := range []string{"state", "nonce", "code_challenge", "ext_agent_host_id"} {
		if q.Get(k) == "" {
			t.Errorf("%s is missing", k)
		}
	}
}

func TestChatGPT_OnlyLoopbackRedirectsAreAccepted(t *testing.T) {
	m := authtest.New(t).Manager()
	for _, bad := range []string{
		"http://localhost:1455/auth/callback", "https://127.0.0.1:1455/auth/callback",
		"http://127.0.0.1:1455/other", "http://example.com/auth/callback", "http://127.0.0.1/auth/callback",
	} {
		if _, _, err := m.Start(providerauth.StartParams{Kind: providerauth.KindChatGPT, RedirectURI: bad, HostID: "urn:uuid:x"}); err == nil {
			t.Errorf("Start accepted %q", bad)
		}
	}
	f, _, err := m.Start(providerauth.StartParams{Kind: providerauth.KindChatGPT, HostID: "urn:uuid:x"})
	if err != nil || f.RedirectURI != providerauth.ChatGPTDefaultRedirect {
		t.Errorf("empty redirect = %q, %v; want the default loopback", f.RedirectURI, err)
	}
}

func TestChatGPT_ACallbackForAnotherSignInIsRefused(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	f1, a1 := startChatGPT(t, m, providerauth.OAuth{})
	_, a2 := startChatGPT(t, m, providerauth.OAuth{})
	_ = a1
	// The second flow's redirect, presented to the first.
	if _, err := m.Complete(context.Background(), f1, fake.Approve(t, a2)); err == nil {
		t.Fatal("Complete accepted a callback carrying another flow's state")
	}
}

func TestChatGPT_DeclinedPlanUsageIsNotASignIn(t *testing.T) {
	fake := authtest.New(t)
	fake.GrantPlanScope = false
	m := fake.Manager()
	f, authorize := startChatGPT(t, m, providerauth.OAuth{})
	_, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
	if err == nil || !strings.Contains(err.Error(), "plan usage") {
		t.Fatalf("err = %v, want one that says plan usage wasn't granted", err)
	}
}

func TestChatGPT_CancellingIsReportedAsCancelled(t *testing.T) {
	fake := authtest.New(t)
	fake.DenyAuthorize = true
	m := fake.Manager()
	f, authorize := startChatGPT(t, m, providerauth.OAuth{})
	_, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("err = %v, want cancelled", err)
	}
}

func TestChatGPT_AnIDTokenFromAnotherIssuerIsRefused(t *testing.T) {
	fake := authtest.New(t)
	impostor := authtest.New(t)
	m := fake.Manager()
	// Tokens come from the impostor; the keys we trust are the real one's.
	m.Endpoints.ChatGPTAuthorize = impostor.Endpoints().ChatGPTAuthorize
	m.Endpoints.ChatGPTToken = impostor.Endpoints().ChatGPTToken
	f, authorize := startChatGPT(t, m, providerauth.OAuth{})
	_, err := m.Complete(context.Background(), f, impostor.Approve(t, authorize))
	if err == nil || !strings.Contains(err.Error(), "identity token") {
		t.Fatalf("err = %v, want the identity token refused", err)
	}
}

func TestChatGPT_SigningInAgainReusesTheRegistration(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	first := signIn(t, fake, m)

	f, authorize := startChatGPT(t, m, first.OAuth)
	second, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if second.OAuth.ClientID != first.OAuth.ClientID {
		t.Errorf("client id changed: %q -> %q", first.OAuth.ClientID, second.OAuth.ClientID)
	}
	q := fake.AuthorizeQueries[1]
	if q.Get("client_id") != first.OAuth.ClientID || q.Get("id_token_hint") != first.OAuth.IDToken || q.Get("login_hint") != "pat@example.com" {
		t.Errorf("re-authorize query = %v", q)
	}
	if q.Get("agent_name_hint") != "" {
		t.Error("agent_name_hint is for first registration only")
	}
}

func TestChatGPT_SigningInAgainAsSomeoneElseIsRefused(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	first := signIn(t, fake, m)
	fake.Sub, fake.Email = "user-2", "sam@example.com"
	f, authorize := startChatGPT(t, m, first.OAuth)
	_, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
	if err == nil || !strings.Contains(err.Error(), "different ChatGPT account") {
		t.Fatalf("err = %v, want a different-account refusal", err)
	}
}

func TestChatGPT_RefreshRotatesTheRefreshToken(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	res := signIn(t, fake, m)

	token, next, err := m.Refresh(context.Background(), res.OAuth)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if token == "" || token == res.APIKey {
		t.Errorf("access token = %q, want a new one", token)
	}
	if next.RefreshToken == res.OAuth.RefreshToken {
		t.Error("refresh token did not rotate")
	}
	if next.IDToken != res.OAuth.IDToken || next.ClientID != res.OAuth.ClientID {
		t.Error("a refresh that returns no id token must keep the old one")
	}
	// The old refresh token is spent.
	if _, _, err := m.Refresh(context.Background(), res.OAuth); !errors.Is(err, providerauth.ErrSignInRequired) {
		t.Errorf("reusing a rotated token: err = %v, want ErrSignInRequired", err)
	}
}

func TestChatGPT_ADeadRefreshTokenClearsItAndAsksForSignIn(t *testing.T) {
	for _, code := range []string{"invalid_grant", "refresh_token_expired", "refresh_token_invalidated"} {
		fake := authtest.New(t)
		m := fake.Manager()
		res := signIn(t, fake, m)
		fake.RefreshError = code
		_, next, err := m.Refresh(context.Background(), res.OAuth)
		if !errors.Is(err, providerauth.ErrSignInRequired) {
			t.Fatalf("%s: err = %v", code, err)
		}
		if !next.NeedsSignIn || next.RefreshToken != "" {
			t.Errorf("%s: next = %+v", code, next)
		}
		if next.ClientID == "" || next.IDToken == "" {
			t.Errorf("%s: the registration and id token are what signing in again reuses", code)
		}
	}
}

func TestChatGPT_ATemporaryRefreshFailureKeepsTheTokens(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	res := signIn(t, fake, m)
	fake.RefreshError = "server_error"
	_, next, err := m.Refresh(context.Background(), res.OAuth)
	if err == nil || errors.Is(err, providerauth.ErrSignInRequired) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
	if next.RefreshToken != res.OAuth.RefreshToken || next.NeedsSignIn {
		t.Errorf("tokens were touched: %+v", next)
	}
}

func TestChatGPT_RevokeSendsTheRefreshToken(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	res := signIn(t, fake, m)
	if err := m.Revoke(context.Background(), res.OAuth); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if len(fake.Revoked) != 1 || fake.Revoked[0] != res.OAuth.RefreshToken {
		t.Errorf("revoked = %v", fake.Revoked)
	}
	// OpenRouter's key has nothing to revoke.
	if err := m.Revoke(context.Background(), providerauth.OAuth{Kind: providerauth.KindOpenRouter}); err != nil {
		t.Errorf("Revoke(openrouter): %v", err)
	}
}

func TestOpenRouter_RedirectFlowReturnsAKey(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	f, authorize, err := m.Start(providerauth.StartParams{Kind: providerauth.KindOpenRouter, RedirectURI: "http://localhost:43210/auth/callback"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !strings.HasPrefix(res.APIKey, "sk-or-v1") || res.OAuth.Kind != providerauth.KindOpenRouter {
		t.Errorf("res = %+v", res)
	}
}

func TestOpenRouter_APastedCodeWorksWithoutARedirect(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	f, authorize, err := m.Start(providerauth.StartParams{Kind: providerauth.KindOpenRouter})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(authorize, "callback_url") {
		t.Error("no redirect was asked for, so none should be sent")
	}
	res, err := m.Complete(context.Background(), f, "  "+fake.CopyCode(t, authorize)+"\n")
	if err != nil || res.APIKey == "" {
		t.Fatalf("Complete: %v %+v", err, res)
	}
}

func TestOpenRouter_ACodeFromAnotherFlowFailsPKCE(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	f1, _, _ := m.Start(providerauth.StartParams{Kind: providerauth.KindOpenRouter})
	_, a2, _ := m.Start(providerauth.StartParams{Kind: providerauth.KindOpenRouter})
	if _, err := m.Complete(context.Background(), f1, fake.CopyCode(t, a2)); err == nil {
		t.Fatal("a code issued for another flow's challenge was accepted")
	}
}

func TestFlows_CompleteOnceAndExpire(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	now := time.Now()
	m.Now = func() time.Time { return now }
	f, _, _ := m.Start(providerauth.StartParams{Kind: providerauth.KindOpenRouter})
	if _, err := m.Take(f.ID); err != nil {
		t.Fatalf("Take: %v", err)
	}
	if _, err := m.Take(f.ID); !errors.Is(err, providerauth.ErrFlowNotFound) {
		t.Errorf("second Take: %v", err)
	}
	f, _, _ = m.Start(providerauth.StartParams{Kind: providerauth.KindOpenRouter})
	now = now.Add(11 * time.Minute)
	if _, err := m.Take(f.ID); !errors.Is(err, providerauth.ErrFlowNotFound) {
		t.Errorf("expired Take: %v", err)
	}
}

func TestFlows_TakeByStateFindsTheFlowARedirectBelongsTo(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	f, authorize := startChatGPT(t, m, providerauth.OAuth{})
	u, _ := url.Parse(fake.Approve(t, authorize))
	got, err := m.TakeByState(u.Query().Get("state"))
	if err != nil || got.ID != f.ID {
		t.Fatalf("TakeByState = %v, %v", got, err)
	}
	if _, err := m.TakeByState(""); !errors.Is(err, providerauth.ErrFlowNotFound) {
		t.Error("an empty state must match nothing")
	}
}

func TestConfig_RedactRemovesEveryToken(t *testing.T) {
	cfg, err := providerauth.WriteResult([]byte(`{"preset_id":"chatgpt","base_url":"https://api.openai.com/v1"}`), "access-1",
		providerauth.OAuth{Kind: providerauth.KindChatGPT, RefreshToken: "refresh-1", IDToken: "id-1", ClientID: "client-1"})
	if err != nil {
		t.Fatal(err)
	}
	out := string(providerauth.Redact(cfg))
	for _, secret := range []string{"access-1", "refresh-1", "id-1", "client-1"} {
		if strings.Contains(out, secret) {
			t.Errorf("redacted config still holds %s: %s", secret, out)
		}
	}
	if !strings.Contains(out, `"preset_id":"chatgpt"`) {
		t.Errorf("redaction dropped ordinary fields: %s", out)
	}
	orCfg, _ := providerauth.WriteResult([]byte(`{"preset_id":"openrouter"}`), "sk-or-v1-abc", providerauth.OAuth{Kind: providerauth.KindOpenRouter})
	if got := string(providerauth.Redact(orCfg)); !strings.Contains(got, "sk-or-v1-abc") || strings.Contains(got, "oauth") {
		t.Errorf("an OpenRouter key is an ordinary key and stays visible like a pasted one: %s", got)
	}
	plain := []byte(`{"api_key":"sk-user-pasted"}`)
	if string(providerauth.Redact(plain)) != string(plain) {
		t.Error("a pasted key is not a sign-in and is left alone")
	}
}

func TestEnsureFresh_RefreshesOnlyNearExpiry(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	res := signIn(t, fake, m)
	cfg, _ := providerauth.WriteResult([]byte(`{}`), res.APIKey, res.OAuth)

	out, changed, err := m.EnsureFresh(context.Background(), cfg)
	if err != nil || changed || string(out) != string(cfg) {
		t.Fatalf("a token with an hour left was refreshed: changed=%v err=%v", changed, err)
	}
	now := time.Now().Add(57 * time.Minute)
	m.Now = func() time.Time { return now }
	out, changed, err = m.EnsureFresh(context.Background(), cfg)
	if err != nil || !changed {
		t.Fatalf("a token with three minutes left was not refreshed: changed=%v err=%v", changed, err)
	}
	next, _ := providerauth.ReadOAuth(out)
	if next.RefreshToken == res.OAuth.RefreshToken || strings.Contains(string(out), res.APIKey) {
		t.Errorf("the stored config still holds the old tokens: %s", out)
	}
}

func TestChatGPT_ATamperedStateIsRefusedBeforeAnyExchange(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	f, authorize := startChatGPT(t, m, providerauth.OAuth{})
	// This flow's own code, so PKCE would pass: only the state is wrong.
	u, _ := url.Parse(fake.Approve(t, authorize))
	q := u.Query()
	q.Set("state", "someone-elses")
	u.RawQuery = q.Encode()
	if _, err := m.Complete(context.Background(), f, u.String()); err == nil {
		t.Fatal("a callback with the wrong state was exchanged")
	}
}

func TestOpenRouter_ATamperedStateIsRefused(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	f, authorize, _ := m.Start(providerauth.StartParams{Kind: providerauth.KindOpenRouter, RedirectURI: "http://localhost:43210/auth/callback"})
	u, _ := url.Parse(fake.Approve(t, authorize))
	q := u.Query()
	q.Set("state", "someone-elses")
	u.RawQuery = q.Encode()
	if _, err := m.Complete(context.Background(), f, u.String()); err == nil {
		t.Fatal("a callback with the wrong state was exchanged")
	}
}

// Each claim is checked on its own: the token is correctly signed by the
// provider we trust, and one claim is wrong.
func TestChatGPT_EachIDTokenClaimIsChecked(t *testing.T) {
	for name, override := range map[string]map[string]any{
		"issuer":   {"iss": "https://elsewhere.example"},
		"audience": {"aud": "another-client"},
		"nonce":    {"nonce": "another-sign-in"},
		"expiry":   {"exp": time.Now().Add(-time.Minute).Unix()},
		"subject":  {"sub": ""},
	} {
		fake := authtest.New(t)
		fake.ClaimOverrides = override
		m := fake.Manager()
		f, authorize := startChatGPT(t, m, providerauth.OAuth{})
		_, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
		if err == nil || !strings.Contains(err.Error(), "identity token") {
			t.Errorf("%s: err = %v, want the identity token refused", name, err)
		}
	}
}

func TestChatGPT_AnUnsignedIDTokenIsRefused(t *testing.T) {
	fake := authtest.New(t)
	m := fake.Manager()
	res := signIn(t, fake, m)
	// Strip the signature and claim no algorithm.
	parts := strings.Split(res.OAuth.IDToken, ".")
	forged := "eyJhbGciOiJub25lIn0." + parts[1] + "."
	if err := providerauth.VerifyIDTokenForTest(m, forged, res.OAuth.ClientID); err == nil {
		t.Fatal("an unsigned token was accepted")
	}
}
