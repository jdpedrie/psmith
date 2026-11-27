package providerauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

type discoveryDoc struct {
	Issuer     string `json:"issuer"`
	JWKSURI    string `json:"jwks_uri"`
	Revocation string `json:"revocation_endpoint"`
}

func (m *Manager) postForm(ctx context.Context, endpoint string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := m.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, data, err
}

func (m *Manager) exchangeChatGPT(ctx context.Context, f *Flow, cb callback) (Result, error) {
	clientID := f.previous.ClientID
	switch {
	case clientID == "" && cb.clientID == "":
		return Result{}, errors.New("ChatGPT didn't finish registering Psmith; start the sign-in again")
	case clientID == "":
		clientID = cb.clientID
	case cb.clientID != "" && cb.clientID != clientID:
		// A different registration's tokens must never land on this one.
		return Result{}, errors.New("ChatGPT answered for a different registration; start the sign-in again")
	}
	status, data, err := m.postForm(ctx, m.Endpoints.ChatGPTToken, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {cb.code},
		"code_verifier": {f.verifier},
		"redirect_uri":  {f.RedirectURI},
		"resource":      {chatGPTResource},
	})
	if err != nil {
		return Result{}, fmt.Errorf("reach ChatGPT: %w", err)
	}
	if status != http.StatusOK {
		return Result{}, fmt.Errorf("ChatGPT refused the code (%d): %s", status, errorText(data))
	}
	var tok tokenResponse
	if err := json.Unmarshal(data, &tok); err != nil || tok.AccessToken == "" || tok.RefreshToken == "" {
		return Result{}, errors.New("ChatGPT returned no tokens")
	}
	scope := tok.Scope
	if scope == "" {
		scope = cb.scope
	}
	// A valid identity alone doesn't grant plan usage: the user can sign
	// in and decline it.
	if !hasScope(scope, chatGPTPlanScope) {
		return Result{}, errors.New("ChatGPT signed you in but didn't grant plan usage; this account or plan may not be eligible")
	}
	claims, err := m.verifyIDToken(ctx, tok.IDToken, clientID, f.nonce)
	if err != nil {
		return Result{}, fmt.Errorf("ChatGPT's identity token didn't check out: %w", err)
	}
	if f.previous.AccountSub != "" && claims.Sub != f.previous.AccountSub {
		return Result{}, errors.New("that's a different ChatGPT account from the one this provider uses; add it as a new provider instead")
	}
	return Result{
		APIKey: tok.AccessToken,
		OAuth: OAuth{
			Kind:         KindChatGPT,
			ClientID:     clientID,
			RefreshToken: tok.RefreshToken,
			IDToken:      tok.IDToken,
			ExpiresAt:    m.expiry(tok.ExpiresIn),
			Scopes:       scope,
			AccountSub:   claims.Sub,
			AccountEmail: claims.Email,
		},
	}, nil
}

func (m *Manager) expiry(expiresIn int64) time.Time {
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	return m.Now().Add(time.Duration(expiresIn) * time.Second).UTC()
}

func hasScope(scopes, want string) bool {
	for _, s := range strings.Fields(scopes) {
		if s == want {
			return true
		}
	}
	return false
}

// NeedsRefresh reports whether a sign-in's access token is close enough to
// expiry that the next request should refresh it first.
func (m *Manager) NeedsRefresh(o OAuth) bool {
	return o.Kind == KindChatGPT && !o.NeedsSignIn && m.Now().Add(refreshWindow).After(o.ExpiresAt)
}

// terminalRefreshErrors are the codes that mean the refresh token is dead.
var terminalRefreshErrors = map[string]bool{
	"invalid_grant": true, "invalid_refresh_token": true, "token_expired": true,
	"refresh_token_expired": true, "refresh_token_invalidated": true, "refresh_token_reused": true,
}

// Refresh trades the refresh token for a new access token. The refresh token
// rotates, so the caller must store the returned state before anything else
// can refresh again. ErrSignInRequired means the token is dead and the
// returned state, with its tokens cleared, is what to store.
func (m *Manager) Refresh(ctx context.Context, o OAuth) (accessToken string, next OAuth, err error) {
	status, data, err := m.postForm(ctx, m.Endpoints.ChatGPTToken, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {o.ClientID},
		"refresh_token": {o.RefreshToken},
		"resource":      {chatGPTResource},
	})
	if err != nil {
		return "", o, fmt.Errorf("reach ChatGPT to refresh the sign-in: %w", err)
	}
	if status != http.StatusOK {
		if code, _ := errorCode(data); terminalRefreshErrors[code] {
			next = o
			next.RefreshToken = ""
			next.NeedsSignIn = true
			return "", next, ErrSignInRequired
		}
		return "", o, fmt.Errorf("ChatGPT refused to refresh the sign-in (%d): %s", status, errorText(data))
	}
	var tok tokenResponse
	if err := json.Unmarshal(data, &tok); err != nil || tok.AccessToken == "" {
		return "", o, errors.New("ChatGPT returned no token on refresh")
	}
	next = o
	next.ExpiresAt = m.expiry(tok.ExpiresIn)
	if tok.RefreshToken != "" {
		next.RefreshToken = tok.RefreshToken
	}
	if tok.IDToken != "" {
		next.IDToken = tok.IDToken
	}
	if tok.Scope != "" {
		next.Scopes = tok.Scope
	}
	return tok.AccessToken, next, nil
}

