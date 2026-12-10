package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
)

func TestCovGaugeAndTranscriptHelpers(t *testing.T) {
	t.Parallel()
	h := New(Deps{})
	g := h.gauge(context.Background(), &psmithv1.Context{LastMessageTotalTokens: 190000}, 200000)
	if g.State != "over" || g.Percent != 95 || g.Label != "190k" || g.Window != 200000 {
		t.Errorf("near-full gauge = %+v", g)
	}
	g = h.gauge(context.Background(), &psmithv1.Context{}, 0)
	if g.State != "" || g.Percent != 0 || g.Label != "0" {
		t.Errorf("empty gauge with no window = %+v", g)
	}
	rows := []ctxRowVM{{ID: "a"}, {ID: "b"}}
	if ordinalOf(rows, "a") != "1" || ordinalOf(rows, "missing") != "2" {
		t.Errorf("ordinalOf = %s, %s", ordinalOf(rows, "a"), ordinalOf(rows, "missing"))
	}
	if got := dropNote(pickerModelVM{DisplayName: "Opus", Caps: capsVM{Vision: true}}); got != "Opus takes images and PDFs." {
		t.Errorf("dropNote for a vision model = %q", got)
	}
	if got := dropNote(pickerModelVM{}); got != "This model takes files as documents, not images." {
		t.Errorf("dropNote with no model = %q", got)
	}
	tree := map[string][]string{"u": {"a1", "a2"}, "a2": {"u2"}}
	if newestLeaf(tree, "u") != "u2" || newestLeaf(tree, "a1") != "a1" {
		t.Errorf("newestLeaf = %s, %s", newestLeaf(tree, "u"), newestLeaf(tree, "a1"))
	}
	// A cycle can't hang the walk.
	if got := newestLeaf(map[string][]string{"a": {"b"}, "b": {"a"}}, "a"); got != "a" && got != "b" {
		t.Errorf("newestLeaf on a cycle = %q", got)
	}

	msgs := []*psmithv1.Message{
		{Role: psmithv1.MessageRole_MESSAGE_ROLE_USER},
		{Role: psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT, ProviderId: ptr("p"), ModelId: ptr("opus")},
		{Role: psmithv1.MessageRole_MESSAGE_ROLE_USER},
		{Role: psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT, ProviderId: ptr("p"), ModelId: ptr("sonnet"),
			Usage: &psmithv1.MessageUsage{InputTokens: ptr(int32(100)), CacheReadTokens: ptr(int32(300))}},
	}
	turns, cache, changes := turnStats(msgs)
	if turns != 2 || changes != 1 || cache != "75% hit" {
		t.Errorf("turnStats = %d turns, %q, %d changes", turns, cache, changes)
	}
	if _, cache, _ := turnStats(nil); cache != "None yet" {
		t.Errorf("cache line with no replies = %q", cache)
	}

	long := strings.Repeat("é", 60)
	in, _ := json.Marshal(map[string]any{"a_number": 3, "query": long})
	if got := toolSummary(in); got != strings.Repeat("é", 48)+"…" {
		t.Errorf("long summary = %q", got)
	}
	if toolSummary([]byte("not json")) != "" || toolSummary([]byte(`{"n":1}`)) != "" {
		t.Error("a summary came from input with no string in it")
	}
	if commas(-1234) != "-1234" || commas(1234567) != "1,234,567" {
		t.Errorf("commas = %q %q", commas(-1234), commas(1234567))
	}
	if dollars4(nil) != "—" {
		t.Errorf("dollars4(nil) = %q", dollars4(nil))
	}

	withUsage := msgItem{Usage: &usageVM{ModelName: "Claude Opus 4.7", Provider: "Anthropic"}, ModelLabel: "ignored · ignored", When: "10:42", Took: "8.6s"}
	if turnModel(withUsage) != "Claude Opus 4.7" || turnMeta(withUsage) != " · Anthropic · 10:42 · 8.6s" {
		t.Errorf("turn head from usage = %q%q", turnModel(withUsage), turnMeta(withUsage))
	}
	fromLabel := msgItem{ModelLabel: "Claude Fake · test", When: "10:42"}
	if turnModel(fromLabel) != "Claude Fake" || turnMeta(fromLabel) != " · test · 10:42" {
		t.Errorf("turn head from the label = %q%q", turnModel(fromLabel), turnMeta(fromLabel))
	}
	if turnModel(msgItem{}) != "Reply" || turnMeta(msgItem{When: "10:42"}) != " · 10:42" {
		t.Errorf("turn head with no model = %q%q", turnModel(msgItem{}), turnMeta(msgItem{When: "10:42"}))
	}

	b := harnessVMFrom(&psmithv1.HarnessBinding{ProviderId: "p", ProviderLabel: "Codex", DriverType: "codex", SystemPromptFrozen: true})
	if b == nil || b.ProviderLabel != "Codex" || !b.FrozenPrompt || !b.NoAttachments {
		t.Errorf("harness binding = %+v", b)
	}
	now := time.Date(2026, time.March, 10, 15, 0, 0, 0, time.UTC)
	for days, want := range map[int]string{0: "Today", 1: "Yesterday", 5: "Previous 7 days", 20: "Previous 30 days", 90: "Older"} {
		if got := dateGroup(now, now.AddDate(0, 0, -days)); got != want {
			t.Errorf("dateGroup %d days back = %q, want %q", days, got, want)
		}
	}
}

