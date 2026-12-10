package pluginapi

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/server/providers"
)

const covFullName = "pluginapi_cov_full"

// covFull implements every opt-in capability so Describe has each branch to
// report on.
type covFull struct {
	dummyPlugin
	label string

	panelParts []ContentPart
	panelErr   error
	sawCtx     context.Context

	actionErr   error
	gotAction   string
	gotParams   map[string]string
	turnBlock   string
	turnErr     error
	gotTurn     TurnInfo
	pending     json.RawMessage
	pendingVer  int64
	pendingOK   bool
	route       TurnRoute
	routeClaims bool
	tags        []StreamingTag
}

func (c *covFull) Label() string { return c.label }
func (c *covFull) ConfigFields() []ConfigField {
	return []ConfigField{
		{Name: "prompt", Merge: MergeAppendString},
		{Name: "mode"},
	}
}
func (c *covFull) PrependSystemMessage() string { return "" }
func (c *covFull) AppendSystemMessage() string  { return "" }
func (c *covFull) OutgoingMessageEnvelope(ctx context.Context, _ map[string]string) (string, string) {
	c.sawCtx = ctx
	return "H", "T"
}
func (c *covFull) TransformHistoryMessage(m providers.WireMessage, _ HistoryPos) []providers.WireMessage {
	return OneMessage(m)
}
func (c *covFull) NewInboundProcessor() InboundProcessor                { return nil }
func (c *covFull) TransformForDisplay(s string) string                  { return s }
func (c *covFull) TransformAssistantContent(s string) string            { return s }
func (c *covFull) OnMessagePersisted(context.Context, PersistedMessage) {}
func (c *covFull) Tools() []ToolDef                                     { return nil }
func (c *covFull) ExecuteTool(context.Context, string, json.RawMessage) (ToolResult, error) {
	return ToolResult{}, nil
}
func (c *covFull) Panel() PanelDescriptor {
	return PanelDescriptor{Title: "Cov", SFSymbol: "star", Subtitle: "sub"}
}
func (c *covFull) RenderPanel(ctx context.Context) ([]ContentPart, error) {
	c.sawCtx = ctx
	return c.panelParts, c.panelErr
}
func (c *covFull) HandleAction(ctx context.Context, action string, params map[string]string) error {
	c.sawCtx = ctx
	c.gotAction, c.gotParams = action, params
	return c.actionErr
}
func (c *covFull) RenderContent(parts []ContentPart, _ string) []ContentPart { return parts }
func (c *covFull) RequestedDeviceFacts() []string                            { return []string{"timezone", "locale"} }
func (c *covFull) RequiredModelCapabilities() ModelCapabilityRequirements {
	return ModelCapabilityRequirements{Vision: true}
}
func (c *covFull) BuildTurnContext(ctx context.Context, turn TurnInfo) (string, error) {
	c.sawCtx = ctx
	c.gotTurn = turn
	return c.turnBlock, c.turnErr
}
func (c *covFull) PendingPluginState() (json.RawMessage, int64, bool) {
	return c.pending, c.pendingVer, c.pendingOK
}
func (c *covFull) RouteTurn(ctx context.Context) (TurnRoute, bool) {
	c.sawCtx = ctx
	return c.route, c.routeClaims
}
func (c *covFull) StreamingTags() []StreamingTag { return c.tags }

func init() {
	Register(covFullName, func(json.RawMessage) (Plugin, error) {
		return &covFull{dummyPlugin: dummyPlugin{name: covFullName}}, nil
	})
}

type covCtxKey struct{}

func covDecorate(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, covCtxKey{}, name)
}

func covNamed(name string) *covFull { return &covFull{dummyPlugin: dummyPlugin{name: name}} }

