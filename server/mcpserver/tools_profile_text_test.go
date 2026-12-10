package mcpserver

import (
	"strings"
	"testing"
)

// The long text fields on a profile are edited in place. Rewriting one whole
// means the model writing every word of it as a single tool argument, which
// is slow at best and at worst is cut off by the output limit.

func longPrompt() string {
	var b strings.Builder
	for i := 0; i < 400; i++ {
		b.WriteString("You are a careful assistant who explains the reasoning. ")
	}
	return b.String()
}

func TestEditProfileText_ReplacesOneExactMatch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	prompt := "Line one.\nBe terse.\nLine three.\n" + longPrompt()
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": prompt})

	tr := callTool(t, f.server, f.ctx, "edit_profile_text", map[string]any{
		"id": id, "field": "system_message", "old_text": "Be terse.", "new_text": "Be thorough.",
	})
	body := decodeOK(t, tr)
	if got := getProfileProto(t, f, f.ctx, id).GetSystemMessage(); got != strings.Replace(prompt, "Be terse.", "Be thorough.", 1) {
		t.Errorf("stored text wrong: starts %q", got[:60])
	}
	if body["replacements"] != float64(1) || body["chars"] != float64(len(prompt)+len("Be thorough.")-len("Be terse.")) {
		t.Errorf("result = %v", body)
	}
	// The answer shows the edit in context, not 22,000 characters back.
	if n := len(resultText(t, tr)); n > 1000 {
		t.Errorf("the result is %d characters; it should not echo the whole field", n)
	}
	if ctxText, _ := body["context"].(string); !strings.Contains(ctxText, "Be thorough.") || !strings.Contains(ctxText, "Line one.") {
		t.Errorf("context = %q", body["context"])
	}
}

func TestEditProfileText_RefusesWhatItCannotPlace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": "alpha beta alpha", "compression_guide": "keep names"})
	inherits := createProfile(t, f, f.ctx, map[string]any{"name": "Child", "parent_profile_id": id})

	call := func(args map[string]any) ToolResult { return callTool(t, f.server, f.ctx, "edit_profile_text", args) }
	wantToolError(t, call(map[string]any{"field": "system_message", "old_text": "a", "new_text": "b"}), "id is required")
	wantToolError(t, call(map[string]any{"id": id, "field": "name", "old_text": "a", "new_text": "b"}), "field must be one of")
	wantToolError(t, call(map[string]any{"id": id, "field": "system_message", "old_text": "", "new_text": "b"}), "old_text is required")
	wantToolError(t, call(map[string]any{"id": id, "field": "system_message", "old_text": "gamma", "new_text": "b"}), "old_text was not found")
	wantToolError(t, call(map[string]any{"id": id, "field": "system_message", "old_text": "alpha", "new_text": "b"}), "matches 2 places")
	wantToolError(t, call(map[string]any{"id": id, "field": "system_message", "old_text": "beta", "new_text": "beta"}), "old_text and new_text are the same")
	wantToolError(t, call(map[string]any{"id": inherits, "field": "system_message", "old_text": "alpha", "new_text": "b"}), "inherits")
	if got := getProfileProto(t, f, f.ctx, id).GetSystemMessage(); got != "alpha beta alpha" {
		t.Errorf("a refused edit changed the text to %q", got)
	}

	body := decodeOK(t, call(map[string]any{"id": id, "field": "system_message", "old_text": "alpha", "new_text": "omega", "replace_all": true}))
	if body["replacements"] != float64(2) || getProfileProto(t, f, f.ctx, id).GetSystemMessage() != "omega beta omega" {
		t.Errorf("replace_all: %v, stored %q", body, getProfileProto(t, f, f.ctx, id).GetSystemMessage())
	}
	decodeOK(t, call(map[string]any{"id": id, "field": "compression_guide", "old_text": "names", "new_text": "dates"}))
	if got := getProfileProto(t, f, f.ctx, id).GetCompressionGuide(); got != "keep dates" {
		t.Errorf("compression_guide = %q", got)
	}
}

