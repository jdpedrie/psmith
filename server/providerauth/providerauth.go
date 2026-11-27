// Package providerauth connects a provider by signing in instead of pasting a
// key: OpenRouter's PKCE flow, which returns an ordinary API key, and ChatGPT
// plan usage, which returns rotating tokens. The design, and why the server
// runs the whole flow, is in docs/design/provider-sign-in.md.
package providerauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	KindOpenRouter = "openrouter"
	KindChatGPT    = "chatgpt"

	// ChatGPTDefaultRedirect is the address used when the client can't
	// catch a redirect and the user pastes the result back. The path is
	// fixed by the provider; only the port may vary.
	ChatGPTDefaultRedirect = "http://127.0.0.1:1455/auth/callback"
	chatGPTRedirectPath    = "/auth/callback"
	chatGPTResource        = "https://api.openai.com/v1"
	chatGPTScopes          = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	chatGPTPlanScope       = "chatgpt.tokens.use.direct"
	chatGPTNewClient       = "dynamic_agent_client"

	flowTTL = 10 * time.Minute
	// refreshWindow is how close to expiry a token is refreshed. Wide
	// enough that a request built now doesn't open with a dead token.
	refreshWindow = 5 * time.Minute
)

// ErrSignInRequired means the stored tokens were rejected for good. Nothing
// short of the user signing in again will fix it.
var ErrSignInRequired = errors.New("sign in again: the provider no longer accepts the saved sign-in")

// ErrFlowNotFound covers an unknown, expired or already-used flow.
var ErrFlowNotFound = errors.New("this sign-in has expired; start it again")

// Endpoints are the provider addresses, replaceable so tests can stand in.
type Endpoints struct {
	OpenRouterAuthorize string
	OpenRouterExchange  string
	ChatGPTAuthorize    string
	ChatGPTToken        string
	// ChatGPTDiscovery is the OpenID configuration document. It names the
	// issuer, the signing keys and the revocation endpoint.
	ChatGPTDiscovery string
	// OpenRouterAPIBase and ChatGPTAPIBase, when set, replace the base URL a
	// signed-in provider is created with. Empty in production: the preset's
	// own address applies. A stand-in sets them so nothing a test signs in
	// ever calls the real API with a made-up credential.
	OpenRouterAPIBase string
	ChatGPTAPIBase    string
}

// APIBase returns the base URL override for a sign-in kind, or "".
func (e Endpoints) APIBase(kind string) string {
	if kind == KindChatGPT {
		return e.ChatGPTAPIBase
	}
	return e.OpenRouterAPIBase
}

// DefaultEndpoints are the real ones.
func DefaultEndpoints() Endpoints {
	return Endpoints{
		OpenRouterAuthorize: "https://openrouter.ai/auth",
		OpenRouterExchange:  "https://openrouter.ai/api/v1/auth/keys",
		ChatGPTAuthorize:    "https://auth.openai.com/api/accounts/authorize",
		ChatGPTToken:        "https://auth.openai.com/api/accounts/oauth/token",
		ChatGPTDiscovery:    "https://auth.openai.com/.well-known/openid-configuration",
	}
}

// EndpointsAt returns the endpoints of a stand-in served at base, laid out
// the way authtest's fake lays them out. psmithd uses it when
// PSMITH_PROVIDER_AUTH_BASE is set, so client test suites can sign in
// without the real providers.
func EndpointsAt(base string) Endpoints {
	return Endpoints{
		OpenRouterAuthorize: base + "/openrouter/auth",
		OpenRouterExchange:  base + "/openrouter/keys",
		ChatGPTAuthorize:    base + "/chatgpt/authorize",
		ChatGPTToken:        base + "/chatgpt/token",
		ChatGPTDiscovery:    base + "/.well-known/openid-configuration",
		OpenRouterAPIBase:   base + "/openrouter/api/v1",
		ChatGPTAPIBase:      base + "/chatgpt/api/v1",
	}
}

// OAuth is the sign-in state kept in a provider's config under "oauth". It
// holds secrets and never leaves the server.
type OAuth struct {
	Kind         string    `json:"kind"`
	ClientID     string    `json:"client_id,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	IDToken      string    `json:"id_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
	Scopes       string    `json:"scopes,omitempty"`
	AccountSub   string    `json:"account_sub,omitempty"`
	AccountEmail string    `json:"account_email,omitempty"`
	NeedsSignIn  bool      `json:"needs_sign_in,omitempty"`
}

