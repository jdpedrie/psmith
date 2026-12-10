package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
)

// The tools that change a profile's long text, or one plugin setting, without
// the model writing the whole of it out again.
//
// A tool call's arguments are output tokens. `update_profile` with a
// 5,000-word system message is 6,500 tokens written as one JSON string: over
// a minute at the speed a model writes, and past the output limit on a
// conversation that hasn't raised it, where the call is cut off and nothing
// is saved. These tools keep the argument to the size of the change.

// profileTextPreviewOver is the length past which get_profile returns a text
// field as a preview. A reply holding three full prompts costs the model
// their length in context every time it looks a profile up.
const (
	profileTextPreviewOver = 2000
	profileTextPreviewLen  = 500
	editContextChars       = 120
)

var profileTextFields = []string{"system_message", "default_user_message", "compression_guide"}

func (s *Server) registerProfileTextTools() {
	fieldSchema := `"field":{"type":"string","enum":["system_message","default_user_message","compression_guide"],"description":"Which text to work on."}`
	s.register(
		"read_profile_text",
		"Read one of a profile's long text fields (system_message, default_user_message, compression_guide), whole or by line range. get_profile returns long text as a preview; this returns the exact text, which is what edit_profile_text matches against. Returns `set: false` when the profile doesn't set the field itself (it inherits it).",
		`{"type":"object","required":["id","field"],"properties":{`+
			`"id":{"type":"string","description":"Profile UUID."},`+fieldSchema+`,`+
			`"start_line":{"type":"integer","minimum":1,"description":"First line to return, counted from 1. Default 1."},`+
			`"line_count":{"type":"integer","minimum":1,"description":"How many lines to return. Default: through the end."}`+
			`},"additionalProperties":false}`,
		s.toolReadProfileText,
	)
	s.register(
		"edit_profile_text",
		"Change part of a profile's system_message, default_user_message or compression_guide by replacing one exact piece of text with another. PREFER THIS over update_profile for any change to existing text: you send only the piece that changes, not the whole prompt. `old_text` must match the stored text exactly (whitespace and line breaks included) and must match in exactly one place; include enough surrounding words to make it unique, or pass `replace_all: true` to change every match. To delete text, pass an empty `new_text`. Fails without changing anything when old_text isn't found or isn't unique, and when the profile inherits the field (set it with update_profile or append_profile_text first).",
		`{"type":"object","required":["id","field","old_text","new_text"],"properties":{`+
			`"id":{"type":"string","description":"Profile UUID."},`+fieldSchema+`,`+
			`"old_text":{"type":"string","description":"The exact text to replace."},`+
			`"new_text":{"type":"string","description":"What to put in its place. Empty deletes old_text."},`+
			`"replace_all":{"type":"boolean","description":"Replace every match. Default false: exactly one match is required."}`+
			`},"additionalProperties":false}`,
		s.toolEditProfileText,
	)
	s.register(
		"append_profile_text",
		"Add text to the end of a profile's system_message, default_user_message or compression_guide. Nothing is added between the old text and the new: start `text` with the line breaks you want. Use this to write a long prompt in several calls (create_profile or update_profile with the first part, then append the rest a section at a time) so no single call carries more than about 1,500 words. On a field the profile doesn't set yet, the appended text becomes the field, which stops it inheriting from the parent.",
		`{"type":"object","required":["id","field","text"],"properties":{`+
			`"id":{"type":"string","description":"Profile UUID."},`+fieldSchema+`,`+
			`"text":{"type":"string","description":"The text to add at the end."}`+
			`},"additionalProperties":false}`,
		s.toolAppendProfileText,
	)
	s.register(
		"set_profile_plugin_config_value",
		"Change one setting of one plugin already in a profile's pipeline, leaving the rest of that plugin's config, the other plugins and their order as they are. PREFER THIS over set_profile_plugins for a single change: that tool replaces the whole pipeline and needs every plugin's full config sent again. `field` is a name from the plugin's config_fields (see registered_plugins); `value` is the new value as plain JSON (a string, number, boolean, array or object). A null `value` removes the setting. When the plugin is in the pipeline more than once, pass the `ordinal` of the one to change (from get_profile_plugins).",
		`{"type":"object","required":["profile_id","plugin_name","field"],"properties":{`+
			`"profile_id":{"type":"string"},`+
			`"plugin_name":{"type":"string","description":"Machine name of a plugin in the profile's pipeline."},`+
			`"field":{"type":"string","description":"The config field to set."},`+
			`"value":{"description":"The new value, as JSON. Null removes the field."},`+
			`"ordinal":{"type":"integer","description":"Which instance, when the plugin appears more than once."}`+
			`},"additionalProperties":false}`,
		s.toolSetProfilePluginConfigValue,
	)
}

