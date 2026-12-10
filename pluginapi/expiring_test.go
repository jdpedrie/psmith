package pluginapi

import (
	"strings"
	"testing"
)

var choicesRule = ExpiringRule{Open: "<<choices>>", Close: "<</choices>>", After: 0}

// inlineTag turns the `<expires>` tag on with no defaults, as the
// expiring_blocks plugin does when its settings are blank.
var inlineTag = ExpiringRule{Inline: true, After: -1}

var inlineOnly = []ExpiringRule{inlineTag}

func TestFindExpiringBlocks_InlineAttributes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in string
		want     int
		after    int
		hidden   bool
	}{
		{"double quotes", `a <expires after="2">x</expires> b`, 1, 2, false},
		{"single quotes", `<expires after='3'>x</expires>`, 1, 3, false},
		{"bare value", `<expires after=4>x</expires>`, 1, 4, false},
		{"zero", `<expires after="0">x</expires>`, 1, 0, false},
		{"bare hidden", `<expires after="2" hidden>x</expires>`, 1, 2, true},
		{"hidden true", `<expires after="2" hidden="true">x</expires>`, 1, 2, true},
		{"hidden false", `<expires after="2" hidden="false">x</expires>`, 1, 2, false},
		{"hidden first", `<expires hidden after="1">x</expires>`, 1, 1, true},
		{"unknown attribute ignored", `<expires after="2" why="status">x</expires>`, 1, 2, false},
		{"no after", `<expires>x</expires>`, 0, 0, false},
		{"empty after", `<expires after="">x</expires>`, 0, 0, false},
		{"negative after", `<expires after="-1">x</expires>`, 0, 0, false},
		{"not a number", `<expires after="soon">x</expires>`, 0, 0, false},
		{"unclosed", `<expires after="2">x`, 0, 0, false},
		{"another tag", `<expiresoon after="2">x</expires>`, 0, 0, false},
	}
	for _, c := range cases {
		got := FindExpiringBlocks(c.in, inlineOnly)
		if len(got) != c.want {
			t.Errorf("%s: %d blocks, want %d", c.name, len(got), c.want)
			continue
		}
		if c.want == 1 && (got[0].After != c.after || got[0].Hidden != c.hidden || !got[0].Inline) {
			t.Errorf("%s: got %+v, want after %d hidden %v", c.name, got[0], c.after, c.hidden)
		}
	}
}

func TestFindExpiringBlocks_Offsets(t *testing.T) {
	t.Parallel()
	in := `ab<expires after="1">body</expires>cd`
	got := FindExpiringBlocks(in, inlineOnly)
	if len(got) != 1 {
		t.Fatalf("got %d blocks", len(got))
	}
	b := got[0]
	if in[b.Start:b.End] != `<expires after="1">body</expires>` || in[b.BodyStart:b.BodyEnd] != "body" {
		t.Errorf("span %q body %q", in[b.Start:b.End], in[b.BodyStart:b.BodyEnd])
	}
}

func TestFindExpiringBlocks_CodeFencesAreLeftAlone(t *testing.T) {
	t.Parallel()
	in := "Use it like this:\n\n```xml\n<expires after=\"2\">x</expires>\n```\n\n<expires after=\"1\">real</expires>\n\n~~~~\n<expires after=\"2\">y</expires>\n~~~\nstill fenced <expires after=\"2\">z</expires>\n~~~~\n"
	got := FindExpiringBlocks(in, inlineOnly)
	if len(got) != 1 || in[got[0].BodyStart:got[0].BodyEnd] != "real" {
		t.Fatalf("got %+v, want only the block outside the fences", got)
	}
	// An unterminated fence swallows the rest, as Markdown renders it.
	if n := len(FindExpiringBlocks("```\n<expires after=\"1\">x</expires>", inlineOnly)); n != 0 {
		t.Errorf("unterminated fence: %d blocks", n)
	}
}