func TestCovFragments(t *testing.T) {
	t.Parallel()
	for _, component := range []string{"text", "card_list", "key_value", "choice_list", "image", "error"} {
		f := fragmentOf(component, []byte(`"props that are not an object"`))
		if f.Kind != "json" || !strings.Contains(f.HTML, "props that are not an object") {
			t.Errorf("%s with malformed props = %+v, want the raw JSON", component, f)
		}
	}
	f := fragmentOf("card_list", []byte(`{"items":[{"title":"Docs","action":"external:https://example.test/docs"},{"title":"Bad","action":"external:javascript:alert(1)"}]}`))
	if len(f.Cards) != 2 || f.Cards[0].URL != "https://example.test/docs" || f.Cards[0].Host != "example.test" || f.Cards[0].Action != "" {
		t.Errorf("external card = %+v", f.Cards)
	}
	if f.Cards[1].URL != "" {
		t.Errorf("a javascript: link survived: %+v", f.Cards[1])
	}
}

func TestCovUsageWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 10, 15, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		rng, from, to, label string
		since, until         string
	}{
		{"custom", "2026-03-01", "", "Since March 1, 2026", "2026-03-01", ""},
		{"custom", "", "2026-03-05", "Through March 5, 2026", "", "2026-03-06"},
		{"custom", "nope", "nope", "All time", "", ""},
		{"custom", "2026-03-05", "2026-03-05", "March 5, 2026", "2026-03-05", "2026-03-06"},
		{"custom", "2026-03-09", "2026-02-27", "February 27 to March 9, 2026", "2026-02-27", "2026-03-10"},
		{"custom", "2025-12-30", "2026-01-02", "December 30, 2025 to January 2, 2026", "2025-12-30", "2026-01-03"},
		{"30d", "", "", "February 9 to March 10, 2026", "2026-02-09", ""},
		{"month", "", "", "March 1 to 10, 2026", "2026-03-01", ""},
	} {
		since, until, label := usageWindow(now, c.rng, c.from, c.to)
		day := func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.Format("2006-01-02")
		}
		if label != c.label || day(since) != c.since || day(until) != c.until {
			t.Errorf("usageWindow(%s, %q, %q) = %s..%s %q, want %s..%s %q", c.rng, c.from, c.to, day(since), day(until), label, c.since, c.until, c.label)
		}
	}
	if saCommas("1234567.50") != "1,234,567.50" || saCommas("n/a") != "n/a" {
		t.Errorf("saCommas = %q %q", saCommas("1234567.50"), saCommas("n/a"))
	}
}

