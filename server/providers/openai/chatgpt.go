package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/responses"

	"github.com/jdpedrie/psmith/server/providers"
)

// ChatGPT plan usage: Responses API requests on the public endpoint, paid
// for by the signed-in account's Plus or Pro plan. The endpoint accepts a
// narrower request than a key does; see docs/design/provider-sign-in.md.

// applyPlanUsageRules narrows a Responses request to what plan usage
// accepts. Sampling settings the user chose are dropped, not rejected: the
// alternative is a send that fails until they find and clear a setting.
func applyPlanUsageRules(params *responses.ResponseNewParams) {
	params.Store = param.NewOpt(false)
	params.Temperature = param.Opt[float64]{}
	params.TopP = param.Opt[float64]{}
	params.MaxOutputTokens = param.Opt[int64]{}
}

// planUsageErrors are the plan-usage failures a user can act on, in their
// terms. Everything else passes through as the provider worded it.
var planUsageErrors = map[string]string{
	"subscription_sharing_user_not_eligible":    "This ChatGPT account can't use its plan here. Plan usage needs Plus or Pro, and isn't offered in every region.",
	"subscription_sharing_usage_limit_exceeded": "Your ChatGPT plan's usage limit is reached. See chatgpt.com/settings/usage for when it resets.",
	"subscription_sharing_invalid_user":         "ChatGPT no longer accepts this sign-in. Sign in again in Settings.",
}

// planUsageMessage rewrites an error that carries a plan-usage code.
func planUsageMessage(msg string) string {
	for code, text := range planUsageErrors {
		if strings.Contains(msg, code) {
			return text
		}
	}
	return msg
}

// discoverPlanModels lists the models the signed-in account may use. The
// endpoint also returns models that exist but aren't offered for plan
// usage, marked by a visibility other than "list".
func discoverPlanModels(ctx context.Context, d *Driver) ([]providers.Model, error) {
	u, err := url.Parse(d.cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("chatgpt: parse base_url: %w", err)
	}
	u.Path = singleSlashJoin(u.Path, "models")

	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+d.cfg.APIKey)
	req.Header.Set("Accept", "application/json")
	httpClient := d.httpClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("chatgpt: list models: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("chatgpt: list models: HTTP %d", resp.StatusCode)
	}
	// Not the /v1/models shape a key gets: plan listings are a `models`
	// array keyed by slug, and the slug is what a send passes as the model.
	var parsed struct {
		Models []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Visibility  string `json:"visibility"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("chatgpt: decode models: %w", err)
	}
	out := make([]providers.Model, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		if m.Slug == "" || (m.Visibility != "" && m.Visibility != "list") {
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = m.Slug
		}
		out = append(out, providers.Model{ID: m.Slug, DisplayName: name})
	}
	return out, nil
}
