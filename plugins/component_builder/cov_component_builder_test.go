package componentbuilder

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
)

func TestComponentBuilder_Descriptor(t *testing.T) {
	t.Parallel()
	cb := buildComponentBuilder(t, "")
	if cb.Name() != Name || cb.DisplayName() != "Component Builder" || !strings.Contains(cb.Description(), "UIFragments") {
		t.Errorf("descriptor = %q / %q / %q", cb.Name(), cb.DisplayName(), cb.Description())
	}
	// Everything this plugin says goes after the user's own system text.
	if got := cb.PrependSystemMessage(); got != "" {
		t.Errorf("PrependSystemMessage = %q, want empty", got)
	}
}

func TestComponentBuilder_SystemMessagePositionWording(t *testing.T) {
	t.Parallel()
	cb := buildComponentBuilder(t, `{"components":[
		{"name":"head","component":"key_value","open_tag":"<h>","close_tag":"</h>","position":"START"},
		{"name":"tail","component":"choice_list","open_tag":"<t>","close_tag":"</t>","position":"end","instructions":"  Offer three.  "},
		{"name":"mid","component":"card_list","open_tag":"<m>","close_tag":"</m>"}
	]}`)
	msg := cb.AppendSystemMessage()
	for _, want := range []string{
		"## head (key_value)\n\nWhen you use the head component, place it at the START of your response, wrapped in the literal delimiters <h> and </h>.",
		"## tail (choice_list)\n\nWhen you use the tail component, place it at the END of your response, wrapped in the literal delimiters <t> and </t>.",
		"## mid (card_list)\n\nWhen you use the mid component, wrap its body in the literal delimiters <m> and </m>.",
		"valid JSON matching the component's expected shape. Anything before or after the delimiters is rendered as normal markdown.\n\nOffer three.\n\n## mid",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("system message is missing %q\nfull:\n%s", want, msg)
		}
	}
	if !strings.HasPrefix(msg, "[system_reminder] Special output components are available.") {
		t.Errorf("header missing: %q", msg[:60])
	}
	if h, tl, m := strings.Index(msg, "## head"), strings.Index(msg, "## tail"), strings.Index(msg, "## mid"); !(h < tl && tl < m) {
		t.Errorf("sections are not in config order: %d %d %d", h, tl, m)
	}
}

func TestComponentBuilder_StreamingTags(t *testing.T) {
	t.Parallel()
	cb := buildComponentBuilder(t, `{"components":[
		{"name":"a","component":"choice_list","open_tag":"<choices>","close_tag":"</choices>"},
		{"name":"b","component":"key_value","open_tag":"[[kv","close_tag":"kv]]"},
		{"name":"c","component":"card_list","open_tag":"<cards>","close_tag":"</other>"},
		{"name":"d","component":"scene_header","open_tag":"<scene>","close_tag":"</scene>"}
	]}`)
	want := []pluginapi.StreamingTag{
		{Tag: "choices", Component: "choice_list"},
		{Tag: "scene", Component: "scene_header"},
	}
	if got := cb.StreamingTags(); !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %+v, want %+v", got, want)
	}
	if got := buildComponentBuilder(t, "").StreamingTags(); len(got) != 0 {
		t.Errorf("no definitions: %+v", got)
	}
}

func TestExtractAngleTagName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		open, close string
		want        string
		ok          bool
	}{
		{"<a>", "</a>", "a", true},
		{"<scene_header>", "</scene_header>", "scene_header", true},
		{"<>", "</>", "", false},
		{"a>", "</a>", "", false},
		{"<a", "</a>", "", false},
		{"<a>", "<a>", "", false},
		{"<a>", "</a", "", false},
		{"<a>", "[/a]", "", false},
		{"<a>", "</>", "", false},
		{"<a>", "</b>", "", false},
		{"<ab>", "</a>", "", false},
	}
	for _, c := range cases {
		got, ok := extractAngleTagName(c.open, c.close)
		if got != c.want || ok != c.ok {
			t.Errorf("extractAngleTagName(%q, %q) = %q, %v; want %q, %v", c.open, c.close, got, ok, c.want, c.ok)
		}
	}
}

func TestComponentBuilder_UnmatchedOpenTagStaysAsText(t *testing.T) {
	t.Parallel()
	cb := buildComponentBuilder(t, `{"components":[{"name":"c","component":"choice_list","open_tag":"<c>","close_tag":"</c>"}]}`)

	in := `before <c>{"a":1}</c> middle <c>{"b":2} never closed`
	parts := cb.RenderContent([]pluginapi.ContentPart{pluginapi.NewTextPart(in)}, "assistant")
	if len(parts) != 3 {
		t.Fatalf("parts = %+v", parts)
	}
	if parts[0].Text != "before " {
		t.Errorf("lead = %q", parts[0].Text)
	}
	if parts[1].Fragment == nil || parts[1].Fragment.Component != "choice_list" || string(parts[1].Fragment.Props) != `{"a":1}` {
		t.Errorf("fragment = %+v", parts[1].Fragment)
	}
	if parts[2].Text != ` middle <c>{"b":2} never closed` {
		t.Errorf("unclosed tail = %q, want it verbatim", parts[2].Text)
	}

	// Only an unclosed tag: the text comes back whole.
	only := `<c>{"a":1}`
	parts = cb.RenderContent([]pluginapi.ContentPart{pluginapi.NewTextPart(only)}, "assistant")
	if len(parts) != 1 || parts[0].Text != only {
		t.Errorf("parts = %+v", parts)
	}
}

func TestComponentBuilder_BlockAtEndLeavesNoEmptyTextPart(t *testing.T) {
	t.Parallel()
	cb := buildComponentBuilder(t, `{"components":[{"name":"c","component":"choice_list","open_tag":"<c>","close_tag":"</c>"}]}`)
	parts := cb.RenderContent([]pluginapi.ContentPart{pluginapi.NewTextPart("<c>\n [1,2] \n</c>")}, "assistant")
	if len(parts) != 1 || parts[0].Fragment == nil || string(parts[0].Fragment.Props) != "[1,2]" {
		t.Errorf("parts = %+v, want one fragment with the trimmed body", parts)
	}
}