func TestCovPickerHelpers(t *testing.T) {
	t.Parallel()
	all := capsVM{Thinking: true, Vision: true, ToolUse: true, PromptCaching: true}
	if got := strings.Join(missingCaps(&psmithv1.ModelCapabilities{Vision: true}, all), ","); got != "thinking,tool use,prompt caching" {
		t.Errorf("missingCaps = %q", got)
	}
	if got := missingCaps(&psmithv1.ModelCapabilities{Thinking: true, Vision: true, ToolUse: true, PromptCaching: true}, all); got != nil {
		t.Errorf("a model with everything is missing %v", got)
	}
	data := pickerData{ConvID: "c", Groups: []providerGroupVM{{Label: "Anthropic", Models: []pickerModelVM{
		{Value: "p|opus", DisplayName: "Opus", ModelID: "opus", Favorite: true}, {Value: "p|haiku", DisplayName: "Haiku", ModelID: "haiku"},
	}}}}
	vm := buildPicker(data, "", all, "Demo")
	if vm.Foot != "Applies from the next message. Demo needs tool use and vision and thinking and prompt caching, so models without it are off." {
		t.Errorf("foot = %q", vm.Foot)
	}
	if len(vm.Favorites) != 1 || vm.Favorites[0].Value != "p|opus" {
		t.Errorf("favorites = %+v", vm.Favorites)
	}
	if vm := buildPicker(data, " HAI ", capsVM{}, "Demo"); len(vm.Groups) != 1 || len(vm.Groups[0].Models) != 1 || vm.Groups[0].Models[0].ModelID != "haiku" || vm.Foot != "Applies from the next message." {
		t.Errorf("filtered picker = %+v, foot %q", vm.Groups, vm.Foot)
	}
	if vm := buildPicker(data, "nothing matches", capsVM{}, "Demo"); len(vm.Groups) != 0 {
		t.Errorf("a query with no match kept groups: %+v", vm.Groups)
	}
	for n, want := range map[int32]string{999: "999", 200000: "200k", 1000000: "1M", 1500000: "1.5M"} {
		if got := abbrevTokens(n); got != want {
			t.Errorf("abbrevTokens(%d) = %q, want %q", n, got, want)
		}
	}
	if effortLabel(psmithv1.ThinkingEffort_THINKING_EFFORT_XHIGH) != "Extra high" || effortLabel(psmithv1.ThinkingEffort_THINKING_EFFORT_UNSPECIFIED) != "" {
		t.Error("effortLabel is wrong")
	}
}

func covListType() *psmithv1.PluginType {
	return &psmithv1.PluginType{Name: "demo", DisplayName: "Demo", ConfigFields: []*psmithv1.ConfigField{
		{Name: "api_key", Type: psmithv1.ConfigField_TEXT},
		{Name: "password", Type: psmithv1.ConfigField_TEXT, Secret: true},
		{Name: "judge", Type: psmithv1.ConfigField_MODEL_PICKER},
		{Name: "limit", Type: psmithv1.ConfigField_NUMBER},
		{Name: "shared", Type: psmithv1.ConfigField_TEXT, Global: true},
		{Name: "voices", Display: "Voices", Type: psmithv1.ConfigField_LIST, ItemFields: []*psmithv1.ConfigField{
			{Name: "id", Type: psmithv1.ConfigField_AUTO_ID},
			{Name: "name", Type: psmithv1.ConfigField_TEXT},
			{Name: "loud", Type: psmithv1.ConfigField_BOOLEAN},
			{Name: "weight", Type: psmithv1.ConfigField_NUMBER},
			{Name: "model", Type: psmithv1.ConfigField_MODEL_PICKER},
			{Name: "profile", Type: psmithv1.ConfigField_PROFILE_PICKER},
		}},
		{Name: "other", Type: psmithv1.ConfigField_LIST, ItemFields: []*psmithv1.ConfigField{{Name: "name", Type: psmithv1.ConfigField_TEXT}}},
	}}
}