func TestDescribe_ReportsEveryCapability(t *testing.T) {
	t.Parallel()
	d, err := Describe(covFullName)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	want := Capabilities{
		Configurable: true, SystemPrompter: true, MessageEnvelope: true,
		HistoryTransformer: true, ChunkTransformer: true, DisplayTransformer: true,
		ToolProvider: true, AssistantContentTransformer: true, MessageLifecycleHook: true,
		DeviceFactRequester: true, ContentRenderer: true, PanelProvider: true, ActionHandler: true,
	}
	if d.Capabilities != want {
		t.Errorf("capabilities = %+v, want %+v", d.Capabilities, want)
	}
	if d.Name != covFullName || d.DisplayName != covFullName || d.Description != "dummy" {
		t.Errorf("identity = %q/%q/%q", d.Name, d.DisplayName, d.Description)
	}
	if len(d.ConfigFields) != 2 || d.ConfigFields[0].Name != "prompt" || d.ConfigFields[0].Merge != MergeAppendString {
		t.Errorf("config fields = %+v", d.ConfigFields)
	}
	if d.Panel != (PanelDescriptor{Title: "Cov", SFSymbol: "star", Subtitle: "sub"}) {
		t.Errorf("panel = %+v", d.Panel)
	}
	if !reflect.DeepEqual(d.RequestedDeviceFacts, []string{"timezone", "locale"}) {
		t.Errorf("device facts = %v", d.RequestedDeviceFacts)
	}
	// ToolProvider implies tool_use; the plugin's own requirement is OR-ed in.
	if got := d.RequiredModelCapabilities; got != (ModelCapabilityRequirements{ToolUse: true, Vision: true}) {
		t.Errorf("required caps = %+v", got)
	}
}

func TestDescribe_UnknownPluginErrors(t *testing.T) {
	t.Parallel()
	if _, err := Describe("cov-not-registered"); err == nil || !strings.Contains(err.Error(), "cov-not-registered") {
		t.Fatalf("err = %v, want one naming the plugin", err)
	}
}

func TestIsRegistered(t *testing.T) {
	t.Parallel()
	if !IsRegistered(covFullName) {
		t.Errorf("IsRegistered(%q) = false", covFullName)
	}
	if IsRegistered("cov-not-registered") {
		t.Error("IsRegistered reported an unknown name")
	}
}

func TestDescribeAll_CoversEveryRegisteredPlugin(t *testing.T) {
	t.Parallel()
	// The names first: other tests in this package register plugins while
	// this one runs, and a name registered between the two reads would be
	// reported as missing from a description taken before it existed.
	names := ListRegistered()
	all, err := DescribeAll()
	if err != nil {
		t.Fatalf("DescribeAll: %v", err)
	}
	got := map[string]TypeDescriptor{}
	for _, d := range all {
		got[d.Name] = d
	}
	for _, n := range names {
		if _, ok := got[n]; !ok {
			t.Errorf("DescribeAll is missing %q", n)
		}
	}
	if !got[covFullName].Capabilities.PanelProvider {
		t.Errorf("descriptor for %q lost its capabilities: %+v", covFullName, got[covFullName])
	}
}

// Not parallel: it plants a broken constructor in the shared registry, and
// sequential tests finish before any parallel test resumes.
func TestDescribeAll_PropagatesConstructorError(t *testing.T) {
	const name = "pluginapi_cov_broken"
	boom := errors.New("boom")
	Register(name, func(json.RawMessage) (Plugin, error) { return nil, boom })
	defer func() {
		regMu.Lock()
		delete(reg, name)
		regMu.Unlock()
	}()
	_, err := DescribeAll()
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped boom", err)
	}
	if !strings.Contains(err.Error(), name) {
		t.Errorf("err %q does not name the plugin", err)
	}
}

func TestModelCapabilityRequirements_NamesListsAllInOrder(t *testing.T) {
	t.Parallel()
	all := ModelCapabilityRequirements{Streaming: true, Thinking: true, ToolUse: true, Vision: true, PromptCaching: true, GeneratesImages: true}
	want := []string{"streaming", "thinking", "tool_use", "vision", "prompt_caching", "generates_images"}
	if got := all.Names(); !reflect.DeepEqual(got, want) {
		t.Errorf("Names = %v, want %v", got, want)
	}
	if got := (ModelCapabilityRequirements{}).Names(); got != nil {
		t.Errorf("empty Names = %v, want nil", got)
	}
}

func TestSourceLabel(t *testing.T) {
	t.Parallel()
	if got := SourceLabel(&dummyPlugin{name: "plain"}); got != "plain" {
		t.Errorf("no Labeler: got %q, want the display name", got)
	}
	l := covNamed("named")
	l.label = "Custom"
	if got := SourceLabel(l); got != "Custom" {
		t.Errorf("Labeler: got %q", got)
	}
	l.label = ""
	if got := SourceLabel(l); got != "named" {
		t.Errorf("empty label must fall back to the display name, got %q", got)
	}
}

