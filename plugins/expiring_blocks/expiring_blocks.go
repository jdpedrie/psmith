// Package expiringblocks turns on the inline `<expires>` tag for a profile.
package expiringblocks

import (
	"encoding/json"
	"fmt"

	"github.com/jdpedrie/psmith/pluginapi"
)

// Name is the registered name for the expiring-blocks plugin.
const Name = "expiring_blocks"

// expiringBlocks registers the inline tag as an expiring rule and nothing
// else. It adds no prompt text on purpose: the reply's format, tag included,
// is the profile's system message to describe, in one place.
type expiringBlocks struct {
	cfg config
}

type config struct {
	// DefaultLifetime is used by a tag with no `after`. Nil means such a
	// tag is plain text.
	DefaultLifetime *int `json:"default_lifetime"`
	// HiddenByDefault hides a block whose tag has no `hidden` attribute.
	HiddenByDefault bool `json:"hidden_by_default"`
}

func newExpiringBlocks(configBytes json.RawMessage) (pluginapi.Plugin, error) {
	var cfg config
	if len(configBytes) > 0 {
		if err := json.Unmarshal(configBytes, &cfg); err != nil {
			return nil, fmt.Errorf("expiring_blocks: parse config: %w", err)
		}
		if cfg.DefaultLifetime != nil && *cfg.DefaultLifetime < 0 {
			return nil, fmt.Errorf("expiring_blocks: default_lifetime must be >= 0")
		}
	}
	return &expiringBlocks{cfg: cfg}, nil
}

func init() {
	pluginapi.Register(Name, newExpiringBlocks)
}

func (p *expiringBlocks) Name() string        { return Name }
func (p *expiringBlocks) DisplayName() string { return "Expiring blocks" }

func (p *expiringBlocks) Description() string {
	return "Lets a reply mark text that is only worth sending back to the model for a few turns. " +
		"Have your system message tell the model to wrap that text in <expires after=\"2\">…</expires>: " +
		"it stays in the chat and in the stored message, and leaves the prompt once it is two replies old and dropping it is cheap. " +
		"Add the word hidden to the tag (<expires after=\"2\" hidden>) to keep the text out of the chat as well. " +
		"This plugin adds nothing to the prompt; without it the tag is ordinary text."
}

func (p *expiringBlocks) ConfigFields() []pluginapi.ConfigField {
	return []pluginapi.ConfigField{
		{
			Name:        "default_lifetime",
			Display:     "Default lifetime",
			Description: "Replies a block outlives when its tag has no after attribute, so a bare <expires> works. Leave blank to require the attribute; a tag without it is then left as text.",
			Type:        pluginapi.ConfigFieldNumber,
		},
		{
			Name:        "hidden_by_default",
			Display:     "Hidden by default",
			Description: "Keep blocks out of the chat unless the tag says hidden=\"false\".",
			Type:        pluginapi.ConfigFieldBoolean,
			Default:     false,
		},
	}
}

// ExpiringBlockRules returns the one inline rule. When a block actually
// leaves the wire is the core's decision; see docs/design/expiring-blocks.md.
func (p *expiringBlocks) ExpiringBlockRules() []pluginapi.ExpiringRule {
	after := -1
	if p.cfg.DefaultLifetime != nil {
		after = *p.cfg.DefaultLifetime
	}
	return []pluginapi.ExpiringRule{{Inline: true, After: after, Hidden: p.cfg.HiddenByDefault}}
}