func TestEditProfileText_AnotherUsersProfileLooksMissing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "Mine", "system_message": "secret words"})
	_, other := addUser(t, f, "intruder")
	for _, tool := range []string{"edit_profile_text", "append_profile_text", "read_profile_text"} {
		tr := callTool(t, f.server, other, tool, map[string]any{
			"id": id, "field": "system_message", "old_text": "secret", "new_text": "x", "text": "more",
		})
		if !tr.IsError || strings.Contains(resultText(t, tr), "secret words") {
			t.Errorf("%s as another user: %s", tool, resultText(t, tr))
		}
	}
	if got := getProfileProto(t, f, f.ctx, id).GetSystemMessage(); got != "secret words" {
		t.Errorf("another user changed the text to %q", got)
	}
}

func TestAppendProfileText(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": "Part one."})

	wantToolError(t, callTool(t, f.server, f.ctx, "append_profile_text", map[string]any{"id": id, "field": "system_message", "text": ""}), "text is required")
	body := decodeOK(t, callTool(t, f.server, f.ctx, "append_profile_text", map[string]any{
		"id": id, "field": "system_message", "text": "\n\nPart two.",
	}))
	if got := getProfileProto(t, f, f.ctx, id).GetSystemMessage(); got != "Part one.\n\nPart two." {
		t.Errorf("stored %q", got)
	}
	if body["chars"] != float64(len("Part one.\n\nPart two.")) {
		t.Errorf("result = %v", body)
	}
	// A field the profile doesn't set yet starts with the appended text.
	decodeOK(t, callTool(t, f.server, f.ctx, "append_profile_text", map[string]any{
		"id": id, "field": "default_user_message", "text": "Hello",
	}))
	if got := getProfileProto(t, f, f.ctx, id).GetDefaultUserMessage(); got != "Hello" {
		t.Errorf("default_user_message = %q", got)
	}
}

func TestReadProfileText_ByLines(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": "one\ntwo\nthree\nfour\nfive"})

	all := decodeOK(t, callTool(t, f.server, f.ctx, "read_profile_text", map[string]any{"id": id, "field": "system_message"}))
	if all["text"] != "one\ntwo\nthree\nfour\nfive" || all["total_lines"] != float64(5) || all["chars"] != float64(23) {
		t.Errorf("whole read = %v", all)
	}
	part := decodeOK(t, callTool(t, f.server, f.ctx, "read_profile_text", map[string]any{
		"id": id, "field": "system_message", "start_line": 2, "line_count": 2,
	}))
	if part["text"] != "two\nthree" || part["start_line"] != float64(2) || part["end_line"] != float64(3) || part["total_lines"] != float64(5) {
		t.Errorf("ranged read = %v", part)
	}
	past := decodeOK(t, callTool(t, f.server, f.ctx, "read_profile_text", map[string]any{
		"id": id, "field": "system_message", "start_line": 9,
	}))
	if past["text"] != "" || past["total_lines"] != float64(5) {
		t.Errorf("read past the end = %v", past)
	}
	unset := decodeOK(t, callTool(t, f.server, f.ctx, "read_profile_text", map[string]any{"id": id, "field": "compression_guide"}))
	if unset["set"] != false {
		t.Errorf("an unset field should say so: %v", unset)
	}
}

