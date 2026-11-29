package openai

import "testing"

func TestIsOfficialEndpoint(t *testing.T) {
	cases := map[string]bool{
		`{"api_key":"x","base_url":"https://api.openai.com/v1"}`:    true,
		`{"api_key":"x","base_url":"https://API.OpenAI.com/v1/"}`:   true,
		`{"api_key":"x","base_url":"https://openrouter.ai/api/v1"}`: false,
		`{"api_key":"x","base_url":"http://localhost:11434/v1"}`:    false,
		`{"api_key":"x"}`: false,
		`not json`:        false,
		``:                false,
	}
	for cfg, want := range cases {
		if got := IsOfficialEndpoint([]byte(cfg)); got != want {
			t.Errorf("IsOfficialEndpoint(%s) = %v, want %v", cfg, got, want)
		}
	}
	// A preset supplies the base URL when the config leaves it out.
	for _, p := range AllPresets() {
		cfg := []byte(`{"api_key":"x","preset_id":"` + string(p.ID) + `"}`)
		if got, want := IsOfficialEndpoint(cfg), isOfficialOpenAIBaseURL(p.BaseURL); got != want {
			t.Errorf("preset %s: IsOfficialEndpoint = %v, want %v", p.ID, got, want)
		}
	}
}
