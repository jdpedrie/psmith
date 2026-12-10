package conversations

import (
	"context"
	"encoding/json"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	basicgrounding "github.com/jdpedrie/psmith/plugins/basic_grounding"
	letteredchoices "github.com/jdpedrie/psmith/plugins/lettered_choices"
	"github.com/jdpedrie/psmith/server/mcpreg"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

func covSetPlugins(t *testing.T, svc *Service, f sendFixture, plugins ...*psmithv1.ConversationPlugin) (*psmithv1.SetConversationPluginsResponse, error) {
	t.Helper()
	resp, err := svc.SetConversationPlugins(ctxAsUser(f.user), connect.NewRequest(&psmithv1.SetConversationPluginsRequest{
		ConversationId: f.conv.ID.String(), Plugins: plugins,
	}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func TestConversationPlugins_SetGetAndResolve(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-cp", []providers.Chunk{doneChunk()}, nil))
	ctx := ctxAsUser(f.user)

	// Profile: lettered_choices then basic_grounding.
	insertProfilePlugin(t, q, f.profile.ID, 0, letteredchoices.Name, `{"keep_last_n": 1}`, false)
	insertProfilePlugin(t, q, f.profile.ID, 1, basicgrounding.Name, ``, false)

	// Before any override: nothing stored, and the resolved view is the profile's.
	got, err := svc.GetConversationPlugins(ctx, connect.NewRequest(&psmithv1.GetConversationPluginsRequest{ConversationId: f.conv.ID.String()}))
	if err != nil {
		t.Fatalf("GetConversationPlugins: %v", err)
	}
	if len(got.Msg.Plugins) != 0 {
		t.Errorf("no overrides expected, got %+v", got.Msg.Plugins)
	}
	res, err := svc.ResolveConversationPipeline(ctx, connect.NewRequest(&psmithv1.ResolveConversationPipelineRequest{ConversationId: f.conv.ID.String()}))
	if err != nil {
		t.Fatalf("ResolveConversationPipeline: %v", err)
	}
	if len(res.Msg.Entries) != 2 || res.Msg.Entries[0].PluginName != letteredchoices.Name || res.Msg.Entries[1].PluginName != basicgrounding.Name {
		t.Fatalf("profile-only pipeline = %+v", res.Msg.Entries)
	}
	for _, e := range res.Msg.Entries {
		if e.Source != psmithv1.ResolvedPipelineSource_RESOLVED_PIPELINE_SOURCE_PROFILE {
			t.Errorf("%s source = %v, want PROFILE", e.PluginName, e.Source)
		}
	}

	// Override: turn basic_grounding off, reconfigure lettered_choices, and
	// seed a stale row first to prove Set replaces rather than appends.
	insertConversationPlugin(t, q, f.conv.ID, 7, covToolPluginName, `{}`, false)
	set, err := covSetPlugins(t, svc, f,
		&psmithv1.ConversationPlugin{PluginName: basicgrounding.Name, Disabled: true},
		&psmithv1.ConversationPlugin{PluginName: letteredchoices.Name, Config: []byte(`{"keep_last_n": 4}`)},
	)
	if err != nil {
		t.Fatalf("SetConversationPlugins: %v", err)
	}
	if len(set.Plugins) != 2 || set.Plugins[0].Ordinal != 0 || set.Plugins[1].Ordinal != 1 ||
		!set.Plugins[0].Disabled || string(set.Plugins[1].Config) != `{"keep_last_n": 4}` {
		t.Errorf("set response = %+v", set.Plugins)
	}

	got, err = svc.GetConversationPlugins(ctx, connect.NewRequest(&psmithv1.GetConversationPluginsRequest{ConversationId: f.conv.ID.String()}))
	if err != nil {
		t.Fatalf("GetConversationPlugins: %v", err)
	}
	if len(got.Msg.Plugins) != 2 {
		t.Fatalf("stored overrides = %+v, want exactly the two just set", got.Msg.Plugins)
	}
	if p := got.Msg.Plugins[0]; p.PluginName != basicgrounding.Name || !p.Disabled || p.Ordinal != 0 {
		t.Errorf("override 0 = %+v", p)
	}
	if p := got.Msg.Plugins[1]; p.PluginName != letteredchoices.Name || p.Disabled || string(p.Config) != `{"keep_last_n": 4}` {
		t.Errorf("override 1 = %+v", p)
	}

	res, err = svc.ResolveConversationPipeline(ctx, connect.NewRequest(&psmithv1.ResolveConversationPipelineRequest{ConversationId: f.conv.ID.String()}))
	if err != nil {
		t.Fatalf("ResolveConversationPipeline: %v", err)
	}
	if len(res.Msg.Entries) != 1 {
		t.Fatalf("resolved pipeline = %+v, want only lettered_choices", res.Msg.Entries)
	}
	e := res.Msg.Entries[0]
	if e.PluginName != letteredchoices.Name || e.Source != psmithv1.ResolvedPipelineSource_RESOLVED_PIPELINE_SOURCE_CONVERSATION || e.Ordinal != 1 {
		t.Errorf("entry = %+v", e)
	}
	var cfg map[string]any
	if err := json.Unmarshal(e.Config, &cfg); err != nil || cfg["keep_last_n"] != float64(4) {
		t.Errorf("merged config = %s (err %v), conversation layer should win", e.Config, err)
	}

	// Setting an empty list clears every override.
	if _, err := covSetPlugins(t, svc, f); err != nil {
		t.Fatalf("clear: %v", err)
	}
	rows, _ := q.ListConversationPlugins(context.Background(), f.conv.ID)
	if len(rows) != 0 {
		t.Errorf("overrides after clear = %d", len(rows))
	}
}

func TestSetConversationPlugins_Rejections(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-cpr", []providers.Chunk{doneChunk()}, nil))
	other := mustCreateUser(t, q, "cov-cp-other")
	insertConversationPlugin(t, q, f.conv.ID, 0, letteredchoices.Name, `{"keep_last_n": 2}`, false)

	cases := []struct {
		name    string
		plugins []*psmithv1.ConversationPlugin
		want    connect.Code
	}{
		{"empty name", []*psmithv1.ConversationPlugin{{PluginName: ""}}, connect.CodeInvalidArgument},
		{"disabled row naming nothing registered", []*psmithv1.ConversationPlugin{{PluginName: "no_such_plugin", Disabled: true}}, connect.CodeInvalidArgument},
		{"enabled row naming nothing registered", []*psmithv1.ConversationPlugin{{PluginName: "no_such_plugin"}}, connect.CodeInvalidArgument},
		{"config the plugin rejects", []*psmithv1.ConversationPlugin{{PluginName: letteredchoices.Name, Config: []byte(`{"keep_last_n":`)}}, connect.CodeInvalidArgument},
		{"dangling mcp reference", []*psmithv1.ConversationPlugin{{PluginName: mcpreg.RefName(uuid.New())}}, connect.CodeInvalidArgument},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := covSetPlugins(t, svc, f, tc.plugins...)
			assertCode(t, err, tc.want)
		})
	}
	// Every refusal happened before the replace: the original override survives.
	rows, _ := q.ListConversationPlugins(context.Background(), f.conv.ID)
	if len(rows) != 1 || rows[0].PluginName != letteredchoices.Name {
		t.Errorf("a refused Set must leave existing overrides alone, got %+v", rows)
	}

	// A disabled row may name an MCP server that no longer exists: turning
	// off something that is gone is harmless.
	if _, err := covSetPlugins(t, svc, f, &psmithv1.ConversationPlugin{PluginName: mcpreg.RefName(uuid.New()), Disabled: true}); err != nil {
		t.Errorf("disabling a dangling mcp reference should be accepted, got %v", err)
	}

	for name, call := range map[string]func(ctx context.Context, id string) error{
		"get": func(ctx context.Context, id string) error {
			_, err := svc.GetConversationPlugins(ctx, connect.NewRequest(&psmithv1.GetConversationPluginsRequest{ConversationId: id}))
			return err
		},
		"set": func(ctx context.Context, id string) error {
			_, err := svc.SetConversationPlugins(ctx, connect.NewRequest(&psmithv1.SetConversationPluginsRequest{ConversationId: id}))
			return err
		},
		"resolve": func(ctx context.Context, id string) error {
			_, err := svc.ResolveConversationPipeline(ctx, connect.NewRequest(&psmithv1.ResolveConversationPipelineRequest{ConversationId: id}))
			return err
		},
	} {
		assertCode(t, call(ctxAsUser(f.user), "nope"), connect.CodeInvalidArgument)
		if err := call(ctxAs(other), f.conv.ID.String()); connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("%s as another user: err = %v, want NotFound", name, err)
		}
	}

	// Archived conversations are read-only.
	if _, err := svc.ArchiveConversation(ctxAsUser(f.user), connect.NewRequest(&psmithv1.ArchiveConversationRequest{Id: f.conv.ID.String()})); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	_, err := covSetPlugins(t, svc, f)
	assertCode(t, err, connect.CodeFailedPrecondition)

	poolless := NewService(q, nil, nil, nil, nil, nil, nil)
	_, err = poolless.SetConversationPlugins(ctxAsUser(f.user), connect.NewRequest(&psmithv1.SetConversationPluginsRequest{ConversationId: f.conv.ID.String()}))
	assertCode(t, err, connect.CodeUnimplemented)
}

func TestMergeConversationOverrides(t *testing.T) {
	t.Parallel()
	profile := []mergedRow{
		{Name: "alpha", Ordinal: 0, Config: []byte(`{"a":1}`)},
		{Name: letteredchoices.Name, Ordinal: 1, Config: []byte(`{"keep_last_n":1,"output_mode":"text"}`)},
		{Name: "gamma", Ordinal: 2, Config: []byte(`{"g":true}`)},
	}
	conv := []store.ConversationPlugin{
		{PluginName: "gamma", Disabled: true},
		// Not in the profile: ignored when disabled, added when enabled.
		{PluginName: "never_there", Disabled: true},
		{PluginName: "zeta", Ordinal: 0, Config: []byte(`{"z":1}`)},
		// Config only in the encrypted column, overriding an inherited plugin
		// and moving it to the front.
		{PluginName: letteredchoices.Name, Ordinal: -1, ConfigEncrypted: []byte(`{"keep_last_n":5}`)},
	}
	got := mergeConversationOverrides(profile, conv)
	if len(got) != 3 {
		t.Fatalf("rows = %+v", got)
	}
	// Ordinal first, then name: lettered_choices(-1), alpha(0), zeta(0).
	if got[0].Name != letteredchoices.Name || got[1].Name != "alpha" || got[2].Name != "zeta" {
		t.Errorf("order = %s, %s, %s", got[0].Name, got[1].Name, got[2].Name)
	}
	var cfg map[string]any
	if err := json.Unmarshal(got[0].Config, &cfg); err != nil {
		t.Fatalf("merged config %s: %v", got[0].Config, err)
	}
	if cfg["keep_last_n"] != float64(5) || cfg["output_mode"] != "text" {
		t.Errorf("merged config = %v; the override wins per field and inherited fields survive", cfg)
	}
	if string(got[1].Config) != `{"a":1}` || string(got[2].Config) != `{"z":1}` {
		t.Errorf("untouched configs changed: %s / %s", got[1].Config, got[2].Config)
	}

	if out := mergeConversationOverrides(nil, nil); len(out) != 0 {
		t.Errorf("nothing in, nothing out; got %+v", out)
	}
}

func TestMergeGlobalIntoProfileConfig(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	user := mustCreateUser(t, q, "cov-global")
	ctx := context.Background()
	setGlobal := func(name, blob string) {
		t.Helper()
		if _, err := q.UpsertUserPluginSettings(ctx, store.UpsertUserPluginSettingsParams{
			UserID: user.ID, PluginName: name, ConfigEncrypted: []byte(blob),
		}); err != nil {
			t.Fatalf("UpsertUserPluginSettings: %v", err)
		}
	}
	merge := func(name, profile string) (string, error) {
		var p []byte
		if profile != "" {
			p = []byte(profile)
		}
		out, err := svc.mergeGlobalIntoProfileConfig(ctx, user.ID, name, p)
		return string(out), err
	}

	if out, err := merge("unset", `{"a":1}`); err != nil || out != `{"a":1}` {
		t.Errorf("no global row: out=%q err=%v", out, err)
	}
	setGlobal("cleared", `{}`)
	if out, err := merge("cleared", `{"a":1}`); err != nil || out != `{"a":1}` {
		t.Errorf("empty global: out=%q err=%v", out, err)
	}
	setGlobal("stale", `[1,2]`)
	if out, err := merge("stale", `{"a":1}`); err != nil || out != `{"a":1}` {
		t.Errorf("a global blob of the wrong shape must not fail the build: out=%q err=%v", out, err)
	}
	setGlobal("null", `null`)
	if out, err := merge("null", `{"a":1}`); err != nil || out != `{"a":1}` {
		t.Errorf("null global: out=%q err=%v", out, err)
	}

	setGlobal("both", `{"api_key":"global","region":"eu"}`)
	out, err := merge("both", `{"region":"us","mode":"fast"}`)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(out), &m)
	if len(m) != 3 || m["api_key"] != "global" || m["region"] != "us" || m["mode"] != "fast" {
		t.Errorf("merged = %v; profile wins on collisions, global fills the rest", m)
	}
	out, err = merge("both", ``)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	m = nil
	_ = json.Unmarshal([]byte(out), &m)
	if len(m) != 2 || m["region"] != "eu" || m["api_key"] != "global" {
		t.Errorf("global-only merge = %s", out)
	}
	if _, err := merge("both", `not json`); err == nil {
		t.Error("an undecodable profile config should be reported")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.mergeGlobalIntoProfileConfig(cancelled, user.ID, "both", nil); err == nil {
		t.Error("a failed settings lookup should be reported, not treated as 'no row'")
	}
}

// The user's global settings reach the plugin constructor: here the global
// blob carries the key that selects this test's plugin instance, and the
// profile row carries no config at all.
func TestBuildPipeline_GlobalSettingsReachTheConstructor(t *testing.T) {
	t.Parallel()
	svc, q, _ := newFullSvc(t)
	f := seedSendable(t, q, registerFakeDriver(t, "cov-gp", []providers.Chunk{doneChunk()}, nil))
	mine := &covToolPlugin{name: covToolPluginName, tools: []string{"from_global"}}
	covPluginBehaviours.Store(t.Name(), mine)
	t.Cleanup(func() { covPluginBehaviours.Delete(t.Name()) })

	cfg, _ := json.Marshal(map[string]string{"key": t.Name()})
	if _, err := q.UpsertUserPluginSettings(context.Background(), store.UpsertUserPluginSettingsParams{
		UserID: f.user.ID, PluginName: covToolPluginName, ConfigEncrypted: cfg,
	}); err != nil {
		t.Fatalf("UpsertUserPluginSettings: %v", err)
	}
	insertProfilePlugin(t, q, f.profile.ID, 0, covToolPluginName, ``, false)

	pipeline, err := svc.resolvePluginPipeline(context.Background(), f.profile.ID)
	if err != nil {
		t.Fatalf("resolvePluginPipeline: %v", err)
	}
	if len(pipeline) != 1 || pipeline[0] != pluginapi.Plugin(mine) {
		t.Fatalf("pipeline = %+v, want the instance selected by the global key", pipeline)
	}
	tools := collectPipelineTools(pipeline)
	if len(tools) != 1 || tools[0].Name != "from_global" {
		t.Errorf("tools = %+v", tools)
	}

	// An unknown plugin name on the profile fails the build with the name in
	// the message, rather than silently dropping the row.
	insertProfilePlugin(t, q, f.profile.ID, 1, "no_such_plugin", ``, false)
	if _, err := svc.resolvePluginPipeline(context.Background(), f.profile.ID); err == nil {
		t.Error("an unregistered plugin on the profile should fail pipeline resolution")
	}
	if _, err := svc.resolvePluginPipeline(context.Background(), uuid.New()); err == nil {
		t.Error("an unknown profile should fail pipeline resolution")
	}
}
