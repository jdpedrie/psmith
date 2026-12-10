package claudesdk

import (
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/jdpedrie/psmith/claudesdk/internal/shared"
)

func ptr[T any](v T) *T { return &v }

func TestNewOptions_Defaults(t *testing.T) {
	t.Parallel()
	o := NewOptions()
	if o.MaxThinkingTokens != shared.DefaultMaxThinkingTokens {
		t.Errorf("MaxThinkingTokens=%d", o.MaxThinkingTokens)
	}
	// Maps are ready to write into, so later options never hit a nil map.
	if o.McpServers == nil || o.ExtraArgs == nil || o.ExtraEnv == nil {
		t.Error("default maps not initialised")
	}
	if o.Model != nil || o.SystemPrompt != nil || o.CanUseTool != nil || o.Hooks != nil || o.Sandbox != nil {
		t.Errorf("unexpected defaults: %+v", o)
	}
}

func TestOptions_SetTheirField(t *testing.T) {
	t.Parallel()
	sandbox := &SandboxSettings{Enabled: true, ExcludedCommands: []string{"docker"}}
	network := &SandboxNetworkConfig{AllowLocalBinding: true}
	servers := map[string]McpServerConfig{"ext": &McpStdioServerConfig{Type: McpServerTypeStdio, Command: "srv"}}
	agents := map[string]AgentDefinition{"rev": {Description: "reviews", Prompt: "review"}}
	schema := map[string]any{"type": "object"}
	extra := map[string]*string{"flag": nil}
	format := &OutputFormat{Type: "json_schema", Schema: schema}

	cases := []struct {
		name string
		opts []Option
		got  func(*Options) any
		want any
	}{
		{"WithAllowedTools", []Option{WithAllowedTools("Read", "Write")}, func(o *Options) any { return o.AllowedTools }, []string{"Read", "Write"}},
		{"WithDisallowedTools", []Option{WithDisallowedTools("Bash")}, func(o *Options) any { return o.DisallowedTools }, []string{"Bash"}},
		{"WithTools", []Option{WithTools("Read")}, func(o *Options) any { return o.Tools }, []string{"Read"}},
		{"WithToolsPreset", []Option{WithToolsPreset("custom")}, func(o *Options) any { return o.Tools }, ToolsPreset{Type: "preset", Preset: "custom"}},
		{"WithClaudeCodeTools", []Option{WithClaudeCodeTools()}, func(o *Options) any { return o.Tools }, ToolsPreset{Type: "preset", Preset: "claude_code"}},
		{"WithSystemPrompt", []Option{WithSystemPrompt("be brief")}, func(o *Options) any { return o.SystemPrompt }, ptr("be brief")},
		{"WithAppendSystemPrompt", []Option{WithAppendSystemPrompt("and kind")}, func(o *Options) any { return o.AppendSystemPrompt }, ptr("and kind")},
		{"WithModel", []Option{WithModel("opus")}, func(o *Options) any { return o.Model }, ptr("opus")},
		{"WithFallbackModel", []Option{WithFallbackModel("haiku")}, func(o *Options) any { return o.FallbackModel }, ptr("haiku")},
		{"WithMaxBudgetUSD", []Option{WithMaxBudgetUSD(1.5)}, func(o *Options) any { return o.MaxBudgetUSD }, ptr(1.5)},
		{"WithUser", []Option{WithUser("u-1")}, func(o *Options) any { return o.User }, ptr("u-1")},
		{"WithMaxBufferSize", []Option{WithMaxBufferSize(4096)}, func(o *Options) any { return o.MaxBufferSize }, ptr(4096)},
		{"WithMaxThinkingTokens", []Option{WithMaxThinkingTokens(123)}, func(o *Options) any { return o.MaxThinkingTokens }, 123},
		{"WithPermissionMode", []Option{WithPermissionMode(PermissionModePlan)}, func(o *Options) any { return o.PermissionMode }, ptr(PermissionModePlan)},
		{"WithPermissionPromptToolName", []Option{WithPermissionPromptToolName("stdio")}, func(o *Options) any { return o.PermissionPromptToolName }, ptr("stdio")},
		{"WithContinueConversation", []Option{WithContinueConversation(true)}, func(o *Options) any { return o.ContinueConversation }, true},
		{"WithResume", []Option{WithResume("sess-1")}, func(o *Options) any { return o.Resume }, ptr("sess-1")},
		{"WithCwd", []Option{WithCwd("/work")}, func(o *Options) any { return o.Cwd }, ptr("/work")},
		{"WithAddDirs", []Option{WithAddDirs("/a", "/b")}, func(o *Options) any { return o.AddDirs }, []string{"/a", "/b"}},
		{"WithMcpServers", []Option{WithMcpServers(servers)}, func(o *Options) any { return o.McpServers }, servers},
		{"WithMaxTurns", []Option{WithMaxTurns(7)}, func(o *Options) any { return o.MaxTurns }, 7},
		{"WithSettings", []Option{WithSettings(`{"a":1}`)}, func(o *Options) any { return o.Settings }, ptr(`{"a":1}`)},
		{"WithForkSession", []Option{WithForkSession(true)}, func(o *Options) any { return o.ForkSession }, true},
		{"WithSettingSources", []Option{WithSettingSources(SettingSourceUser, SettingSourceLocal)}, func(o *Options) any { return o.SettingSources }, []SettingSource{"user", "local"}},
		{"WithExtraArgs", []Option{WithExtraArgs(extra)}, func(o *Options) any { return o.ExtraArgs }, extra},
		{"WithCLIPath", []Option{WithCLIPath("/bin/claude")}, func(o *Options) any { return o.CLIPath }, ptr("/bin/claude")},
		{"WithEnv merges", []Option{WithEnv(map[string]string{"A": "1", "B": "2"}), WithEnv(map[string]string{"B": "3"})}, func(o *Options) any { return o.ExtraEnv }, map[string]string{"A": "1", "B": "3"}},
		{"WithEnvVar", []Option{WithEnvVar("A", "1"), WithEnvVar("B", "2")}, func(o *Options) any { return o.ExtraEnv }, map[string]string{"A": "1", "B": "2"}},
		{"WithBetas", []Option{WithBetas(SdkBetaContext1M)}, func(o *Options) any { return o.Betas }, []SdkBeta{"context-1m-2025-08-07"}},
		{"WithSandbox", []Option{WithSandbox(sandbox)}, func(o *Options) any { return o.Sandbox }, sandbox},
		{"WithSandboxEnabled", []Option{WithSandboxEnabled(true)}, func(o *Options) any { return o.Sandbox }, &SandboxSettings{Enabled: true}},
		{"WithAutoAllowBashIfSandboxed", []Option{WithAutoAllowBashIfSandboxed(true)}, func(o *Options) any { return o.Sandbox }, &SandboxSettings{AutoAllowBashIfSandboxed: true}},
		{"WithSandboxExcludedCommands", []Option{WithSandboxExcludedCommands("git", "docker")}, func(o *Options) any { return o.Sandbox }, &SandboxSettings{ExcludedCommands: []string{"git", "docker"}}},
		{"WithSandboxNetwork", []Option{WithSandboxNetwork(network)}, func(o *Options) any { return o.Sandbox }, &SandboxSettings{Network: network}},
		{
			"sandbox options compose on one struct",
			[]Option{WithSandboxEnabled(true), WithAutoAllowBashIfSandboxed(true), WithSandboxExcludedCommands("git"), WithSandboxNetwork(network)},
			func(o *Options) any { return o.Sandbox },
			&SandboxSettings{Enabled: true, AutoAllowBashIfSandboxed: true, ExcludedCommands: []string{"git"}, Network: network},
		},
		{"WithPlugins", []Option{WithPlugins([]SdkPluginConfig{{Type: SdkPluginTypeLocal, Path: "/p"}})}, func(o *Options) any { return o.Plugins }, []SdkPluginConfig{{Type: "local", Path: "/p"}}},
		{"WithPlugin and WithLocalPlugin append", []Option{WithPlugin(SdkPluginConfig{Type: SdkPluginTypeLocal, Path: "/a"}), WithLocalPlugin("/b")}, func(o *Options) any { return o.Plugins }, []SdkPluginConfig{{Type: "local", Path: "/a"}, {Type: "local", Path: "/b"}}},
		{"WithAgents", []Option{WithAgents(agents)}, func(o *Options) any { return o.Agents }, agents},
		{"WithAgent adds", []Option{WithAgent("a", AgentDefinition{Prompt: "p1"}), WithAgent("b", AgentDefinition{Prompt: "p2", Model: AgentModelHaiku})}, func(o *Options) any { return o.Agents }, map[string]AgentDefinition{"a": {Prompt: "p1"}, "b": {Prompt: "p2", Model: "haiku"}}},
		{"WithTransport leaves a marker", []Option{WithTransport(newMock())}, func(o *Options) any { return o.ExtraArgs }, map[string]*string{"__transport_marker__": ptr("custom_transport")}},
		{"WithDebugStderr", []Option{WithDebugStderr()}, func(o *Options) any { return o.DebugWriter }, io.Writer(os.Stderr)},
		{"WithDebugDisabled", []Option{WithDebugDisabled()}, func(o *Options) any { return o.DebugWriter }, io.Discard},
		{"WithOutputFormat", []Option{WithOutputFormat(format)}, func(o *Options) any { return o.OutputFormat }, format},
		{"WithJSONSchema", []Option{WithJSONSchema(schema)}, func(o *Options) any { return o.OutputFormat }, &OutputFormat{Type: "json_schema", Schema: schema}},
		{"WithJSONSchema(nil) clears", []Option{WithOutputFormat(format), WithJSONSchema(nil)}, func(o *Options) any { return o.OutputFormat }, (*OutputFormat)(nil)},
		{"WithIncludePartialMessages", []Option{WithIncludePartialMessages(true)}, func(o *Options) any { return o.IncludePartialMessages }, true},
		{"WithPartialStreaming", []Option{WithPartialStreaming()}, func(o *Options) any { return o.IncludePartialMessages }, true},
		{"WithEnableFileCheckpointing", []Option{WithFileCheckpointing(), WithEnableFileCheckpointing(false)}, func(o *Options) any { return o.EnableFileCheckpointing }, false},
		{"WithFileCheckpointing", []Option{WithFileCheckpointing()}, func(o *Options) any { return o.EnableFileCheckpointing }, true},
		{"later option wins", []Option{WithModel("a"), WithModel("b")}, func(o *Options) any { return o.Model }, ptr("b")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.got(NewOptions(tc.opts...)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

// Options applied to a zero Options (no constructor defaults) must create
// the maps they write to.
func TestOptions_OnZeroValue(t *testing.T) {
	t.Parallel()
	var o Options
	server := CreateSDKMcpServer("calc", "1.0.0")
	for _, opt := range []Option{
		WithEnv(map[string]string{"A": "1"}),
		WithSdkMcpServer("calc", server),
		WithAgent("a", AgentDefinition{Prompt: "p"}),
		WithTransport(nil),
	} {
		opt(&o)
	}
	if o.ExtraEnv["A"] != "1" || o.McpServers["calc"] != McpServerConfig(server) || o.Agents["a"].Prompt != "p" || *o.ExtraArgs["__transport_marker__"] != "custom_transport" {
		t.Errorf("options=%+v", o)
	}

	var o2 Options
	WithEnvVar("B", "2")(&o2)
	if o2.ExtraEnv["B"] != "2" {
		t.Errorf("ExtraEnv=%v", o2.ExtraEnv)
	}
}

func TestWithDebugWriterAndStderrCallback(t *testing.T) {
	t.Parallel()
	w := &struct{ io.Writer }{io.Discard}
	var got string
	o := NewOptions(WithDebugWriter(w), WithStderrCallback(func(s string) { got = s }))
	if o.DebugWriter != io.Writer(w) {
		t.Error("DebugWriter not stored")
	}
	o.StderrCallback("line")
	if got != "line" {
		t.Error("StderrCallback not stored")
	}
}

func TestOutputFormatJSONSchema(t *testing.T) {
	t.Parallel()
	schema := map[string]any{"type": "object", "required": []string{"n"}}
	got := OutputFormatJSONSchema(schema)
	if got.Type != "json_schema" || !reflect.DeepEqual(got.Schema, schema) {
		t.Errorf("got %+v", got)
	}
}

func TestWithCanUseTool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if o := NewOptions(WithCanUseTool(nil)); o.CanUseTool != nil {
		t.Error("nil callback stored")
	}

	type seen struct {
		tool        string
		input       map[string]any
		suggestions int
	}
	var calls []seen
	boom := errors.New("denied by policy engine")
	o := NewOptions(WithCanUseTool(func(_ context.Context, tool string, input map[string]any, pc ToolPermissionContext) (PermissionResult, error) {
		calls = append(calls, seen{tool, input, len(pc.Suggestions)})
		if tool == "Bash" {
			return nil, boom
		}
		return NewPermissionResultDeny("no"), nil
	}))

	input := map[string]any{"path": "/x"}
	res, err := o.CanUseTool(ctx, "Read", input, ToolPermissionContext{Suggestions: []PermissionUpdate{{Type: PermissionUpdateTypeAddRules}}})
	if deny, ok := res.(PermissionResultDeny); err != nil || !ok || deny.Message != "no" || deny.Behavior != "deny" {
		t.Errorf("result=%#v, %v", res, err)
	}
	// The internal layer passes the context as `any`; anything that is not a
	// ToolPermissionContext degrades to an empty one instead of panicking.
	if _, err := o.CanUseTool(ctx, "Bash", nil, "not a context"); !errors.Is(err, boom) {
		t.Errorf("callback error not returned: %v", err)
	}
	want := []seen{{"Read", input, 1}, {"Bash", nil, 0}}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls=%+v\nwant %+v", calls, want)
	}

	if allow := NewPermissionResultAllow(); allow.Behavior != "allow" {
		t.Errorf("allow=%+v", allow)
	}
}

func TestHookOptions(t *testing.T) {
	t.Parallel()
	var order []string
	cb := func(name string) HookCallback {
		return func(context.Context, any, *string, HookContext) (HookJSONOutput, error) {
			order = append(order, name)
			return HookJSONOutput{}, nil
		}
	}
	run := func(hooks map[HookEvent][]HookMatcher) {
		for _, ev := range []HookEvent{HookEventPreToolUse, HookEventPostToolUse, HookEventStop} {
			for _, m := range hooks[ev] {
				for _, h := range m.Hooks {
					_, _ = h(context.Background(), nil, nil, HookContext{})
				}
			}
		}
	}

	o := NewOptions(
		WithPreToolUseHook("Bash", cb("pre-bash")),
		WithPostToolUseHook("", cb("post-all")),
		WithHook(HookEventPreToolUse, "Write|Edit", cb("pre-write")),
		WithHook(HookEventStop, "", cb("stop")),
	)
	hooks, ok := o.Hooks.(map[HookEvent][]HookMatcher)
	if !ok {
		t.Fatalf("Hooks is %T", o.Hooks)
	}
	if len(hooks) != 3 || len(hooks[HookEventPreToolUse]) != 2 {
		t.Fatalf("hooks=%v", hooks)
	}
	if hooks[HookEventPreToolUse][0].Matcher != "Bash" || hooks[HookEventPreToolUse][1].Matcher != "Write|Edit" || hooks[HookEventPostToolUse][0].Matcher != "" {
		t.Errorf("matchers=%+v", hooks)
	}
	run(hooks)
	if want := []string{"pre-bash", "pre-write", "post-all", "stop"}; !reflect.DeepEqual(order, want) {
		t.Errorf("callbacks ran as %v, want %v", order, want)
	}

	// WithHooks replaces the whole map; WithHook after it appends.
	replacement := map[HookEvent][]HookMatcher{HookEventStop: {{Matcher: "x"}}}
	o = NewOptions(WithPreToolUseHook("Bash", cb("dropped")), WithHooks(replacement), WithHook(HookEventStop, "y", cb("kept")))
	hooks = o.Hooks.(map[HookEvent][]HookMatcher)
	if len(hooks) != 1 || len(hooks[HookEventStop]) != 2 || hooks[HookEventStop][1].Matcher != "y" {
		t.Errorf("hooks=%+v", hooks)
	}

	// A Hooks value of a foreign type is replaced rather than type-asserted
	// into a panic.
	foreign := &Options{Hooks: "nonsense"}
	WithHook(HookEventStop, "z", cb("z"))(foreign)
	hooks, ok = foreign.Hooks.(map[HookEvent][]HookMatcher)
	if !ok || len(hooks[HookEventStop]) != 1 || hooks[HookEventStop][0].Matcher != "z" {
		t.Errorf("hooks=%#v", foreign.Hooks)
	}
}

func TestErrorAliases(t *testing.T) {
	t.Parallel()
	cause := errors.New("econnrefused")
	var err error = NewConnectionError("cannot connect", cause)
	if !IsConnectionError(err) || AsConnectionError(err) == nil || !errors.Is(err, cause) {
		t.Errorf("connection error helpers disagree on %v", err)
	}
	if IsProcessError(err) || AsProcessError(err) != nil || IsJSONDecodeError(err) || IsMessageParseError(err) || IsCLINotFoundError(err) {
		t.Error("a connection error matched another error type")
	}
	var sdkErr SDKError
	if !errors.As(err, &sdkErr) || sdkErr.Type() != "connection_error" {
		t.Errorf("SDKError type=%v", sdkErr)
	}

	perr := NewProcessError("exited", 2, "stderr text")
	if got := AsProcessError(perr); got == nil || got.ExitCode != 2 || got.Stderr != "stderr text" {
		t.Errorf("process error=%+v", got)
	}
	if got := AsCLINotFoundError(NewCLINotFoundError("/bin/claude", "missing")); got == nil || got.Path != "/bin/claude" {
		t.Errorf("cli not found=%+v", got)
	}
	if got := AsJSONDecodeError(NewJSONDecodeError("{bad", 1, cause)); got == nil || got.Line != "{bad" {
		t.Errorf("json decode=%+v", got)
	}
	if got := AsMessageParseError(NewMessageParseError("bad shape", 42)); got == nil || got.Data != 42 {
		t.Errorf("message parse=%+v", got)
	}
}