func TestMergeLayeredConfigs(t *testing.T) {
	t.Parallel()
	decode := func(t *testing.T, b []byte) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("output %q is not JSON: %v", b, err)
		}
		return m
	}

	t.Run("no layers", func(t *testing.T) {
		got, err := MergeLayeredConfigs(covFullName, nil)
		if err != nil || string(got) != "{}" {
			t.Errorf("got %q, %v", got, err)
		}
	})
	t.Run("single layer passes through untouched", func(t *testing.T) {
		in := []byte(`{"prompt":"a",  "x":1}`)
		got, err := MergeLayeredConfigs(covFullName, [][]byte{in})
		if err != nil || string(got) != string(in) {
			t.Errorf("got %q, %v", got, err)
		}
	})
	t.Run("single empty layer", func(t *testing.T) {
		got, err := MergeLayeredConfigs(covFullName, [][]byte{nil})
		if err != nil || string(got) != "{}" {
			t.Errorf("got %q, %v", got, err)
		}
	})
	t.Run("unknown plugin keeps the last layer", func(t *testing.T) {
		got, err := MergeLayeredConfigs("cov-not-registered", [][]byte{[]byte(`{"a":1}`), []byte(`{"b":2}`)})
		if err != nil || string(got) != `{"b":2}` {
			t.Errorf("got %q, %v", got, err)
		}
		got, err = MergeLayeredConfigs("cov-not-registered", [][]byte{[]byte(`{"a":1}`), nil})
		if err != nil || string(got) != "{}" {
			t.Errorf("empty last layer: got %q, %v", got, err)
		}
	})
	t.Run("append fields join, others replace", func(t *testing.T) {
		got, err := MergeLayeredConfigs(covFullName, [][]byte{
			[]byte(`{"prompt":"base","mode":"one","only_first":true}`),
			nil,
			[]byte(`not json`),
			[]byte(`null`),
			[]byte(`{"prompt":"","mode":"two"}`),
			[]byte(`{"prompt":"leaf","unknown":7}`),
		})
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		want := map[string]any{
			"prompt":     "base\n\nleaf",
			"mode":       "two",
			"only_first": true,
			"unknown":    float64(7),
		}
		if m := decode(t, got); !reflect.DeepEqual(m, want) {
			t.Errorf("merged = %v, want %v", m, want)
		}
	})
	t.Run("non-string value on an append field is dropped", func(t *testing.T) {
		got, err := MergeLayeredConfigs(covFullName, [][]byte{[]byte(`{"prompt":5}`), []byte(`{"mode":"m"}`)})
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if m := decode(t, got); !reflect.DeepEqual(m, map[string]any{"mode": "m"}) {
			t.Errorf("merged = %v", m)
		}
	})
}

func TestParsePanelAction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in     string
		action string
		params map[string]string
		ok     bool
	}{
		{"https://example.com", "", nil, false},
		{"plugin:", "", nil, false},
		{"plugin:?a=1", "", nil, false},
		{"plugin:toggle", "toggle", map[string]string{}, true},
		{"plugin:toggle?id=a%20b&x=1&x=2", "toggle", map[string]string{"id": "a b", "x": "1"}, true},
		// A query that does not parse still yields the action.
		{"plugin:toggle?%zz", "toggle", map[string]string{}, true},
	}
	for _, c := range cases {
		action, params, ok := ParsePanelAction(c.in)
		if action != c.action || ok != c.ok || !reflect.DeepEqual(params, c.params) {
			t.Errorf("ParsePanelAction(%q) = %q, %v, %v; want %q, %v, %v", c.in, action, params, ok, c.action, c.params, c.ok)
		}
	}
}

func TestBuildPanelAction_RoundTrips(t *testing.T) {
	t.Parallel()
	if got := BuildPanelAction("open", nil); got != "plugin:open" {
		t.Errorf("no params: %q", got)
	}
	in := map[string]string{"id": "a b&c", "n": "1"}
	raw := BuildPanelAction("toggle", in)
	if raw != "plugin:toggle?id=a+b%26c&n=1" {
		t.Errorf("encoded = %q", raw)
	}
	action, params, ok := ParsePanelAction(raw)
	if !ok || action != "toggle" || !reflect.DeepEqual(params, in) {
		t.Errorf("round trip = %q, %v, %v", action, params, ok)
	}
}