// profileText returns the profile and the named field's own value. set is
// false when the profile leaves the field to its parent.
func (s *Server) profileText(ctx context.Context, id, field string) (text string, set bool, problem string) {
	if id == "" {
		return "", false, "id is required"
	}
	if !validProfileTextField(field) {
		return "", false, "field must be one of " + strings.Join(profileTextFields, ", ")
	}
	resp, err := s.profilesSvc.GetProfile(ctx, connect.NewRequest(&psmithv1.GetProfileRequest{Id: id}))
	if err != nil {
		return "", false, err.Error()
	}
	p := resp.Msg.GetProfile()
	switch field {
	case "system_message":
		return p.GetSystemMessage(), p.SystemMessage != nil, ""
	case "default_user_message":
		return p.GetDefaultUserMessage(), p.DefaultUserMessage != nil, ""
	default:
		return p.GetCompressionGuide(), p.CompressionGuide != nil, ""
	}
}

func validProfileTextField(field string) bool {
	for _, f := range profileTextFields {
		if f == field {
			return true
		}
	}
	return false
}

// writeProfileText stores one text field through the same RPC update_profile
// uses, so ownership and validation are the profile service's.
func (s *Server) writeProfileText(ctx context.Context, id, field, text string) error {
	req := &psmithv1.UpdateProfileRequest{Id: id}
	switch field {
	case "system_message":
		req.SystemMessage = &text
	case "default_user_message":
		req.DefaultUserMessage = &text
	default:
		req.CompressionGuide = &text
	}
	_, err := s.profilesSvc.UpdateProfile(ctx, connect.NewRequest(req))
	return err
}

// --- read_profile_text ---------------------------------------------------

type readProfileTextArgs struct {
	ID        string `json:"id"`
	Field     string `json:"field"`
	StartLine int    `json:"start_line"`
	LineCount int    `json:"line_count"`
}

func (s *Server) toolReadProfileText(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var in readProfileTextArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return errorResult("invalid arguments: " + err.Error()), nil
	}
	text, set, problem := s.profileText(ctx, in.ID, in.Field)
	if problem != "" {
		return errorResult(problem), nil
	}
	if !set {
		return textResult(map[string]any{"field": in.Field, "set": false, "text": "", "chars": 0, "total_lines": 0}), nil
	}
	lines := strings.Split(text, "\n")
	start := in.StartLine
	if start < 1 {
		start = 1
	}
	end := len(lines)
	if in.LineCount > 0 && start-1+in.LineCount < end {
		end = start - 1 + in.LineCount
	}
	out := map[string]any{"field": in.Field, "set": true, "chars": len(text), "total_lines": len(lines), "start_line": start}
	if start > len(lines) {
		out["text"] = ""
		out["end_line"] = len(lines)
		return textResult(out), nil
	}
	out["text"] = strings.Join(lines[start-1:end], "\n")
	out["end_line"] = end
	return textResult(out), nil
}

// --- edit_profile_text ---------------------------------------------------

type editProfileTextArgs struct {
	ID         string  `json:"id"`
	Field      string  `json:"field"`
	OldText    string  `json:"old_text"`
	NewText    *string `json:"new_text"`
	ReplaceAll bool    `json:"replace_all"`
}

func (s *Server) toolEditProfileText(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var in editProfileTextArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return errorResult("invalid arguments: " + err.Error()), nil
	}
	text, set, problem := s.profileText(ctx, in.ID, in.Field)
	if problem != "" {
		return errorResult(problem), nil
	}
	if in.OldText == "" {
		return errorResult("old_text is required"), nil
	}
	if in.NewText == nil {
		return errorResult("new_text is required (pass an empty string to delete old_text)"), nil
	}
	if in.OldText == *in.NewText {
		return errorResult("old_text and new_text are the same; nothing to change"), nil
	}
	if !set {
		return errorResult(fmt.Sprintf("this profile inherits %s from its parent, so there is no text of its own to edit. Set it with update_profile or append_profile_text first", in.Field)), nil
	}
	n := strings.Count(text, in.OldText)
	switch {
	case n == 0:
		return errorResult("old_text was not found. It must match the stored text exactly, whitespace and line breaks included; read_profile_text returns the exact text"), nil
	case n > 1 && !in.ReplaceAll:
		return errorResult(fmt.Sprintf("old_text matches %d places. Include more of the surrounding text so it matches exactly one, or pass replace_all: true", n)), nil
	}
	at := strings.Index(text, in.OldText)
	updated := strings.ReplaceAll(text, in.OldText, *in.NewText)
	if err := s.writeProfileText(ctx, in.ID, in.Field, updated); err != nil {
		return errorResult(err.Error()), nil
	}
	return textResult(map[string]any{
		"field":        in.Field,
		"replacements": n,
		"chars":        len(updated),
		"context":      around(updated, at, len(*in.NewText)),
	}), nil
}

