package conversations

import (
	"strings"
	"testing"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	basicgrounding "github.com/jdpedrie/psmith/plugins/basic_grounding"
	expiringblocks "github.com/jdpedrie/psmith/plugins/expiring_blocks"
	letteredchoices "github.com/jdpedrie/psmith/plugins/lettered_choices"
)

func buildPluginForDisplay(t *testing.T, name, cfg string) pluginapi.Plugin {
	t.Helper()
	var raw []byte
	if cfg != "" {
		raw = []byte(cfg)
	}
	p, err := pluginapi.Build(name, raw)
	if err != nil {
		t.Fatalf("build %s: %v", name, err)
	}
	return p
}

// lettered_choices implements ContentRenderer whatever its mode, so the
// pipeline seeds a parts list even in text mode, where the renderer leaves
// the text untouched. That text carried the raw <choices> tags, clients
// prefer ui_fragments over display_content whenever it is set, and the
// delimiters the display transform had stripped were back on screen.
func TestApplyDisplay_TextModeChoicesStayOutOfFragments(t *testing.T) {
	t.Parallel()
	pipeline := pluginapi.Pipeline{buildPluginForDisplay(t, letteredchoices.Name, "")}
	msg := &psmithv1.Message{
		Role:    psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
		Content: "Pick one.\n\n<choices>\nA. Attack\nB. Flee\n</choices>",
	}

	applyDisplay(msg, pipeline)

	if strings.Contains(msg.DisplayContent, "choices>") {
		t.Errorf("delimiters must be stripped from DisplayContent: %q", msg.DisplayContent)
	}
	if !strings.Contains(msg.DisplayContent, "A. Attack") {
		t.Errorf("choice text must survive: %q", msg.DisplayContent)
	}
	if len(msg.UiFragments) != 0 {
		t.Errorf("no renderer produced a component, so ui_fragments must stay empty for the markdown fallback; got %v", msg.UiFragments)
	}
}

// Renderers read the original content, so the prose they hand back between
// fragments still carries whatever another plugin's DisplayTransformer
// strips from the fallback. The fragment view has to match the fallback.
func TestApplyDisplay_TextPartsGetDisplayTransforms(t *testing.T) {
	t.Parallel()
	pipeline := pluginapi.Pipeline{
		buildPluginForDisplay(t, basicgrounding.Name, ""),
		buildPluginForDisplay(t, letteredchoices.Name, `{"output_mode":"component"}`),
	}
	msg := &psmithv1.Message{
		Role: psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
		Content: "<grounding>\nDate: 2026-09-22\n</grounding>Pick one.\n" +
			`<choices>{"items":[{"label":"Attack"},{"label":"Flee"}]}</choices>`,
	}

	applyDisplay(msg, pipeline)

	if strings.Contains(msg.DisplayContent, "grounding>") || strings.Contains(msg.DisplayContent, "choices>") {
		t.Errorf("fallback must strip both plugins' tags: %q", msg.DisplayContent)
	}
	if !strings.Contains(msg.DisplayContent, "A. Attack") {
		t.Errorf("component-mode fallback must render the choices as lettered text: %q", msg.DisplayContent)
	}

	sawChoices := false
	for _, f := range msg.UiFragments {
		switch f.Component {
		case "choice_list":
			sawChoices = true
		case "text":
			if strings.Contains(string(f.Props), "grounding>") {
				t.Errorf("text fragment must get the same strip as the fallback: %s", f.Props)
			}
		}
	}
	if !sawChoices {
		t.Errorf("expected a choice_list fragment; got %v", msg.UiFragments)
	}
}

// Expiring blocks reach the chat unwrapped: the inline tag's delimiters
// never show, a hidden block shows nothing, and a plugin's own delimiters
// are left for that plugin.
func TestApplyDisplay_ExpiringBlocks(t *testing.T) {
	t.Parallel()
	content := "<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"2\" hidden>\nplan: stall\n</expires>\n\nThe door opens."

	// Without the expiring_blocks plugin the tag is ordinary text.
	off := &psmithv1.Message{Role: psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT, Content: content}
	applyDisplay(off, nil)
	if off.DisplayContent != "" && off.DisplayContent != content {
		t.Errorf("plugin off: display = %q, want the content as typed", off.DisplayContent)
	}

	tagOn := buildPluginForDisplay(t, expiringblocks.Name, "")
	bare := &psmithv1.Message{Role: psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT, Content: content}
	applyDisplay(bare, pluginapi.Pipeline{tagOn})
	if want := "Status: day 3.\n\nThe door opens."; bare.DisplayContent != want {
		t.Errorf("tag on: display = %q, want %q", bare.DisplayContent, want)
	}
	if bare.Content != content {
		t.Error("stored content must keep every block")
	}

	withChoices := &psmithv1.Message{
		Role:    psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
		Content: content + "\n\n<choices>\nA. Attack\nB. Flee\n</choices>",
	}
	applyDisplay(withChoices, pluginapi.Pipeline{tagOn, buildPluginForDisplay(t, letteredchoices.Name, "")})
	for _, gone := range []string{"expires", "plan: stall", "choices>"} {
		if strings.Contains(withChoices.DisplayContent, gone) {
			t.Errorf("display still shows %q: %q", gone, withChoices.DisplayContent)
		}
	}
	for _, kept := range []string{"Status: day 3.", "The door opens.", "A. Attack"} {
		if !strings.Contains(withChoices.DisplayContent, kept) {
			t.Errorf("display lost %q: %q", kept, withChoices.DisplayContent)
		}
	}

	component := &psmithv1.Message{
		Role:    psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
		Content: "<expires after=\"1\" hidden>plan</expires>\n\nPick.\n\n<choices>{\"items\":[{\"label\":\"Attack\"}]}</choices>",
	}
	applyDisplay(component, pluginapi.Pipeline{buildPluginForDisplay(t, expiringblocks.Name, ""), buildPluginForDisplay(t, letteredchoices.Name, `{"output_mode":"component"}`)})
	if len(component.UiFragments) == 0 {
		t.Fatal("the choices renderer should still find its block")
	}
	for _, f := range component.UiFragments {
		if strings.Contains(string(f.Props), "plan") || strings.Contains(string(f.Props), "expires") {
			t.Errorf("fragment shows a hidden block: %s", f.Props)
		}
	}

	// A user who types the tag sees what they typed.
	user := &psmithv1.Message{Role: psmithv1.MessageRole_MESSAGE_ROLE_USER, Content: "what does <expires after=\"2\">x</expires> do?"}
	applyDisplay(user, pluginapi.Pipeline{buildPluginForDisplay(t, expiringblocks.Name, "")})
	if user.DisplayContent != user.Content {
		t.Errorf("user message was unwrapped: %q", user.DisplayContent)
	}
}