func TestCovPluginFormModelAndSecretFields(t *testing.T) {
	t.Parallel()
	typ := covListType()
	models := []modelVM{{Value: "p|opus", Label: "Opus (Anthropic)"}}
	fields := map[string]configFieldVM{}
	for _, f := range configFieldVMs(typ, []byte(`{"judge":{"provider_id":"p","model_id":"opus"},"limit":4}`), models, false) {
		fields[f.Name] = f
	}
	if j := fields["judge"]; j.Type != "model" || j.Value != "p|opus" || len(j.Options) != 2 || j.Options[0].Label != "(none)" || j.Options[1].Label != "Opus (Anthropic)" {
		t.Errorf("model field = %+v", j)
	}
	if !fields["api_key"].Secret || !fields["password"].Secret || fields["limit"].Secret {
		t.Errorf("secret flags: api_key %v password %v limit %v", fields["api_key"].Secret, fields["password"].Secret, fields["limit"].Secret)
	}
	if _, ok := fields["shared"]; ok {
		t.Error("a global field is in the per-instance form")
	}
	if modelRefValue(json.RawMessage(`{"provider_id":"p"}`), true) != "" || modelRefValue(nil, false) != "" {
		t.Error("an incomplete model reference produced a value")
	}
	if displayName(nil) != "" || displayName(typ) != "Demo" {
		t.Error("displayName is wrong")
	}

	post := map[string]string{"judge": "p|sonnet", "limit": "seven", "api_key": "k"}
	out, err := assemblePluginConfig(typ, []byte(`{"limit":4,"shared":"stays","unknown":true}`), func(f string) string { return post[f] })
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	_ = json.Unmarshal(out, &got)
	if string(got["judge"]) != `{"model_id":"sonnet","provider_id":"p"}` || string(got["shared"]) != `"stays"` || string(got["unknown"]) != "true" {
		t.Errorf("assembled = %s", out)
	}
	if _, kept := got["limit"]; kept {
		t.Errorf("a number that doesn't parse was kept: %s", out)
	}
	post = map[string]string{"judge": "no-separator"}
	out, _ = assemblePluginConfig(typ, []byte(`{"judge":{"provider_id":"p","model_id":"opus"}}`), func(f string) string { return post[f] })
	if strings.Contains(string(out), "judge") {
		t.Errorf("a model value that doesn't parse was kept: %s", out)
	}
	if out, err := assemblePluginConfig(nil, []byte(`{"a":1}`), nil); err != nil || string(out) != `{"a":1}` {
		t.Errorf("with no type the config should pass through: %s %v", out, err)
	}
}