// around returns the text from a little before `at` to a little after the
// `length` characters there, cut on rune boundaries: enough to see an edit
// landed where it was meant to, without sending the whole field back.
func around(text string, at, length int) string {
	from := at - editContextChars
	if from < 0 {
		from = 0
	}
	to := at + length + editContextChars
	if to > len(text) {
		to = len(text)
	}
	for from > 0 && !isRuneStart(text[from]) {
		from--
	}
	for to < len(text) && !isRuneStart(text[to]) {
		to++
	}
	out := text[from:to]
	if from > 0 {
		out = "…" + out
	}
	if to < len(text) {
		out += "…"
	}
	return out
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// --- append_profile_text -------------------------------------------------

type appendProfileTextArgs struct {
	ID    string `json:"id"`
	Field string `json:"field"`
	Text  string `json:"text"`
}

func (s *Server) toolAppendProfileText(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var in appendProfileTextArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return errorResult("invalid arguments: " + err.Error()), nil
	}
	text, _, problem := s.profileText(ctx, in.ID, in.Field)
	if problem != "" {
		return errorResult(problem), nil
	}
	if in.Text == "" {
		return errorResult("text is required"), nil
	}
	updated := text + in.Text
	if err := s.writeProfileText(ctx, in.ID, in.Field, updated); err != nil {
		return errorResult(err.Error()), nil
	}
	return textResult(map[string]any{
		"field":   in.Field,
		"chars":   len(updated),
		"context": around(updated, len(text), len(in.Text)),
	}), nil
}

// --- set_profile_plugin_config_value -------------------------------------

type setProfilePluginConfigValueArgs struct {
	ProfileID  string          `json:"profile_id"`
	PluginName string          `json:"plugin_name"`
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	Ordinal    *int32          `json:"ordinal"`
}

func (s *Server) toolSetProfilePluginConfigValue(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var in setProfilePluginConfigValueArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return errorResult("invalid arguments: " + err.Error()), nil
	}
	switch {
	case in.ProfileID == "":
		return errorResult("profile_id is required"), nil
	case in.PluginName == "":
		return errorResult("plugin_name is required"), nil
	case in.Field == "":
		return errorResult("field is required"), nil
	}
	current, err := s.profilesSvc.GetProfilePlugins(ctx, connect.NewRequest(&psmithv1.GetProfilePluginsRequest{ProfileId: in.ProfileID}))
	if err != nil {
		return errorResult(err.Error()), nil
	}
	plugins := current.Msg.GetPlugins()
	target := -1
	matches := 0
	for i, p := range plugins {
		if p.GetPluginName() != in.PluginName {
			continue
		}
		matches++
		if in.Ordinal == nil || p.GetOrdinal() == *in.Ordinal {
			target = i
			if in.Ordinal != nil {
				matches = 1
				break
			}
		}
	}
	switch {
	case matches == 0 || target < 0:
		return errorResult(fmt.Sprintf("%s is not in this profile's pipeline (get_profile_plugins lists what is; set_profile_plugins adds one)", in.PluginName)), nil
	case matches > 1:
		return errorResult(fmt.Sprintf("%s appears %d times in this profile's pipeline. Pass the ordinal of the one to change", in.PluginName, matches)), nil
	}

	cfg := map[string]json.RawMessage{}
	if raw := plugins[target].GetConfig(); len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return errorResult(fmt.Sprintf("%s's stored config is not a JSON object, so one field of it can't be set. Replace it with set_profile_plugins", in.PluginName)), nil
		}
	}
	if len(in.Value) == 0 || string(in.Value) == "null" {
		delete(cfg, in.Field)
	} else {
		cfg[in.Field] = in.Value
	}
	updated, err := json.Marshal(cfg)
	if err != nil {
		return errorResult("encode config: " + err.Error()), nil
	}
	next := make([]*psmithv1.ProfilePlugin, 0, len(plugins))
	for i, p := range plugins {
		c := p.GetConfig()
		if i == target {
			c = updated
		}
		next = append(next, &psmithv1.ProfilePlugin{PluginName: p.GetPluginName(), Config: c})
	}
	resp, err := s.profilesSvc.SetProfilePlugins(ctx, connect.NewRequest(&psmithv1.SetProfilePluginsRequest{
		ProfileId: in.ProfileID,
		Plugins:   next,
	}))
	if err != nil {
		return errorResult(err.Error()), nil
	}
	for _, p := range resp.Msg.GetPlugins() {
		if p.GetOrdinal() == plugins[target].GetOrdinal() && p.GetPluginName() == in.PluginName {
			return textResult(map[string]any{"plugin": profilePluginDetail(p)}), nil
		}
	}
	return textResult(map[string]any{"plugin_name": in.PluginName, "field": in.Field}), nil
}

// previewProfileText replaces long text fields in a profile's detail with a
// preview and marks them, unless the caller asked for everything.
func previewProfileText(detail map[string]any) {
	for _, field := range profileTextFields {
		text, ok := detail[field].(string)
		if !ok || len(text) <= profileTextPreviewOver {
			continue
		}
		cut := profileTextPreviewLen
		for cut < len(text) && !isRuneStart(text[cut]) {
			cut++
		}
		detail[field] = text[:cut] + "…"
		detail[field+"_truncated"] = true
		detail[field+"_chars"] = len(text)
	}
}
