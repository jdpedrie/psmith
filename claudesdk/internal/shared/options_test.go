package shared

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestNewOptions(t *testing.T) {
	t.Parallel()
	o := NewOptions()

	if o.MaxThinkingTokens != 8000 {
		t.Errorf("MaxThinkingTokens = %d, want 8000", o.MaxThinkingTokens)
	}
	// Collections are non-nil so callers can append and assign without checks.
	if o.AllowedTools == nil || o.DisallowedTools == nil || o.Betas == nil || o.AddDirs == nil ||
		o.Plugins == nil || o.SettingSources == nil {
		t.Errorf("a slice default is nil: %+v", o)
	}
	if o.McpServers == nil || o.ExtraArgs == nil || o.ExtraEnv == nil {
		t.Errorf("a map default is nil: %+v", o)
	}
	if len(o.AllowedTools)+len(o.DisallowedTools)+len(o.Betas)+len(o.AddDirs)+len(o.Plugins)+
		len(o.SettingSources)+len(o.McpServers)+len(o.ExtraArgs)+len(o.ExtraEnv) != 0 {
		t.Errorf("a collection default is not empty: %+v", o)
	}
	if o.SystemPrompt != nil || o.Model != nil || o.PermissionMode != nil || o.Cwd != nil ||
		o.Sandbox != nil || o.OutputFormat != nil || o.CLIPath != nil || o.Tools != nil ||
		o.MaxTurns != 0 || o.ContinueConversation || o.ForkSession || o.IncludePartialMessages {
		t.Errorf("an unrelated field has a non-zero default: %+v", o)
	}
	if err := o.Validate(); err != nil {
		t.Errorf("defaults do not validate: %v", err)
	}

	// Each call returns independent collections.
	o.ExtraEnv["A"] = "b"
	if other := NewOptions(); len(other.ExtraEnv) != 0 {
		t.Errorf("NewOptions shares ExtraEnv between calls: %v", other.ExtraEnv)
	}
}

func TestOptionsValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		options Options
		wantErr string
	}{
		{name: "zero value"},
		{name: "zero limits", options: Options{MaxThinkingTokens: 0, MaxTurns: 0}},
		{name: "positive limits", options: Options{MaxThinkingTokens: 1, MaxTurns: 100}},
		{
			name:    "negative thinking tokens",
			options: Options{MaxThinkingTokens: -1},
			wantErr: "MaxThinkingTokens must be non-negative, got -1",
		},
		{
			name:    "negative max turns",
			options: Options{MaxTurns: -5},
			wantErr: "MaxTurns must be non-negative, got -5",
		},
		{
			name:    "thinking tokens reported before max turns",
			options: Options{MaxThinkingTokens: -2, MaxTurns: -3},
			wantErr: "MaxThinkingTokens must be non-negative, got -2",
		},
		{
			name:    "disjoint tool lists",
			options: Options{AllowedTools: []string{"Read", "Write"}, DisallowedTools: []string{"Bash"}},
		},
		{
			name:    "only disallowed tools",
			options: Options{DisallowedTools: []string{"Bash"}},
		},
		{
			name:    "tool in both lists",
			options: Options{AllowedTools: []string{"Read", "Bash"}, DisallowedTools: []string{"WebFetch", "Bash"}},
			wantErr: "tool 'Bash' cannot be in both AllowedTools and DisallowedTools",
		},
		{
			name:    "tool names are case-sensitive",
			options: Options{AllowedTools: []string{"bash"}, DisallowedTools: []string{"Bash"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.options.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("Validate() = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestMcpServerConfigTypes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		config McpServerConfig
		want   McpServerType
	}{
		{&McpStdioServerConfig{Command: "npx"}, "stdio"},
		{&McpSSEServerConfig{URL: "https://example.test/sse"}, "sse"},
		{&McpHTTPServerConfig{URL: "https://example.test/mcp"}, "http"},
		{&McpSdkServerConfig{Name: "calc"}, "sdk"},
	}
	for _, tt := range tests {
		if got := tt.config.GetType(); got != tt.want {
			t.Errorf("%T.GetType() = %q, want %q", tt.config, got, tt.want)
		}
	}
	// GetType ignores a mismatched Type field.
	if got := (&McpStdioServerConfig{Type: McpServerTypeHTTP}).GetType(); got != McpServerTypeStdio {
		t.Errorf("stdio config with Type=http: GetType() = %q", got)
	}
}

func TestSandboxSettingsJSON(t *testing.T) {
	t.Parallel()
	if got := marshalMap(t, SandboxSettings{}); len(got) != 0 {
		t.Errorf("zero sandbox settings = %v, want {} so unset fields keep CLI defaults", got)
	}

	got := marshalMap(t, SandboxSettings{
		Enabled:                   true,
		AutoAllowBashIfSandboxed:  true,
		ExcludedCommands:          []string{"docker"},
		AllowUnsandboxedCommands:  true,
		EnableWeakerNestedSandbox: true,
		Network: &SandboxNetworkConfig{
			AllowUnixSockets:    []string{"/var/run/docker.sock"},
			AllowAllUnixSockets: true,
			AllowLocalBinding:   true,
			HTTPProxyPort:       ptr(8080),
			SOCKSProxyPort:      ptr(1080),
		},
		IgnoreViolations: &SandboxIgnoreViolations{File: []string{"/tmp/*"}, Network: []string{"localhost"}},
	})
	want := map[string]any{
		"enabled":                   true,
		"autoAllowBashIfSandboxed":  true,
		"excludedCommands":          []any{"docker"},
		"allowUnsandboxedCommands":  true,
		"enableWeakerNestedSandbox": true,
		"network": map[string]any{
			"allowUnixSockets":    []any{"/var/run/docker.sock"},
			"allowAllUnixSockets": true,
			"allowLocalBinding":   true,
			"httpProxyPort":       float64(8080),
			"socksProxyPort":      float64(1080),
		},
		"ignoreViolations": map[string]any{"file": []any{"/tmp/*"}, "network": []any{"localhost"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sandbox JSON = %v\nwant %v", got, want)
	}
}

func TestOptionsJSONOmitsRuntimeOnlyFields(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(&Options{
		Model:          ptr("opus"),
		DebugWriter:    nil,
		StderrCallback: func(string) {},
		Hooks:          map[string]int{"x": 1},
		McpServers:     map[string]McpServerConfig{"calc": &McpSdkServerConfig{Type: McpServerTypeSdk, Name: "calc"}},
	})
	if err != nil {
		t.Fatalf("Marshal: %v (func-typed fields must be excluded)", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model":       "opus",
		"mcp_servers": map[string]any{"calc": map[string]any{"type": "sdk", "name": "calc"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("options JSON = %v\nwant %v", got, want)
	}
}
