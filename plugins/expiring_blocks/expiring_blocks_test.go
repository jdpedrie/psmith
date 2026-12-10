package expiringblocks

import (
	"encoding/json"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
)

func build(t *testing.T, cfg string) pluginapi.Plugin {
	t.Helper()
	p, err := newExpiringBlocks(json.RawMessage(cfg))
	if err != nil {
		t.Fatalf("newExpiringBlocks(%s): %v", cfg, err)
	}
	return p
}

func TestDescribe(t *testing.T) {
	d, err := pluginapi.Describe(Name)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if d.DisplayName != "Expiring blocks" || d.Description == "" {
		t.Errorf("metadata: %+v", d)
	}
	if !d.Capabilities.Configurable {
		t.Error("expected Configurable")
	}
	// The plugin's promise is that the format lives in the system message.
	if d.Capabilities.SystemPrompter || d.Capabilities.HistoryTransformer {
		t.Errorf("the plugin must not write prompt text: %+v", d.Capabilities)
	}
}

func TestConfigFields(t *testing.T) {
	fields := build(t, "").(pluginapi.Configurable).ConfigFields()
	if len(fields) != 2 || fields[0].Name != "default_lifetime" || fields[1].Name != "hidden_by_default" {
		t.Fatalf("fields: %+v", fields)
	}
	if fields[0].Type != pluginapi.ConfigFieldNumber || fields[0].Default != nil {
		t.Errorf("default_lifetime should be a number with no default: %+v", fields[0])
	}
	if fields[1].Type != pluginapi.ConfigFieldBoolean || fields[1].Default != false {
		t.Errorf("hidden_by_default should be a boolean defaulting to false: %+v", fields[1])
	}
}

func TestRules(t *testing.T) {
	cases := []struct {
		name, cfg string
		want      pluginapi.ExpiringRule
	}{
		{"no config", "", pluginapi.ExpiringRule{Inline: true, After: -1}},
		{"empty object", "{}", pluginapi.ExpiringRule{Inline: true, After: -1}},
		{"null lifetime", `{"default_lifetime":null}`, pluginapi.ExpiringRule{Inline: true, After: -1}},
		{"lifetime zero is a real default", `{"default_lifetime":0}`, pluginapi.ExpiringRule{Inline: true, After: 0}},
		{"both set", `{"default_lifetime":2,"hidden_by_default":true}`, pluginapi.ExpiringRule{Inline: true, After: 2, Hidden: true}},
	}
	for _, c := range cases {
		got := build(t, c.cfg).(pluginapi.ExpiringBlockProvider).ExpiringBlockRules()
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestRejectsBadConfig(t *testing.T) {
	for _, cfg := range []string{`{"default_lifetime":-1}`, `{"default_lifetime":"two"}`, `not json`} {
		if _, err := newExpiringBlocks(json.RawMessage(cfg)); err == nil {
			t.Errorf("%s: want an error", cfg)
		}
	}
}

// End to end through the pipeline: attached, the tag is a block; with the
// plugin's defaults a bare tag is one too.
func TestPipelineHonoursTheTag(t *testing.T) {
	msg := "Header\n\n<expires>\nMetadata\n</expires>\n\nBody"
	bare := pluginapi.Pipeline{build(t, "")}.ExpiringRules()
	if got := pluginapi.StripExpiringBlocks(msg, bare, 5); got != msg {
		t.Errorf("no default lifetime: a bare tag should stay text, got %q", got)
	}
	withDefault := pluginapi.Pipeline{build(t, `{"default_lifetime":2}`)}.ExpiringRules()
	if got := pluginapi.StripExpiringBlocks(msg, withDefault, 3); got != "Header\n\nBody" {
		t.Errorf("default lifetime 2 at age 3: got %q", got)
	}
	if got := pluginapi.StripExpiringBlocks(msg, withDefault, 2); got != msg {
		t.Errorf("default lifetime 2 at age 2: got %q", got)
	}
	if got := pluginapi.UnwrapExpiringBlocks(msg, withDefault); got != "Header\n\nMetadata\n\nBody" {
		t.Errorf("display: got %q", got)
	}
	if got := (pluginapi.Pipeline{}).ExpiringRules(); len(got) != 0 {
		t.Errorf("without the plugin there is no rule: %+v", got)
	}
}