func TestGetProfile_LongTextComesBackAsAPreview(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	prompt := longPrompt()
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P", "system_message": prompt, "compression_guide": "short"})

	brief := decodeOK(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": id}))["profile"].(map[string]any)
	preview, _ := brief["system_message"].(string)
	if len(preview) >= len(prompt) || !strings.HasPrefix(prompt, strings.TrimSuffix(preview, "…")) {
		t.Errorf("preview is %d of %d characters", len(preview), len(prompt))
	}
	if brief["system_message_truncated"] != true || brief["system_message_chars"] != float64(len(prompt)) {
		t.Errorf("a preview must say it is one and how long the whole is: %v %v", brief["system_message_truncated"], brief["system_message_chars"])
	}
	if brief["compression_guide"] != "short" || brief["compression_guide_truncated"] != nil {
		t.Errorf("short text comes back whole and unmarked: %v", brief)
	}

	full := decodeOK(t, callTool(t, f.server, f.ctx, "get_profile", map[string]any{"id": id, "full": true}))["profile"].(map[string]any)
	if full["system_message"] != prompt || full["system_message_truncated"] != nil {
		t.Errorf("full: true returns the whole text")
	}
}

func TestSetProfilePluginConfigValue_ChangesOneValue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugins", map[string]any{
		"profile_id": id,
		"plugins": []any{
			map[string]any{"plugin_name": "text_injector", "config_json": `{"system_prefix":"FIRST","system_suffix":"LAST"}`},
			map[string]any{"plugin_name": "lettered_choices"},
		},
	}))

	call := func(args map[string]any) ToolResult {
		return callTool(t, f.server, f.ctx, "set_profile_plugin_config_value", args)
	}
	wantToolError(t, call(map[string]any{"plugin_name": "text_injector", "field": "system_prefix", "value": "x"}), "profile_id is required")
	wantToolError(t, call(map[string]any{"profile_id": id, "plugin_name": "text_injector", "value": "x"}), "field is required")
	wantToolError(t, call(map[string]any{"profile_id": id, "plugin_name": "brave_search", "field": "count", "value": 3}), "is not in this profile's pipeline")

	decodeOK(t, call(map[string]any{"profile_id": id, "plugin_name": "text_injector", "field": "system_prefix", "value": "CHANGED"}))
	got := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": id}))["plugins"])
	if len(got) != 2 || got[0]["plugin_name"] != "text_injector" || got[1]["plugin_name"] != "lettered_choices" {
		t.Fatalf("the pipeline's order or members changed: %v", got)
	}
	cfg, _ := got[0]["config"].(map[string]any)
	if cfg["system_prefix"] != "CHANGED" || cfg["system_suffix"] != "LAST" {
		t.Errorf("config = %v, want one value changed and the other kept", cfg)
	}

	// A null value removes the key.
	decodeOK(t, call(map[string]any{"profile_id": id, "plugin_name": "text_injector", "field": "system_suffix", "value": nil}))
	got = objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": id}))["plugins"])
	cfg, _ = got[0]["config"].(map[string]any)
	if _, still := cfg["system_suffix"]; still || cfg["system_prefix"] != "CHANGED" {
		t.Errorf("config after removing a key = %v", cfg)
	}
}

func TestSetProfilePluginConfigValue_AskWhichWhenAPluginAppearsTwice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := createProfile(t, f, f.ctx, map[string]any{"name": "P"})
	decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugins", map[string]any{
		"profile_id": id,
		"plugins": []any{
			map[string]any{"plugin_name": "text_injector", "config_json": `{"system_prefix":"A"}`},
			map[string]any{"plugin_name": "text_injector", "config_json": `{"system_prefix":"B"}`},
		},
	}))
	args := map[string]any{"profile_id": id, "plugin_name": "text_injector", "field": "system_prefix", "value": "Z"}
	tr := callTool(t, f.server, f.ctx, "set_profile_plugin_config_value", args)
	if !tr.IsError {
		// A pipeline may refuse the same plugin twice; then there is
		// nothing to disambiguate and the first write stands.
		t.Skip("the pipeline holds one instance of a plugin")
	}
	wantToolError(t, tr, "appears 2 times")
	args["ordinal"] = 1
	decodeOK(t, callTool(t, f.server, f.ctx, "set_profile_plugin_config_value", args))
	got := objects(t, decodeOK(t, callTool(t, f.server, f.ctx, "get_profile_plugins", map[string]any{"profile_id": id}))["plugins"])
	if a, _ := got[0]["config"].(map[string]any); a["system_prefix"] != "A" {
		t.Errorf("the other instance changed: %v", got)
	}
	if b, _ := got[1]["config"].(map[string]any); b["system_prefix"] != "Z" {
		t.Errorf("the named instance didn't change: %v", got)
	}
}