// Flow is one sign-in in progress.
type Flow struct {
	ID          string
	Kind        string
	UserID      uuid.UUID
	ProviderID  uuid.UUID // uuid.Nil when the sign-in creates a provider
	RedirectURI string
	ExpiresAt   time.Time

	verifier string
	state    string
	nonce    string
	// previous is the sign-in being replaced, when signing in again.
	previous OAuth
}

// StartParams describe a sign-in to begin.
type StartParams struct {
	Kind        string
	UserID      uuid.UUID
	ProviderID  uuid.UUID
	RedirectURI string
	// HostID is this psmithd's stable identifier. ChatGPT only.
	HostID string
	// Previous is the provider's current sign-in when signing in again.
	Previous OAuth
}

// Result is a completed sign-in: the credential to send with, and the state
// to keep beside it.
type Result struct {
	APIKey string
	OAuth  OAuth
}

// Manager runs sign-in flows and refreshes what they return.
type Manager struct {
	Endpoints Endpoints
	HTTP      *http.Client
	Now       func() time.Time

	mu    sync.Mutex
	flows map[string]*Flow

	discoveryMu sync.Mutex
	discovery   *discoveryDoc
	keys        map[string]any
}

// NewManager returns a Manager against the real endpoints.
func NewManager() *Manager {
	return &Manager{
		Endpoints: DefaultEndpoints(),
		HTTP:      &http.Client{Timeout: 30 * time.Second},
		Now:       time.Now,
		flows:     map[string]*Flow{},
	}
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system has no randomness; nothing here is safe
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Start begins a sign-in and returns the address to open in a browser.
func (m *Manager) Start(p StartParams) (*Flow, string, error) {
	f := &Flow{
		ID:          randomToken(18),
		Kind:        p.Kind,
		UserID:      p.UserID,
		ProviderID:  p.ProviderID,
		RedirectURI: p.RedirectURI,
		ExpiresAt:   m.Now().Add(flowTTL),
		verifier:    randomToken(48),
		state:       randomToken(24),
		previous:    p.Previous,
	}
	var authorize string
	switch p.Kind {
	case KindOpenRouter:
		q := url.Values{
			"code_challenge":        {challenge(f.verifier)},
			"code_challenge_method": {"S256"},
			"key_label":             {"Psmith"},
		}
		// With no callback OpenRouter shows the code for copying, and
		// sends no state back.
		if f.RedirectURI != "" {
			if _, err := url.ParseRequestURI(f.RedirectURI); err != nil {
				return nil, "", fmt.Errorf("redirect_uri: %w", err)
			}
			q.Set("callback_url", f.RedirectURI)
			q.Set("state", f.state)
		}
		authorize = m.Endpoints.OpenRouterAuthorize + "?" + q.Encode()
	case KindChatGPT:
		if f.RedirectURI == "" {
			f.RedirectURI = ChatGPTDefaultRedirect
		}
		u, err := url.Parse(f.RedirectURI)
		if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != chatGPTRedirectPath || u.Port() == "" {
			return nil, "", fmt.Errorf("ChatGPT only redirects to http://127.0.0.1:<port>%s", chatGPTRedirectPath)
		}
		if p.HostID == "" {
			return nil, "", errors.New("host id is required")
		}
		f.nonce = randomToken(24)
		q := url.Values{
			"ext_agent_host_id":     {p.HostID},
			"response_type":         {"code"},
			"redirect_uri":          {f.RedirectURI},
			"scope":                 {chatGPTScopes},
			"resource":              {chatGPTResource},
			"state":                 {f.state},
			"nonce":                 {f.nonce},
			"code_challenge_method": {"S256"},
			"code_challenge":        {challenge(f.verifier)},
		}
		if p.Previous.ClientID != "" {
			// Signing in again reuses the registration; a new one would
			// leave the old listed under the user's connected apps.
			q.Set("client_id", p.Previous.ClientID)
			if p.Previous.IDToken != "" {
				q.Set("id_token_hint", p.Previous.IDToken)
			}
			if p.Previous.AccountEmail != "" {
				q.Set("login_hint", p.Previous.AccountEmail)
			}
		} else {
			q.Set("client_id", chatGPTNewClient)
			q.Set("agent_name_hint", "Psmith")
		}
		authorize = m.Endpoints.ChatGPTAuthorize + "?" + q.Encode()
	default:
		return nil, "", fmt.Errorf("unknown sign-in kind %q", p.Kind)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	for id, old := range m.flows {
		if now.After(old.ExpiresAt) {
			delete(m.flows, id)
		}
	}
	m.flows[f.ID] = f
	return f, authorize, nil
}

// Take removes and returns a pending flow. A flow completes once: a second
// attempt with the same code would fail at the provider anyway.
func (m *Manager) Take(flowID string) (*Flow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.flows[flowID]
	if !ok || m.Now().After(f.ExpiresAt) {
		delete(m.flows, flowID)
		return nil, ErrFlowNotFound
	}
	delete(m.flows, flowID)
	return f, nil
}

// TakeByState finds a pending flow from the state a redirect carried, for a
// callback that arrives without a session.
func (m *Manager) TakeByState(state string) (*Flow, error) {
	if state == "" {
		return nil, ErrFlowNotFound
	}
	m.mu.Lock()
	var id string
	for fid, f := range m.flows {
		if f.state == state {
			id = fid
		}
	}
	m.mu.Unlock()
	if id == "" {
		return nil, ErrFlowNotFound
	}
	return m.Take(id)
}

// callback is what a redirect, or a pasted code, carries.
type callback struct {
	code, state, clientID, scope string
}

func parseCallback(raw string) (callback, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return callback{}, errors.New("nothing to finish the sign-in with")
	}
	if !strings.ContainsAny(raw, "?=") {
		return callback{code: raw}, nil
	}
	query := raw
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		query = raw[i+1:]
	}
	if i := strings.IndexByte(query, '#'); i >= 0 {
		query = query[:i]
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return callback{}, fmt.Errorf("can't read that address: %w", err)
	}
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			return callback{}, errors.New("the sign-in was cancelled")
		}
		if d := q.Get("error_description"); d != "" {
			return callback{}, fmt.Errorf("the provider refused the sign-in: %s", d)
		}
		return callback{}, fmt.Errorf("the provider refused the sign-in: %s", e)
	}
	c := callback{code: q.Get("code"), state: q.Get("state"), clientID: q.Get("client_id"), scope: q.Get("scope")}
	if c.code == "" {
		return callback{}, errors.New("that address has no sign-in code in it")
	}
	return c, nil
}