// Revoke tells ChatGPT to forget the refresh token. An already-dead token
// revokes successfully.
func (m *Manager) Revoke(ctx context.Context, o OAuth) error {
	if o.Kind != KindChatGPT || o.RefreshToken == "" {
		return nil
	}
	doc, err := m.discover(ctx)
	if err != nil {
		return err
	}
	if doc.Revocation == "" {
		return errors.New("ChatGPT lists no revocation endpoint")
	}
	status, data, err := m.postForm(ctx, doc.Revocation, url.Values{
		"token":           {o.RefreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {o.ClientID},
	})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("revocation refused (%d): %s", status, errorText(data))
	}
	return nil
}

func (m *Manager) getJSON(ctx context.Context, endpoint string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	res, err := m.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", endpoint, res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(into)
}

func (m *Manager) discover(ctx context.Context) (*discoveryDoc, error) {
	m.discoveryMu.Lock()
	defer m.discoveryMu.Unlock()
	if m.discovery != nil {
		return m.discovery, nil
	}
	var doc discoveryDoc
	if err := m.getJSON(ctx, m.Endpoints.ChatGPTDiscovery, &doc); err != nil {
		return nil, fmt.Errorf("read ChatGPT's sign-in configuration: %w", err)
	}
	m.discovery = &doc
	return &doc, nil
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (k jwk) public() (any, error) {
	dec := func(s string) (*big.Int, error) {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			return nil, err
		}
		return new(big.Int).SetBytes(b), nil
	}
	switch k.Kty {
	case "RSA":
		n, err := dec(k.N)
		if err != nil {
			return nil, err
		}
		e, err := dec(k.E)
		if err != nil {
			return nil, err
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("unsupported curve %q", k.Crv)
		}
		x, err := dec(k.X)
		if err != nil {
			return nil, err
		}
		y, err := dec(k.Y)
		if err != nil {
			return nil, err
		}
		return &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, nil
	}
	return nil, fmt.Errorf("unsupported key type %q", k.Kty)
}

// signingKey returns the provider's key with the given id, refetching the
// set once when the id is new: providers rotate keys.
func (m *Manager) signingKey(ctx context.Context, kid string) (any, error) {
	doc, err := m.discover(ctx)
	if err != nil {
		return nil, err
	}
	m.discoveryMu.Lock()
	defer m.discoveryMu.Unlock()
	if k, ok := m.keys[kid]; ok {
		return k, nil
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := m.getJSON(ctx, doc.JWKSURI, &set); err != nil {
		return nil, fmt.Errorf("read ChatGPT's signing keys: %w", err)
	}
	m.keys = map[string]any{}
	for _, k := range set.Keys {
		if pub, err := k.public(); err == nil {
			m.keys[k.Kid] = pub
		}
	}
	if k, ok := m.keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("no signing key %q", kid)
}

type idClaims struct {
	Iss   string          `json:"iss"`
	Sub   string          `json:"sub"`
	Aud   json.RawMessage `json:"aud"`
	Exp   int64           `json:"exp"`
	Nonce string          `json:"nonce"`
	Email string          `json:"email"`
}

func (c idClaims) hasAudience(want string) bool {
	var one string
	if json.Unmarshal(c.Aud, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(c.Aud, &many) == nil {
		for _, a := range many {
			if a == want {
				return true
			}
		}
	}
	return false
}

// verifyIDToken checks the token's signature against the provider's keys and
// that it was issued by them, to this registration, for this sign-in.
func (m *Manager) verifyIDToken(ctx context.Context, token, clientID, nonce string) (idClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return idClaims{}, errors.New("not a signed token")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(hb, &header) != nil {
		return idClaims{}, errors.New("unreadable token header")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return idClaims{}, errors.New("unreadable token signature")
	}
	key, err := m.signingKey(ctx, header.Kid)
	if err != nil {
		return idClaims{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	switch header.Alg {
	case "RS256":
		pub, ok := key.(*rsa.PublicKey)
		if !ok || rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig) != nil {
			return idClaims{}, errors.New("bad signature")
		}
	case "ES256":
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok || len(sig) != 64 || !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			return idClaims{}, errors.New("bad signature")
		}
	default:
		// Includes "none": an unsigned token proves nothing.
		return idClaims{}, fmt.Errorf("unsupported signature algorithm %q", header.Alg)
	}
	var claims idClaims
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(pb, &claims) != nil {
		return idClaims{}, errors.New("unreadable token claims")
	}
	doc, err := m.discover(ctx)
	if err != nil {
		return idClaims{}, err
	}
	switch {
	case claims.Iss != doc.Issuer:
		return idClaims{}, errors.New("wrong issuer")
	case !claims.hasAudience(clientID):
		return idClaims{}, errors.New("issued to a different registration")
	case m.Now().Unix() >= claims.Exp:
		return idClaims{}, errors.New("expired")
	case claims.Nonce != nonce:
		return idClaims{}, errors.New("issued for a different sign-in")
	case claims.Sub == "":
		return idClaims{}, errors.New("names no account")
	}
	return claims, nil
}
