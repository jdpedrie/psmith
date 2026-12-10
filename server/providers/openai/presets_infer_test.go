package openai

import "testing"

// A config saved before presets existed, or made as Custom, carries no
// preset_id. Its catalog id or its endpoint still says whose service it is.
func TestInferPreset(t *testing.T) {
	t.Parallel()
	for _, p := range AllPresets() {
		if p.ID == PresetChatGPT {
			continue // shares OpenAI's endpoint; only a sign-in makes one
		}
		if got := InferPreset("", p.BaseURL); got != p.ID {
			t.Errorf("InferPreset(base %q) = %q, want %q", p.BaseURL, got, p.ID)
		}
		if got := InferPreset(string(p.ID), ""); got != p.ID {
			t.Errorf("InferPreset(catalog %q) = %q, want %q", p.ID, got, p.ID)
		}
	}
	cases := []struct {
		catalog, base string
		want          PresetID
	}{
		{"", "", PresetCustom},
		{"", "https://llm.example.com/v1", PresetCustom},
		{"", "not a url", PresetCustom},
		{"nobody", "", PresetCustom},
		{"chatgpt", "", PresetCustom},
		{"", "https://API.OpenAI.com/v1/", PresetOpenAI},
		{"", "https://api.together.xyz/v1", PresetTogether},
		{"", "https://dashscope.aliyuncs.com/compatible-mode/v1", PresetQwen},
		{"", "http://nas.local:11434/v1", PresetOllama},
		{"togetherai", "", PresetTogether},
		{"alibaba", "", PresetQwen},
		// The endpoint is the stronger evidence: a proxy that borrows
		// OpenAI's catalog for metadata is not OpenAI.
		{"openai", "https://openrouter.ai/api/v1", PresetOpenRouter},
		{"openai", "https://llm.example.com/v1", PresetOpenAI},
	}
	for _, c := range cases {
		if got := InferPreset(c.catalog, c.base); got != c.want {
			t.Errorf("InferPreset(%q, %q) = %q, want %q", c.catalog, c.base, got, c.want)
		}
	}
}
