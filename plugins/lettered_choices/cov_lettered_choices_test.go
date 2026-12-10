package letteredchoices

import (
	"reflect"
	"strings"
	"testing"
)

func TestLetteredChoices_ConfigRejectsBadInput(t *testing.T) {
	t.Parallel()
	if _, err := newLetteredChoices([]byte(`{"output_mode":`)); err == nil || !strings.Contains(err.Error(), "parse config") {
		t.Errorf("malformed config: err = %v", err)
	}
	if _, err := newLetteredChoices([]byte(`{"output_mode":"hologram"}`)); err == nil || !strings.Contains(err.Error(), `invalid output_mode "hologram"`) {
		t.Errorf("unknown output mode: err = %v", err)
	}
	// An explicit empty mode means text, not an error.
	if lc := buildLetteredChoices(t, `{"output_mode":""}`); lc.cfg.OutputMode != lcOutputModeText {
		t.Errorf("empty output_mode resolved to %q", lc.cfg.OutputMode)
	}
}

func TestRewriteJSONChoiceBodiesAsLettered(t *testing.T) {
	t.Parallel()
	open, closeTag := lcOpenTag, lcCloseTag
	cases := []struct {
		name, in, want string
	}{
		{"no block", "plain prose", "plain prose"},
		{
			"json body becomes lettered lines",
			"Pick: " + open + `{"items":[{"label":"Read"},{"label":" Write "}]}` + closeTag + " ok?",
			"Pick: " + open + "\nA. Read\nB. Write\n" + closeTag + " ok?",
		},
		{
			"text body is left alone",
			open + "A. Read\nB. Write" + closeTag,
			open + "A. Read\nB. Write" + closeTag,
		},
		{
			"unclosed block is left alone",
			"x " + open + `{"items":[{"label":"Read"}]}`,
			"x " + open + `{"items":[{"label":"Read"}]}`,
		},
		{
			"each block is handled on its own",
			open + `{"items":[{"label":"One"}]}` + closeTag + " mid " + open + "free text" + closeTag + " " + open + `{"items":[]}` + closeTag,
			open + "\nA. One\n" + closeTag + " mid " + open + "free text" + closeTag + " " + open + `{"items":[]}` + closeTag,
		},
	}
	for _, c := range cases {
		if got := rewriteJSONChoiceBodiesAsLettered(c.in); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestRenderLetteredFromJSONBody(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"", "   ", "not json", `{"items":[]}`, `{"other":1}`} {
		if got := renderLetteredFromJSONBody(in); got != "" {
			t.Errorf("renderLetteredFromJSONBody(%q) = %q, want empty", in, got)
		}
	}
	// A blank label is skipped but still consumes its letter, so the
	// letters line up with the positions the component mode assigned.
	got := renderLetteredFromJSONBody(`{"items":[{"label":"First"},{"label":"  "},{"label":"Third"}]}`)
	if got != "A. First\nC. Third" {
		t.Errorf("got %q", got)
	}

	var items []string
	for i := 0; i < 28; i++ {
		items = append(items, `{"label":"x"}`)
	}
	lines := strings.Split(renderLetteredFromJSONBody(`{"items":[`+strings.Join(items, ",")+`]}`), "\n")
	if len(lines) != 28 || lines[25] != "Z. x" || lines[26] != "Z. x" || lines[27] != "Z. x" {
		t.Errorf("past 26 items the letter must stay Z; tail = %v", lines[24:])
	}
}

func TestParseChoiceItems(t *testing.T) {
	t.Parallel()
	lc := buildLetteredChoices(t, `{"output_mode":"component"}`)
	for _, in := range []string{"", "  \n", "A. Read", `{"items":[]}`, `{"items":[{"label":" "}]}`} {
		if got := lc.parseChoiceItems(in); got != nil {
			t.Errorf("parseChoiceItems(%q) = %v, want nil", in, got)
		}
	}
	got := lc.parseChoiceItems(` {"items":[{"label":"Read"},{"label":""},{"label":" Write "}]} `)
	want := []map[string]string{
		{"label": "A. Read", "value": "A", "action": "send:A"},
		{"label": "C. Write", "value": "C", "action": "send:C"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("items = %v\nwant    %v", got, want)
	}

	var many []string
	for i := 0; i < 27; i++ {
		many = append(many, `{"label":"x"}`)
	}
	all := lc.parseChoiceItems(`{"items":[` + strings.Join(many, ",") + `]}`)
	if len(all) != 27 || all[25]["value"] != "Z" || all[26]["value"] != "Z" || all[26]["action"] != "send:Z" {
		t.Errorf("past 26 items the letter must stay Z; got %v", all[25:])
	}
}

func TestStripTagPreservingWordBoundary_NoOpInputs(t *testing.T) {
	t.Parallel()
	if got := stripTagPreservingWordBoundary("a<x>b", ""); got != "a<x>b" {
		t.Errorf("empty tag: %q", got)
	}
	if got := stripTagPreservingWordBoundary("nothing here", "<x>"); got != "nothing here" {
		t.Errorf("absent tag: %q", got)
	}
	if got := stripTagPreservingWordBoundary("Write<x>What <x>now", "<x>"); got != "Write What now" {
		t.Errorf("word boundary: %q", got)
	}
}