func TestPipeline_PanelFor(t *testing.T) {
	t.Parallel()
	pl := covNamed("panel")
	pl.panelParts = []ContentPart{NewTextPart("body")}
	p := Pipeline{&dummyPlugin{name: "plain"}, pl}

	parts, err := p.PanelFor(t.Context(), "panel", covDecorate)
	if err != nil || len(parts) != 1 || parts[0].Text != "body" {
		t.Fatalf("parts = %+v, err = %v", parts, err)
	}
	if got := pl.sawCtx.Value(covCtxKey{}); got != "panel" {
		t.Errorf("decorate was not applied with the plugin name; ctx value = %v", got)
	}

	pl.sawCtx = nil
	if _, err := p.PanelFor(t.Context(), "panel", nil); err != nil {
		t.Fatalf("nil decorate: %v", err)
	}
	if pl.sawCtx == nil || pl.sawCtx.Value(covCtxKey{}) != nil {
		t.Error("nil decorate must pass the caller's context through")
	}

	pl.panelErr = errors.New("render failed")
	if _, err := p.PanelFor(t.Context(), "panel", nil); !errors.Is(err, pl.panelErr) {
		t.Errorf("render error not returned: %v", err)
	}
	if _, err := p.PanelFor(t.Context(), "plain", nil); err == nil || !strings.Contains(err.Error(), "has no panel") {
		t.Errorf("plugin without a panel: %v", err)
	}
	if _, err := p.PanelFor(t.Context(), "absent", nil); err == nil || !strings.Contains(err.Error(), "not active") {
		t.Errorf("inactive plugin: %v", err)
	}
}

func TestPipeline_DispatchAction(t *testing.T) {
	t.Parallel()
	pl := covNamed("actor")
	p := Pipeline{&dummyPlugin{name: "plain"}, pl}
	params := map[string]string{"id": "7"}

	if err := p.DispatchAction(t.Context(), "actor", "toggle", params, covDecorate); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if pl.gotAction != "toggle" || !reflect.DeepEqual(pl.gotParams, params) {
		t.Errorf("handler got %q %v", pl.gotAction, pl.gotParams)
	}
	if pl.sawCtx.Value(covCtxKey{}) != "actor" {
		t.Error("decorate was not applied")
	}

	pl.actionErr = ErrUnknownAction
	if err := p.DispatchAction(t.Context(), "actor", "nope", nil, nil); !errors.Is(err, ErrUnknownAction) {
		t.Errorf("handler error not returned: %v", err)
	}
	if err := p.DispatchAction(t.Context(), "plain", "x", nil, nil); err == nil || !strings.Contains(err.Error(), "does not accept actions") {
		t.Errorf("non-handler: %v", err)
	}
	if err := p.DispatchAction(t.Context(), "absent", "x", nil, nil); err == nil || !strings.Contains(err.Error(), "not active") {
		t.Errorf("inactive: %v", err)
	}
}

func TestNewCardListPart(t *testing.T) {
	t.Parallel()
	part := NewCardListPart("k1", []Card{
		{Title: "One", Description: "d", Badges: []string{"on"}, Action: "plugin:toggle?id=1"},
		{Title: "Two"},
	})
	if part.Fragment == nil || part.Fragment.Component != "card_list" || part.Fragment.Key != "k1" {
		t.Fatalf("part = %+v", part)
	}
	const want = `{"items":[{"title":"One","description":"d","badges":["on"],"action":"plugin:toggle?id=1"},{"title":"Two"}]}`
	if string(part.Fragment.Props) != want {
		t.Errorf("props = %s\nwant    %s", part.Fragment.Props, want)
	}
}

func TestPipeline_BuildTurnContexts(t *testing.T) {
	t.Parallel()
	a, blank, failing, b := covNamed("a"), covNamed("blank"), covNamed("failing"), covNamed("b")
	a.turnBlock = "block A"
	blank.turnBlock = "  \n"
	failing.turnBlock, failing.turnErr = "should be dropped", errors.New("lookup failed")
	b.turnBlock = "block B"
	p := Pipeline{a, &dummyPlugin{name: "plain"}, blank, failing, b}

	turn := TurnInfo{}
	turn.UserID[0], turn.LeafMessageID[0] = 1, 2
	got := p.BuildTurnContexts(t.Context(), turn, covDecorate)
	if !reflect.DeepEqual(got, []string{"block A", "block B"}) {
		t.Errorf("blocks = %q", got)
	}
	if a.gotTurn != turn {
		t.Errorf("turn info not forwarded: %+v", a.gotTurn)
	}
	if b.sawCtx.Value(covCtxKey{}) != "b" {
		t.Error("decorate was not applied per plugin")
	}

	a.sawCtx = nil
	if got := p.BuildTurnContexts(t.Context(), turn, nil); len(got) != 2 {
		t.Errorf("nil decorate: %q", got)
	}
	if a.sawCtx == nil || a.sawCtx.Value(covCtxKey{}) != nil {
		t.Error("nil decorate must pass the caller's context through")
	}
	if got := (Pipeline{}).BuildTurnContexts(t.Context(), turn, nil); got != nil {
		t.Errorf("empty pipeline: %q", got)
	}
}