func TestFindExpiringBlocks_PluginRulesAndNesting(t *testing.T) {
	t.Parallel()
	in := `<<choices>>{"items":[]}<</choices>> then <expires after="2">a <<choices>>inner<</choices>> b</expires> then <<choices>>open`
	got := FindExpiringBlocks(in, []ExpiringRule{choicesRule, inlineTag})
	if len(got) != 2 {
		t.Fatalf("got %d blocks, want 2: %+v", len(got), got)
	}
	if got[0].Inline || got[0].After != 0 || !got[1].Inline {
		t.Errorf("got %+v", got)
	}
	if in[got[1].BodyStart:got[1].BodyEnd] != "a <<choices>>inner<</choices>> b" {
		t.Errorf("outer block should swallow the inner: %q", in[got[1].BodyStart:got[1].BodyEnd])
	}
}

func TestStripExpiringBlocks(t *testing.T) {
	t.Parallel()
	msg := "Intro.\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\nThe door opens.\n\n<expires after=\"5\">plan</expires>"
	cases := []struct {
		name string
		age  int
		want string
	}{
		{"nothing below the lifetime", 2, msg},
		{"the short block goes", 3, "Intro.\n\nThe door opens.\n\n<expires after=\"5\">plan</expires>"},
		{"both go", 6, "Intro.\n\nThe door opens."},
	}
	for _, c := range cases {
		if got := StripExpiringBlocks(msg, inlineOnly, c.age); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	if got := StripExpiringBlocks("<expires after=\"0\">only</expires>", inlineOnly, 1); got != ExpiredPlaceholder {
		t.Errorf("a message that is all block strips to the placeholder, got %q", got)
	}
	if got := StripExpiringBlocks("The key <expires after=\"0\">(brass)</expires> turns.", inlineOnly, 1); got != "The key  turns." {
		t.Errorf("mid-sentence block: got %q", got)
	}
	stub := ExpiringRule{Open: "[[", Close: "]]", After: 0, Stub: "[status removed]"}
	if got := StripExpiringBlocks("A\n\n[[long status]]\n\nB", []ExpiringRule{stub}, 1); got != "A\n\n[status removed]\n\nB" {
		t.Errorf("stub: got %q", got)
	}
}

func TestStripExpiringBlocks_IsStable(t *testing.T) {
	t.Parallel()
	msg := "A\n\n<expires after=\"1\">x</expires>\n\nB\n\n<<choices>>c<</choices>>"
	rules := []ExpiringRule{choicesRule, inlineTag}
	once := StripExpiringBlocks(msg, rules, 2)
	if again := StripExpiringBlocks(msg, rules, 2); again != once {
		t.Errorf("same input gave different bytes: %q vs %q", once, again)
	}
	if once != "A\n\nB" {
		t.Errorf("got %q", once)
	}
}

func TestPendingExpiredBlocks(t *testing.T) {
	t.Parallel()
	msg := "0123<expires after=\"1\">ab</expires>--<expires after=\"4\">cd</expires>"
	short := len(`<expires after="1">ab</expires>`)
	long := len(`<expires after="4">cd</expires>`)
	age := func(n int32) *int32 { return &n }

	if _, _, ok := PendingExpiredBlocks(msg, inlineOnly, 1, nil); ok {
		t.Error("age 1 is inside both lifetimes")
	}
	first, bytes, ok := PendingExpiredBlocks(msg, inlineOnly, 2, nil)
	if !ok || first != 4 || bytes != short {
		t.Errorf("age 2: first %d bytes %d ok %v", first, bytes, ok)
	}
	if _, _, ok := PendingExpiredBlocks(msg, inlineOnly, 3, age(2)); ok {
		t.Error("the short block is already stripped and the long one is still live")
	}
	first, bytes, ok = PendingExpiredBlocks(msg, inlineOnly, 5, age(2))
	if !ok || first != 4+short+2 || bytes != long {
		t.Errorf("age 5 after a strip at 2: first %d bytes %d ok %v", first, bytes, ok)
	}
	_, bytes, _ = PendingExpiredBlocks(msg, inlineOnly, 5, nil)
	if bytes != short+long {
		t.Errorf("age 5 unstripped: bytes %d", bytes)
	}
}

func TestUnwrapExpiringBlocks(t *testing.T) {
	t.Parallel()
	hiddenRule := ExpiringRule{Open: "<plan>", Close: "</plan>", After: 1, Hidden: true}
	cases := []struct{ name, in, want string }{
		{"shown inline keeps its body", "A\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\nB", "A\n\nStatus: day 3.\n\nB"},
		{"shown inline mid-sentence", "The key <expires after=\"1\">(brass)</expires> turns.", "The key (brass) turns."},
		{"hidden inline goes", "A\n\n<expires after=\"2\" hidden>\nplan\n</expires>\n\nB", "A\n\nB"},
		{"hidden at the end", "A\n\n<expires after=\"2\" hidden>plan</expires>", "A"},
		{"plugin shown block untouched", "A <<choices>>c<</choices>>", "A <<choices>>c<</choices>>"},
		{"plugin hidden block goes", "A\n\n<plan>p</plan>\n\nB", "A\n\nB"},
		{"no blocks", "plain <b>text</b>", "plain <b>text</b>"},
	}
	for _, c := range cases {
		if got := UnwrapExpiringBlocks(c.in, []ExpiringRule{choicesRule, hiddenRule, inlineTag}); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

type rulePlugin struct{ rules []ExpiringRule }

func (rulePlugin) Name() string                         { return "rules" }
func (rulePlugin) DisplayName() string                  { return "Rules" }
func (rulePlugin) Description() string                  { return "" }
func (r rulePlugin) ExpiringBlockRules() []ExpiringRule { return r.rules }

func TestPipelineExpiringRules_DropsUnusableRules(t *testing.T) {
	t.Parallel()
	p := Pipeline{rulePlugin{rules: []ExpiringRule{
		choicesRule,
		{Open: "", Close: "x", After: 1},
		{Open: "x", Close: "", After: 1},
		{Open: "a", Close: "b", After: -2},
	}}}
	got := p.ExpiringRules()
	if len(got) != 1 || got[0] != choicesRule {
		t.Errorf("got %+v", got)
	}
}

// Every prefix of a streaming reply must render without a delimiter or a
// hidden word on screen.
func TestUnwrapExpiringBlocksStreaming_NoPrefixLeaks(t *testing.T) {
	t.Parallel()
	full := "Intro.\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"1\" hidden>\nSECRET plan\n</expires>\n\nThe door opens."
	for i := 0; i <= len(full); i++ {
		got := UnwrapExpiringBlocksStreaming(full[:i], inlineOnly)
		for _, leak := range []string{"<", ">", "expires", "SECRET", "after=", "hidden"} {
			if strings.Contains(got, leak) {
				t.Fatalf("prefix %d %q shows %q: %q", i, full[:i], leak, got)
			}
		}
	}
	if got, want := UnwrapExpiringBlocksStreaming(full, inlineOnly), "Intro.\n\nStatus: day 3.\n\nThe door opens."; got != want {
		t.Errorf("complete text = %q, want %q", got, want)
	}
}

func TestUnwrapExpiringBlocksStreaming_Cases(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"shown block still open shows its body", "A\n\n<expires after=\"2\">\nStatus: da", "A\n\nStatus: da"},
		{"hidden block still open shows nothing", "A\n\n<expires after=\"2\" hidden>\nplan so f", "A"},
		{"other tags are not held back", "a <b", "a <b"},
		{"less-than in prose", "if a < b then", "if a < b then"},
		{"a tag with a bad lifetime is text", "<expires after=\"x\">kept", "<expires after=\"x\">kept"},
		{"open fence is left alone", "```\n<expires after=\"1\">x", "```\n<expires after=\"1\">x"},
		{"no blocks", "plain", "plain"},
	}
	for _, c := range cases {
		if got := UnwrapExpiringBlocksStreaming(c.in, inlineOnly); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// Without an Inline rule the tag is text: found nowhere, stripped nowhere,
// shown as typed, and never held back while streaming.
func TestInlineTag_IsPlainTextUnlessARuleTurnsItOn(t *testing.T) {
	t.Parallel()
	msg := "A\n\n<expires after=\"0\" hidden>plan</expires>\n\nB"
	for _, rules := range [][]ExpiringRule{nil, {choicesRule}} {
		if got := FindExpiringBlocks(msg, rules); len(got) != 0 {
			t.Errorf("rules %v: found %+v", rules, got)
		}
		if got := StripExpiringBlocks(msg, rules, 5); got != msg {
			t.Errorf("rules %v: stripped to %q", rules, got)
		}
		if got := UnwrapExpiringBlocks(msg, rules); got != msg {
			t.Errorf("rules %v: unwrapped to %q", rules, got)
		}
		if got := UnwrapExpiringBlocksStreaming("A <expires aft", rules); got != "A <expires aft" {
			t.Errorf("rules %v: streaming held back a tag: %q", rules, got)
		}
	}
}

// The rule's After and Hidden stand in for attributes the tag leaves out.
// An attribute on the tag wins.
func TestInlineTag_RuleSuppliesDefaults(t *testing.T) {
	t.Parallel()
	defaults := []ExpiringRule{{Inline: true, After: 3, Hidden: true}}
	cases := []struct {
		in     string
		after  int
		hidden bool
	}{
		{`<expires>x</expires>`, 3, true},
		{`<expires after="1">x</expires>`, 1, true},
		{`<expires hidden="false">x</expires>`, 3, false},
		{`<expires after="0" hidden="false">x</expires>`, 0, false},
	}
	for _, c := range cases {
		got := FindExpiringBlocks(c.in, defaults)
		if len(got) != 1 || got[0].After != c.after || got[0].Hidden != c.hidden || !got[0].Inline {
			t.Errorf("%s: got %+v, want after %d hidden %v", c.in, got, c.after, c.hidden)
		}
	}
	// A bad lifetime is still not a block, default or no default.
	if got := FindExpiringBlocks(`<expires after="soon">x</expires>`, defaults); len(got) != 0 {
		t.Errorf("bad after with a default: %+v", got)
	}
	// With no default lifetime a bare tag is text.
	if got := FindExpiringBlocks(`<expires>x</expires>`, inlineOnly); len(got) != 0 {
		t.Errorf("bare tag with no default: %+v", got)
	}
	// A bare tag streams as a block once a default exists.
	if got := UnwrapExpiringBlocksStreaming("A\n\n<expires>\nsecret so f", defaults); got != "A" {
		t.Errorf("streaming bare hidden tag: %q", got)
	}
}

func TestPipelineExpiringRules_KeepsOneInlineRule(t *testing.T) {
	t.Parallel()
	p := Pipeline{
		rulePlugin{rules: []ExpiringRule{{Inline: true, After: 2, Open: "ignored", Stub: "ignored"}}},
		rulePlugin{rules: []ExpiringRule{{Inline: true, After: 9, Hidden: true}, {Inline: true, After: -2}}},
	}
	got := p.ExpiringRules()
	if len(got) != 1 || got[0] != (ExpiringRule{Inline: true, After: 2}) {
		t.Errorf("got %+v, want the first inline rule alone", got)
	}
	if r, ok := InlineExpiringRule(got); !ok || r.After != 2 {
		t.Errorf("InlineExpiringRule = %+v, %v", r, ok)
	}
	if _, ok := InlineExpiringRule([]ExpiringRule{choicesRule}); ok {
		t.Error("no inline rule in that list")
	}
}