// Complete exchanges what the redirect carried for a credential.
func (m *Manager) Complete(ctx context.Context, f *Flow, raw string) (Result, error) {
	cb, err := parseCallback(raw)
	if err != nil {
		return Result{}, err
	}
	switch f.Kind {
	case KindOpenRouter:
		// The copy-the-code page sends no state; the PKCE verifier is
		// what binds a pasted code to this flow.
		if f.RedirectURI != "" && cb.state != f.state {
			return Result{}, errors.New("that sign-in doesn't match the one in progress; start it again")
		}
		key, err := m.exchangeOpenRouter(ctx, f, cb.code)
		if err != nil {
			return Result{}, err
		}
		return Result{APIKey: key, OAuth: OAuth{Kind: KindOpenRouter}}, nil
	case KindChatGPT:
		if cb.state != f.state {
			return Result{}, errors.New("that sign-in doesn't match the one in progress; start it again")
		}
		return m.exchangeChatGPT(ctx, f, cb)
	}
	return Result{}, fmt.Errorf("unknown sign-in kind %q", f.Kind)
}

func (m *Manager) exchangeOpenRouter(ctx context.Context, f *Flow, code string) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"code":                  code,
		"code_verifier":         f.verifier,
		"code_challenge_method": "S256",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Endpoints.OpenRouterExchange, strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("reach OpenRouter: %w", err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenRouter refused the code (%d): %s", res.StatusCode, errorText(data))
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.Key == "" {
		return "", errors.New("OpenRouter returned no key")
	}
	return out.Key, nil
}

// errorText pulls a readable message out of an error body in either shape
// these providers use: {"error":"code"} or {"error":{"message":…}}.
func errorText(data []byte) string {
	code, msg := errorCode(data)
	switch {
	case msg != "":
		return msg
	case code != "":
		return code
	}
	s := strings.TrimSpace(string(data))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func errorCode(data []byte) (code, message string) {
	var flat struct {
		Error       json.RawMessage `json:"error"`
		Description string          `json:"error_description"`
		Message     string          `json:"message"`
	}
	if json.Unmarshal(data, &flat) != nil {
		return "", ""
	}
	message = flat.Description
	if message == "" {
		message = flat.Message
	}
	var s string
	if json.Unmarshal(flat.Error, &s) == nil {
		return s, message
	}
	var nested struct {
		Code    string `json:"code"`
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(flat.Error, &nested) == nil {
		code = nested.Code
		if code == "" {
			code = nested.Type
		}
		if nested.Message != "" {
			message = nested.Message
		}
	}
	return code, message
}