func TestPipeline_PendingPluginStates(t *testing.T) {
	t.Parallel()
	has, notOK, empty := covNamed("has"), covNamed("not_ok"), covNamed("empty")
	has.pending, has.pendingVer, has.pendingOK = json.RawMessage(`{"hp":3}`), 4, true
	notOK.pending, notOK.pendingOK = json.RawMessage(`{"x":1}`), false
	empty.pendingOK = true
	p := Pipeline{&dummyPlugin{name: "plain"}, notOK, has, empty}

	got := p.PendingPluginStates()
	want := []PendingState{{PluginName: "has", State: json.RawMessage(`{"hp":3}`), Version: 4}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pending = %+v, want %+v", got, want)
	}
}

func TestPipeline_StreamingTags(t *testing.T) {
	t.Parallel()
	a, b := covNamed("a"), covNamed("b")
	a.tags = []StreamingTag{{Tag: "choices", Component: "choice_list"}, {Tag: "", Component: "x"}, {Tag: "y", Component: ""}}
	b.tags = []StreamingTag{{Tag: "choices", Component: "other"}, {Tag: "scene", Component: "scene_header"}}
	got := Pipeline{a, &dummyPlugin{name: "plain"}, b}.StreamingTags()
	want := []StreamingTag{{Tag: "choices", Component: "choice_list"}, {Tag: "scene", Component: "scene_header"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %+v, want %+v (first claim wins, incomplete entries dropped)", got, want)
	}
}

func TestPipeline_RouteTurn(t *testing.T) {
	t.Parallel()
	pass, first, second := covNamed("pass"), covNamed("first"), covNamed("second")
	pass.route = TurnRoute{Persona: "ignored"}
	first.route, first.routeClaims = TurnRoute{ProfileID: "p1", Persona: "Ada", PersonaIndex: 2, MaxOutputTokens: 300}, true
	second.route, second.routeClaims = TurnRoute{Persona: "Bob"}, true
	p := Pipeline{&dummyPlugin{name: "plain"}, pass, first, second}

	route, ok := p.RouteTurn(t.Context(), covDecorate)
	if !ok || route != first.route {
		t.Errorf("route = %+v, %v; want the first claimant's", route, ok)
	}
	if first.sawCtx.Value(covCtxKey{}) != "first" {
		t.Error("decorate was not applied")
	}
	if second.sawCtx != nil {
		t.Error("a later router was consulted after an earlier one claimed the turn")
	}

	route, ok = Pipeline{pass}.RouteTurn(t.Context(), nil)
	if ok || route != (TurnRoute{}) {
		t.Errorf("unclaimed turn = %+v, %v", route, ok)
	}
}

func TestPipeline_OutgoingEnvelope_DecoratesPerPlugin(t *testing.T) {
	t.Parallel()
	pl := covNamed("env")
	h, tr := Pipeline{pl}.OutgoingEnvelope(t.Context(), nil, covDecorate)
	if h != "H" || tr != "T" {
		t.Errorf("envelope = %q, %q", h, tr)
	}
	if pl.sawCtx.Value(covCtxKey{}) != "env" {
		t.Error("decorate was not applied")
	}
}

func TestPipeline_NonImplementersAreSkippedMidPipeline(t *testing.T) {
	t.Parallel()
	p := Pipeline{covNamed("full"), &dummyPlugin{name: "plain"}}
	msgs := p.TransformHistoryMessage(providers.WireMessage{Role: "user", Content: "hi"}, HistoryPos{})
	if len(msgs) != 1 || msgs[0].Content != "hi" {
		t.Errorf("history = %+v", msgs)
	}
	parts := p.RenderContent("hello", "assistant")
	if len(parts) != 1 || parts[0].Text != "hello" {
		t.Errorf("parts = %+v", parts)
	}
}