func TestCovListFieldRows(t *testing.T) {
	t.Parallel()
	typ := covListType()
	current := []byte(`{"voices":[{"id":"v1","name":"Skeptic","extra":"kept"}],"other":[{"name":"untouched"}]}`)
	form := url.Values{
		"lst_voices_n":         {"4"},
		"lst_voices_0_id":      {"v1"},
		"lst_voices_0_name":    {"Skeptic, renamed"},
		"lst_voices_0_loud":    {"true"},
		"lst_voices_0_weight":  {"1.5"},
		"lst_voices_0_model":   {"p|opus"},
		"lst_voices_0_profile": {"prof-1"},
		"lst_voices_1_name":    {"New voice"},
		"lst_voices_1_weight":  {"heavy"},
		"lst_voices_1_model":   {"no-separator"},
		"lst_voices_2_id":      {"v3"},
		"lst_voices_3_id":      {"v4"},
		"lst_voices_3_name":    {"Dropped"},
	}
	out, err := applyListFields(typ, current, current, form, "voices.3")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Voices []map[string]json.RawMessage `json:"voices"`
		Other  []map[string]string          `json:"other"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	// Row 2 had nothing typed and row 3 was deleted.
	if len(cfg.Voices) != 2 {
		t.Fatalf("rows = %s", out)
	}
	first := cfg.Voices[0]
	if string(first["id"]) != `"v1"` || string(first["name"]) != `"Skeptic, renamed"` || string(first["loud"]) != "true" || string(first["weight"]) != "1.5" ||
		string(first["model"]) != `{"model_id":"opus","provider_id":"p"}` || string(first["profile"]) != `"prof-1"` || string(first["extra"]) != `"kept"` {
		t.Errorf("first row = %v", first)
	}
	second := cfg.Voices[1]
	if string(second["name"]) != `"New voice"` || string(second["loud"]) != "false" || len(second["id"]) < 10 {
		t.Errorf("second row = %v", second)
	}
	if _, ok := second["weight"]; ok {
		t.Error("a weight that isn't a number was stored")
	}
	if _, ok := second["model"]; ok {
		t.Error("a model that doesn't parse was stored")
	}
	// The form didn't draw "other", so it stays as stored.
	if len(cfg.Other) != 1 || cfg.Other[0]["name"] != "untouched" {
		t.Errorf("a list the form didn't draw changed: %s", out)
	}

	if _, err := pasteListRows(typ, out, "limit", `[]`); err == nil || err.Error() != "That setting isn't a list." {
		t.Errorf("paste into a field that isn't a list = %v", err)
	}
	pasted, err := pasteListRows(typ, out, "voices", `{"voices":[{"name":"Pasted"}]}`)
	if err != nil || !strings.Contains(string(pasted), "Pasted") || strings.Contains(string(pasted), "Skeptic") {
		t.Errorf("paste of a wrapped list = %s (%v)", pasted, err)
	}
	if _, err := pasteListRows(typ, out, "voices", `{"something_else":[]}`); err == nil {
		t.Error("an object without the list was accepted")
	}

	profiles := []configOptVM{{Value: "prof-1", Label: "Demo"}}
	row := listRow(typ.ConfigFields[5], 2, cfg.Voices[0]["name"], nil, profiles, true)
	if row.IDField != "id" || len(row.ID) < 10 || row.Title != "Untitled" {
		t.Errorf("row from a value that isn't an object = %+v", row)
	}
	raw, _ := json.Marshal(cfg.Voices[0])
	row = listRow(typ.ConfigFields[5], 0, raw, nil, profiles, false)
	if row.ID != "v1" || row.Title != "Skeptic, renamed" {
		t.Errorf("row = id %q title %q", row.ID, row.Title)
	}
	var prof configFieldVM
	for _, f := range row.Fields {
		if f.Name == "lst_voices_0_profile" {
			prof = f
		}
	}
	if prof.Type != "select" || len(prof.Options) != 1 || prof.Options[0].Label != "Demo" {
		t.Errorf("profile choice = %+v", prof)
	}
	if got := New(Deps{}).profileOptions(context.Background()); len(got) != 0 {
		t.Errorf("profile options with no profile service = %v", got)
	}
}

func TestCovCallSettingsForm(t *testing.T) {
	t.Parallel()
	ttl := psmithv1.CacheTTL_CACHE_TTL_5M
	for kind, rf := range map[string]*psmithv1.ResponseFormat{
		"text":        {Kind: &psmithv1.ResponseFormat_Text{Text: true}},
		"json_object": {Kind: &psmithv1.ResponseFormat_JsonObject{JsonObject: true}},
	} {
		f := csFromProto(&psmithv1.CallSettings{
			Anthropic: &psmithv1.AnthropicExtras{CacheTtl: &ttl},
			Openai:    &psmithv1.OpenAIExtras{ResponseFormat: rf},
		})
		if f.TTL != "5m" || f.RFmt != kind {
			t.Errorf("form from proto = ttl %q format %q, want 5m %q", f.TTL, f.RFmt, kind)
		}
		cs, err := f.toProto()
		if err != nil {
			t.Fatal(err)
		}
		if cs.GetAnthropic().GetCacheTtl() != ttl {
			t.Errorf("ttl after the round trip = %v", cs.GetAnthropic().GetCacheTtl())
		}
		switch k := cs.GetOpenai().GetResponseFormat().GetKind().(type) {
		case *psmithv1.ResponseFormat_Text:
			if kind != "text" {
				t.Errorf("%s came back as text", kind)
			}
		case *psmithv1.ResponseFormat_JsonObject:
			if kind != "json_object" {
				t.Errorf("%s came back as json_object", kind)
			}
		default:
			t.Errorf("%s came back as %T", kind, k)
		}
	}
	for want, f := range map[string]csForm{
		"logit bias takes token IDs with biases from -100 to 100": {Bias: `{"50256": 500}`},
		"logit bias must be a JSON object of token ID to bias":    {Bias: `[1,2]`},
		"the response schema isn't valid JSON":                    {RSchema: `{oops`},
		"the JSON schema isn't valid JSON":                        {RFmt: "json_schema", Schema: `{oops`},
	} {
		if _, err := f.toProto(); err == nil || err.Error() != want {
			t.Errorf("toProto(%+v) = %v, want %q", f, err, want)
		}
	}
	cs, err := csForm{Bias: `{"50256": -50}`}.toProto()
	if err != nil || cs.GetOpenai().GetLogitBias()[50256] != -50 {
		t.Errorf("valid logit bias = %v (%v)", cs.GetOpenai().GetLogitBias(), err)
	}
}
