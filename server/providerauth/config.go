package providerauth

import (
	"context"
	"encoding/json"
	"errors"
)

// ReadOAuth returns the sign-in state in a provider config, and whether
// there is one.
func ReadOAuth(cfg []byte) (OAuth, bool) {
	var c struct {
		OAuth *OAuth `json:"oauth"`
	}
	if json.Unmarshal(cfg, &c) != nil || c.OAuth == nil || c.OAuth.Kind == "" {
		return OAuth{}, false
	}
	return *c.OAuth, true
}

// WriteResult sets the credential and sign-in state on a provider config,
// leaving every other field as it was.
func WriteResult(cfg []byte, apiKey string, o OAuth) ([]byte, error) {
	m := map[string]json.RawMessage{}
	if len(cfg) > 0 {
		if err := json.Unmarshal(cfg, &m); err != nil {
			return nil, err
		}
	}
	key, _ := json.Marshal(apiKey)
	state, _ := json.Marshal(o)
	m["api_key"] = key
	m["oauth"] = state
	return json.Marshal(m)
}

// Redact removes what must not leave the server from a config that carries
// a sign-in: the tokens, and for ChatGPT the access token standing in as the
// API key. OpenRouter's sign-in returns an ordinary key, which clients see
// exactly as they see a pasted one.
func Redact(cfg []byte) []byte {
	o, ok := ReadOAuth(cfg)
	if !ok {
		return cfg
	}
	m := map[string]json.RawMessage{}
	if json.Unmarshal(cfg, &m) != nil {
		return []byte("{}")
	}
	delete(m, "oauth")
	if o.Kind != KindOpenRouter {
		delete(m, "api_key")
	}
	out, _ := json.Marshal(m)
	return out
}

// EnsureFresh returns a config whose access token is good for at least the
// refresh window. changed reports that the returned config differs and must
// be stored, which is also true alongside ErrSignInRequired: the dead tokens
// are cleared so the next request fails without asking the provider again.
func (m *Manager) EnsureFresh(ctx context.Context, cfg []byte) (out []byte, changed bool, err error) {
	o, ok := ReadOAuth(cfg)
	if !ok || o.Kind != KindChatGPT {
		return cfg, false, nil
	}
	if o.NeedsSignIn {
		return cfg, false, ErrSignInRequired
	}
	if !m.NeedsRefresh(o) {
		return cfg, false, nil
	}
	token, next, rerr := m.Refresh(ctx, o)
	if rerr != nil && !errors.Is(rerr, ErrSignInRequired) {
		return cfg, false, rerr
	}
	out, werr := WriteResult(cfg, token, next)
	if werr != nil {
		return cfg, false, werr
	}
	return out, true, rerr
}
