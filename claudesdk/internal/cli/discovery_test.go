package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/claudesdk/internal/shared"
)

func ptr[T any](v T) *T { return &v }

// writeFile writes body to path with exactly the given mode, creating parent directories.
func writeFile(t *testing.T, path, body string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	// WriteFile's mode is subject to umask; the tests depend on exact bits.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
	return path
}

func fakeCLI(t *testing.T, script string) string {
	t.Helper()
	return writeFile(t, filepath.Join(t.TempDir(), "claude"), "#!/bin/sh\n"+script+"\n", 0o755)
}

// useLocations points FindCLI's fallback search at the given paths.
func useLocations(t *testing.T, locations ...string) {
	t.Helper()
	orig := commonCLILocations
	commonCLILocations = func() []string { return locations }
	t.Cleanup(func() { commonCLILocations = orig })
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == windowsOS {
		t.Skip("shell-script fakes and mode bits are Unix-only")
	}
}

func TestFindCLI_OnPath(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	want := writeFile(t, filepath.Join(dir, "claude"), "#!/bin/sh\n", 0o755)
	t.Setenv("PATH", dir)
	// A fallback location must lose to PATH.
	other := writeFile(t, filepath.Join(t.TempDir(), "claude"), "#!/bin/sh\n", 0o755)
	useLocations(t, other)

	got, err := FindCLI()
	if err != nil {
		t.Fatalf("FindCLI: %v", err)
	}
	if got != want {
		t.Errorf("FindCLI = %q, want %q", got, want)
	}
}

func TestFindCLI_FallbackLocations(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	missing := filepath.Join(root, "missing", "claude")
	directory := filepath.Join(root, "dir", "claude")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	notExecutable := writeFile(t, filepath.Join(root, "noexec", "claude"), "#!/bin/sh\n", 0o644)
	first := writeFile(t, filepath.Join(root, "first", "claude"), "#!/bin/sh\n", 0o755)
	second := writeFile(t, filepath.Join(root, "second", "claude"), "#!/bin/sh\n", 0o755)

	useLocations(t, missing, directory, notExecutable, first, second)

	got, err := FindCLI()
	if err != nil {
		t.Fatalf("FindCLI: %v", err)
	}
	if got != first {
		t.Errorf("FindCLI = %q, want first usable location %q", got, first)
	}
}

func TestFindCLI_NotFoundWithoutNode(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	useLocations(t,
		filepath.Join(root, "missing"),
		writeFile(t, filepath.Join(root, "noexec"), "", 0o644),
	)

	got, err := FindCLI()
	if got != "" {
		t.Errorf("path = %q, want empty", got)
	}
	nf := shared.AsCLINotFoundError(err)
	if nf == nil {
		t.Fatalf("err = %v (%T), want *CLINotFoundError", err, err)
	}
	if nf.Path != "" {
		t.Errorf("Path = %q, want empty", nf.Path)
	}
	want := "Claude Code requires Node.js, which is not installed.\n\n" +
		"Install Node.js from: https://nodejs.org/\n\n" +
		"After installing Node.js, install Claude Code:\n" +
		"  npm install -g @anthropic-ai/claude-code"
	if err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestFindCLI_NotFoundWithNode(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "node"), "#!/bin/sh\n", 0o755)
	t.Setenv("PATH", dir)
	useLocations(t)

	_, err := FindCLI()
	if !shared.IsCLINotFoundError(err) {
		t.Fatalf("err = %v (%T), want *CLINotFoundError", err, err)
	}
	want := "Claude Code not found. Install with:\n" +
		"  npm install -g @anthropic-ai/claude-code\n\n" +
		"If already installed locally, try:\n" +
		"  export PATH=\"$HOME/node_modules/.bin:$PATH\"\n\n" +
		"Or specify the path when creating client"
	if err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestGetCommonCLILocations(t *testing.T) {
	skipOnWindows(t)
	home := t.TempDir()
	t.Setenv("HOME", home)

	want := []string{
		filepath.Join(home, ".npm-global", "bin", "claude"),
		"/usr/local/bin/claude",
		filepath.Join(home, ".local", "bin", "claude"),
		filepath.Join(home, "node_modules", ".bin", "claude"),
		filepath.Join(home, ".yarn", "bin", "claude"),
		"/opt/homebrew/bin/claude",
		"/usr/local/homebrew/bin/claude",
	}
	if got := getCommonCLILocations(); !reflect.DeepEqual(got, want) {
		t.Errorf("locations = %q\nwant %q", got, want)
	}
}

func TestGetCommonCLILocations_NoHomeFallsBackToCwd(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("HOME", "")

	got := getCommonCLILocations()
	if len(got) != 7 {
		t.Fatalf("got %d locations, want 7: %q", len(got), got)
	}
	if got[0] != filepath.Join(".npm-global", "bin", "claude") {
		t.Errorf("first location = %q, want it relative to the current directory", got[0])
	}
	if got[3] != filepath.Join("node_modules", ".bin", "claude") {
		t.Errorf("fourth location = %q, want it relative to the current directory", got[3])
	}
}

func TestBuildCommand_BaseArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		options    *shared.Options
		closeStdin bool
		want       []string
	}{
		{
			name:       "one-shot, nil options",
			closeStdin: true,
			want:       []string{"/bin/claude", "--output-format", "stream-json", "--verbose", "--print"},
		},
		{
			name: "streaming, nil options",
			want: []string{"/bin/claude", "--output-format", "stream-json", "--verbose", "--input-format", "stream-json"},
		},
		{
			name:    "streaming, zero options always passes setting sources",
			options: &shared.Options{},
			want: []string{
				"/bin/claude", "--output-format", "stream-json", "--verbose", "--input-format", "stream-json",
				"--setting-sources", "",
			},
		},
		{
			name:       "one-shot, default options",
			options:    shared.NewOptions(),
			closeStdin: true,
			want: []string{
				"/bin/claude", "--output-format", "stream-json", "--verbose", "--print",
				"--setting-sources", "",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := BuildCommand("/bin/claude", tt.options, tt.closeStdin)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("argv = %q\nwant  %q", got, tt.want)
			}
		})
	}
}

func TestBuildCommandWithPrompt(t *testing.T) {
	t.Parallel()

	got := BuildCommandWithPrompt("claude", nil, "what is 2+2?")
	want := []string{"claude", "--output-format", "stream-json", "--verbose", "--print", "what is 2+2?"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv = %q\nwant  %q", got, want)
	}

	got = BuildCommandWithPrompt("claude", &shared.Options{Model: ptr("opus")}, "--looks-like-a-flag")
	want = []string{
		"claude", "--output-format", "stream-json", "--verbose", "--print", "--looks-like-a-flag",
		"--model", "opus", "--setting-sources", "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv = %q\nwant  %q", got, want)
	}
}

// optionArgs returns only the arguments contributed by the options.
func optionArgs(t *testing.T, o *shared.Options) []string {
	t.Helper()
	got := BuildCommand("claude", o, true)
	base := []string{"claude", "--output-format", "stream-json", "--verbose", "--print"}
	if len(got) < len(base) || !reflect.DeepEqual(got[:len(base)], base) {
		t.Fatalf("argv %q does not start with base %q", got, base)
	}
	return got[len(base):]
}

func TestBuildCommand_OptionFlags(t *testing.T) {
	t.Parallel()
	mode := shared.PermissionModeAcceptEdits
	sources := []string{"--setting-sources", ""}

	tests := []struct {
		name    string
		options *shared.Options
		want    []string // before the trailing --setting-sources ""
	}{
		{
			name:    "allowed tools joined with commas",
			options: &shared.Options{AllowedTools: []string{"Read", "Write", "Bash(ls:*)"}},
			want:    []string{"--allowed-tools", "Read,Write,Bash(ls:*)"},
		},
		{
			name:    "disallowed tools",
			options: &shared.Options{DisallowedTools: []string{"Bash", "WebFetch"}},
			want:    []string{"--disallowed-tools", "Bash,WebFetch"},
		},
		{
			name:    "tools list",
			options: &shared.Options{Tools: []string{"Read", "Edit"}},
			want:    []string{"--tools", "Read,Edit"},
		},
		{
			name:    "empty tools list disables all tools",
			options: &shared.Options{Tools: []string{}},
			want:    []string{"--tools", ""},
		},
		{
			name:    "tools preset serialised as JSON",
			options: &shared.Options{Tools: shared.ToolsPreset{Type: "preset", Preset: "claude_code"}},
			want:    []string{"--tools", `{"type":"preset","preset":"claude_code"}`},
		},
		{
			name:    "tools of an unsupported type is ignored",
			options: &shared.Options{Tools: 42},
			want:    []string{},
		},
		{
			name:    "system prompt",
			options: &shared.Options{SystemPrompt: ptr("be terse")},
			want:    []string{"--system-prompt", "be terse"},
		},
		{
			name:    "empty system prompt is still passed",
			options: &shared.Options{SystemPrompt: ptr("")},
			want:    []string{"--system-prompt", ""},
		},
		{
			name:    "append system prompt",
			options: &shared.Options{AppendSystemPrompt: ptr("and cite sources")},
			want:    []string{"--append-system-prompt", "and cite sources"},
		},
		{
			name:    "model and fallback model",
			options: &shared.Options{Model: ptr("opus"), FallbackModel: ptr("sonnet")},
			want:    []string{"--model", "opus", "--fallback-model", "sonnet"},
		},
		{
			name:    "max budget formatted to cents",
			options: &shared.Options{MaxBudgetUSD: ptr(1.5)},
			want:    []string{"--max-budget-usd", "1.50"},
		},
		{
			name:    "options with no CLI flag",
			options: &shared.Options{MaxThinkingTokens: 4000, User: ptr("u"), MaxBufferSize: ptr(10), Cwd: ptr("/w"), EnableFileCheckpointing: true, ExtraEnv: map[string]string{"A": "b"}, CLIPath: ptr("/x")},
			want:    []string{},
		},
		{
			name:    "permission mode and prompt tool",
			options: &shared.Options{PermissionMode: &mode, PermissionPromptToolName: ptr("mcp__auth__ask")},
			want:    []string{"--permission-mode", "acceptEdits", "--permission-prompt-tool", "mcp__auth__ask"},
		},
		{
			name:    "continue, resume, max turns, settings, fork",
			options: &shared.Options{ContinueConversation: true, Resume: ptr("sess-1"), MaxTurns: 7, Settings: ptr("/etc/settings.json"), ForkSession: true},
			want:    []string{"--continue", "--resume", "sess-1", "--max-turns", "7", "--settings", "/etc/settings.json", "--fork-session"},
		},
		{
			name:    "zero and negative max turns are omitted",
			options: &shared.Options{MaxTurns: -1},
			want:    []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := optionArgs(t, tt.options)
			want := append(append([]string{}, tt.want...), sources...)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("option args = %q\nwant         %q", got, want)
			}
		})
	}
}

func TestBuildCommand_FlagsAfterSettingSources(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		options *shared.Options
		want    []string
	}{
		{
			name:    "setting sources joined",
			options: &shared.Options{SettingSources: []shared.SettingSource{shared.SettingSourceUser, shared.SettingSourceProject, shared.SettingSourceLocal}},
			want:    []string{"--setting-sources", "user,project,local"},
		},
		{
			name:    "include partial messages",
			options: &shared.Options{IncludePartialMessages: true},
			want:    []string{"--setting-sources", "", "--include-partial-messages"},
		},
		{
			name:    "add dirs repeat the flag",
			options: &shared.Options{AddDirs: []string{"/a", "/b c"}},
			want:    []string{"--setting-sources", "", "--add-dir", "/a", "--add-dir", "/b c"},
		},
		{
			name: "only local plugins become plugin dirs",
			options: &shared.Options{Plugins: []shared.SdkPluginConfig{
				{Type: shared.SdkPluginTypeLocal, Path: "/p/one"},
				{Type: "remote", Path: "/p/ignored"},
				{Type: shared.SdkPluginTypeLocal, Path: "/p/two"},
			}},
			want: []string{"--setting-sources", "", "--plugin-dir", "/p/one", "--plugin-dir", "/p/two"},
		},
		{
			name:    "betas joined",
			options: &shared.Options{Betas: []shared.SdkBeta{shared.SdkBetaContext1M, "other-beta"}},
			want:    []string{"--setting-sources", "", "--betas", "context-1m-2025-08-07,other-beta"},
		},
		{
			name:    "boolean extra flag",
			options: &shared.Options{ExtraArgs: map[string]*string{"debug": nil}},
			want:    []string{"--setting-sources", "", "--debug"},
		},
		{
			name:    "extra flag with value",
			options: &shared.Options{ExtraArgs: map[string]*string{"mcp-config": ptr("/tmp/mcp.json")}},
			want:    []string{"--setting-sources", "", "--mcp-config", "/tmp/mcp.json"},
		},
		{
			name:    "mcp servers produce no flag here",
			options: &shared.Options{McpServers: map[string]shared.McpServerConfig{"s": &shared.McpStdioServerConfig{Command: "x"}}},
			want:    []string{"--setting-sources", ""},
		},
		{
			name:    "output format schema",
			options: &shared.Options{OutputFormat: &shared.OutputFormat{Type: "json_schema", Schema: map[string]any{"type": "object", "required": []string{"a"}}}},
			want:    []string{"--setting-sources", "", "--json-schema", `{"required":["a"],"type":"object"}`},
		},
		{
			name:    "output format without schema is omitted",
			options: &shared.Options{OutputFormat: &shared.OutputFormat{Type: "json_schema"}},
			want:    []string{"--setting-sources", ""},
		},
		{
			name:    "unserialisable schema is omitted",
			options: &shared.Options{OutputFormat: &shared.OutputFormat{Schema: map[string]any{"bad": make(chan int)}}},
			want:    []string{"--setting-sources", ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := optionArgs(t, tt.options)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("option args = %q\nwant         %q", got, tt.want)
			}
		})
	}
}

func TestBuildCommand_MultipleExtraArgs(t *testing.T) {
	t.Parallel()
	got := optionArgs(t, &shared.Options{ExtraArgs: map[string]*string{
		"debug":   nil,
		"profile": ptr("fast"),
		"empty":   ptr(""),
	}})
	if !reflect.DeepEqual(got[:2], []string{"--setting-sources", ""}) {
		t.Fatalf("args = %q, want --setting-sources first", got)
	}
	// Map iteration order is random, so compare flag -> value pairs.
	seen := map[string]string{}
	rest := got[2:]
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "--debug":
			seen["debug"] = "<bool>"
		case "--profile", "--empty":
			if i+1 >= len(rest) {
				t.Fatalf("flag %s has no value in %q", rest[i], rest)
			}
			seen[strings.TrimPrefix(rest[i], "--")] = rest[i+1]
			i++
		default:
			t.Fatalf("unexpected argument %q in %q", rest[i], rest)
		}
	}
	want := map[string]string{"debug": "<bool>", "profile": "fast", "empty": ""}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("extra args = %v, want %v", seen, want)
	}
	if len(rest) != 5 {
		t.Errorf("extra args occupy %d argv slots, want 5: %q", len(rest), rest)
	}
}

func TestBuildCommand_Agents(t *testing.T) {
	t.Parallel()
	got := optionArgs(t, &shared.Options{Agents: map[string]shared.AgentDefinition{
		"reviewer": {
			Description: "Reviews code",
			Prompt:      "You review.",
			Tools:       []string{"Read", "Grep"},
			Model:       shared.AgentModelSonnet,
		},
		"minimal": {Description: "d", Prompt: "p"},
	}})
	if len(got) != 4 || got[2] != "--agents" {
		t.Fatalf("args = %q, want [--setting-sources \"\" --agents <json>]", got)
	}

	var decoded map[string]map[string]any
	if err := json.Unmarshal([]byte(got[3]), &decoded); err != nil {
		t.Fatalf("--agents value is not JSON: %v\n%s", err, got[3])
	}
	want := map[string]map[string]any{
		"reviewer": {
			"description": "Reviews code",
			"prompt":      "You review.",
			"tools":       []any{"Read", "Grep"},
			"model":       "sonnet",
		},
		// Unset tools and model are omitted, not sent as null or "".
		"minimal": {"description": "d", "prompt": "p"},
	}
	if !reflect.DeepEqual(decoded, want) {
		t.Errorf("agents = %v\nwant     %v", decoded, want)
	}

	if got := optionArgs(t, &shared.Options{Agents: map[string]shared.AgentDefinition{}}); len(got) != 2 {
		t.Errorf("empty agents map produced args %q, want only --setting-sources", got)
	}
}

// settingsArg returns the single --settings value in args.
func settingsArg(t *testing.T, args []string) string {
	t.Helper()
	value, count := "", 0
	for i, a := range args {
		if a == "--settings" {
			if i+1 >= len(args) {
				t.Fatalf("--settings has no value: %q", args)
			}
			value = args[i+1]
			count++
		}
	}
	if count != 1 {
		t.Fatalf("got %d --settings flags, want exactly 1: %q", count, args)
	}
	return value
}

func TestBuildCommand_Sandbox(t *testing.T) {
	t.Parallel()
	sandbox := &shared.SandboxSettings{
		Enabled:                  true,
		AutoAllowBashIfSandboxed: true,
		ExcludedCommands:         []string{"docker"},
		Network:                  &shared.SandboxNetworkConfig{AllowLocalBinding: true, HTTPProxyPort: ptr(8080)},
		IgnoreViolations:         &shared.SandboxIgnoreViolations{File: []string{"/tmp/*"}},
	}
	wantSandbox := map[string]any{
		"enabled":                  true,
		"autoAllowBashIfSandboxed": true,
		"excludedCommands":         []any{"docker"},
		"network":                  map[string]any{"allowLocalBinding": true, "httpProxyPort": float64(8080)},
		"ignoreViolations":         map[string]any{"file": []any{"/tmp/*"}},
	}

	tests := []struct {
		name     string
		settings *string
		want     map[string]any
	}{
		{
			name: "sandbox alone",
			want: map[string]any{"sandbox": wantSandbox},
		},
		{
			name:     "merged into existing settings JSON",
			settings: ptr(`{"model":"opus","env":{"A":"1"}}`),
			want:     map[string]any{"model": "opus", "env": map[string]any{"A": "1"}, "sandbox": wantSandbox},
		},
		{
			name:     "sandbox option replaces a sandbox key in settings",
			settings: ptr(`{"sandbox":{"enabled":false},"keep":1}`),
			want:     map[string]any{"keep": float64(1), "sandbox": wantSandbox},
		},
		{
			name:     "settings that are not JSON are dropped",
			settings: ptr("/path/to/settings.json"),
			want:     map[string]any{"sandbox": wantSandbox},
		},
		{
			name:     "JSON null settings",
			settings: ptr("null"),
			want:     map[string]any{"sandbox": wantSandbox},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := optionArgs(t, &shared.Options{Settings: tt.settings, Sandbox: sandbox})
			var got map[string]any
			if err := json.Unmarshal([]byte(settingsArg(t, args)), &got); err != nil {
				t.Fatalf("--settings is not JSON: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("settings = %v\nwant       %v", got, tt.want)
			}
		})
	}
}

func TestBuildCommand_FlagOrder(t *testing.T) {
	t.Parallel()
	mode := shared.PermissionModePlan
	got := optionArgs(t, &shared.Options{
		AllowedTools:   []string{"Read"},
		Tools:          []string{"Read"},
		Model:          ptr("opus"),
		PermissionMode: &mode,
		MaxTurns:       3,
		Agents:         map[string]shared.AgentDefinition{"a": {Description: "d", Prompt: "p"}},
		AddDirs:        []string{"/d"},
		Plugins:        []shared.SdkPluginConfig{{Type: shared.SdkPluginTypeLocal, Path: "/p"}},
		Betas:          []shared.SdkBeta{shared.SdkBetaContext1M},
		Sandbox:        &shared.SandboxSettings{Enabled: true},
		OutputFormat:   &shared.OutputFormat{Schema: map[string]any{"type": "string"}},
		ExtraArgs:      map[string]*string{"debug": nil},
	})
	want := []string{
		"--allowed-tools", "Read",
		"--tools", "Read",
		"--model", "opus",
		"--permission-mode", "plan",
		"--max-turns", "3",
		"--setting-sources", "",
		"--agents", `{"a":{"description":"d","prompt":"p"}}`,
		"--add-dir", "/d",
		"--plugin-dir", "/p",
		"--betas", "context-1m-2025-08-07",
		"--settings", `{"sandbox":{"enabled":true}}`,
		"--json-schema", `{"type":"string"}`,
		"--debug",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("option args = %q\nwant         %q", got, want)
	}
}

func TestValidateNodeJS(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	err := ValidateNodeJS()
	nf := shared.AsCLINotFoundError(err)
	if nf == nil {
		t.Fatalf("err = %v (%T), want *CLINotFoundError", err, err)
	}
	if nf.Path != "node" {
		t.Errorf("Path = %q, want node", nf.Path)
	}
	if !strings.HasPrefix(err.Error(), "Node.js is required for Claude CLI but was not found.") ||
		!strings.HasSuffix(err.Error(), "npm install -g @anthropic-ai/claude-code: node") {
		t.Errorf("unexpected message %q", err.Error())
	}

	writeFile(t, filepath.Join(dir, "node"), "#!/bin/sh\n", 0o755)
	if err := ValidateNodeJS(); err != nil {
		t.Errorf("with node on PATH: %v", err)
	}
}

func TestValidateWorkingDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := writeFile(t, filepath.Join(dir, "file.txt"), "x", 0o644)
	missing := filepath.Join(dir, "nope")

	if err := ValidateWorkingDirectory(""); err != nil {
		t.Errorf("empty cwd: %v", err)
	}
	if err := ValidateWorkingDirectory(dir); err != nil {
		t.Errorf("existing dir: %v", err)
	}

	err := ValidateWorkingDirectory(missing)
	if !shared.IsConnectionError(err) {
		t.Fatalf("missing dir: err = %v (%T), want *ConnectionError", err, err)
	}
	if !strings.HasPrefix(err.Error(), "working directory does not exist: "+missing+": ") {
		t.Errorf("missing dir message = %q", err.Error())
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing dir error does not wrap os.ErrNotExist: %v", err)
	}

	err = ValidateWorkingDirectory(file)
	if !shared.IsConnectionError(err) {
		t.Fatalf("file: err = %v (%T), want *ConnectionError", err, err)
	}
	if want := "working directory path is not a directory: " + file; err.Error() != want {
		t.Errorf("file message = %q, want %q", err.Error(), want)
	}

	// A path through a regular file fails with ENOTDIR, which is neither
	// "does not exist" nor a usable directory.
	err = ValidateWorkingDirectory(filepath.Join(file, "child"))
	if err == nil {
		t.Fatal("path through a file: want error")
	}
	if shared.IsConnectionError(err) {
		t.Errorf("path through a file: got ConnectionError %v, want a plain stat error", err)
	}
	if !strings.HasPrefix(err.Error(), "failed to check working directory: ") {
		t.Errorf("path through a file message = %q", err.Error())
	}
}

func TestCheckCLIVersion(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("CLAUDE_AGENT_SDK_SKIP_VERSION_CHECK", "")

	warn := func(v string) string {
		return "Warning: Claude Code version " + v + " is unsupported in the Agent SDK. " +
			"Minimum required version is 2.0.76. Some features may not work correctly."
	}
	tests := []struct {
		name   string
		script string
		want   string
	}{
		{"older patch", `echo "2.0.75 (Claude Code)"`, warn("2.0.75")},
		{"older minor", `echo "1.9.99"`, warn("1.9.99")},
		{"older major with prefix text", `echo "claude v0.2.100 build"`, warn("0.2.100")},
		{"exact minimum", `echo "2.0.76 (Claude Code)"`, ""},
		{"newer patch", `echo "2.0.77"`, ""},
		{"newer minor compared numerically", `echo "2.1.0"`, ""},
		{"multi-digit component compared numerically", `echo "2.0.100"`, ""},
		{"newer major", `echo "10.0.0"`, ""},
		{"no version in output", `echo "development build"`, ""},
		{"two-part version is not a version", `echo "1.2"`, ""},
		{"empty output", `true`, ""},
		{"non-zero exit is ignored", `echo "1.0.0"; exit 3`, ""},
		{"version on stderr is ignored", `echo "1.0.0" >&2`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckCLIVersion(context.Background(), fakeCLI(t, tt.script))
			if got != tt.want {
				t.Errorf("warning = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckCLIVersion_PassesDashV(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("CLAUDE_AGENT_SDK_SKIP_VERSION_CHECK", "")
	// Reports an old version only for exactly `-v`, so a warning proves the argv.
	cli := fakeCLI(t, `if [ "$#" -eq 1 ] && [ "$1" = "-v" ]; then echo "1.0.0"; else echo "9.9.9"; fi`)
	if got := CheckCLIVersion(context.Background(), cli); !strings.Contains(got, "version 1.0.0 is unsupported") {
		t.Errorf("warning = %q, want one naming 1.0.0", got)
	}
}

func TestCheckCLIVersion_Skipped(t *testing.T) {
	skipOnWindows(t)
	marker := filepath.Join(t.TempDir(), "ran")
	cli := fakeCLI(t, `touch "`+marker+`"; echo "1.0.0"`)

	t.Setenv("CLAUDE_AGENT_SDK_SKIP_VERSION_CHECK", "1")
	if got := CheckCLIVersion(context.Background(), cli); got != "" {
		t.Errorf("warning = %q, want none when the check is skipped", got)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("CLI was executed despite the skip variable (stat err = %v)", err)
	}
}

func TestCheckCLIVersion_Failures(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("CLAUDE_AGENT_SDK_SKIP_VERSION_CHECK", "")

	if got := CheckCLIVersion(context.Background(), filepath.Join(t.TempDir(), "absent")); got != "" {
		t.Errorf("missing binary: warning = %q, want none", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := CheckCLIVersion(ctx, fakeCLI(t, `echo "1.0.0"`)); got != "" {
		t.Errorf("cancelled context: warning = %q, want none", got)
	}
}

func TestCompareVersionParts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		v1, v2 string
		want   int
	}{
		{"2.0.76", "2.0.76", 0},
		{"2.0.75", "2.0.76", -1},
		{"2.0.77", "2.0.76", 1},
		{"2.1.0", "2.0.76", 1},
		{"1.99.99", "2.0.0", -1},
		{"3.0.0", "2.99.99", 1},
		{"2.0.100", "2.0.76", 1},
		{"2.0.9", "2.0.10", -1},
		{"2.0", "2.0.0", 0},
		{"2", "2.0.1", -1},
		{"2.1", "2.0.5", 1},
		{"2.0.76.9", "2.0.76", 0},
		{"x.y.z", "0.0.0", 0},
		{"", "0.0.1", -1},
	}
	for _, tt := range tests {
		if got := compareVersionParts(tt.v1, tt.v2); got != tt.want {
			t.Errorf("compareVersionParts(%q, %q) = %d, want %d", tt.v1, tt.v2, got, tt.want)
		}
	}
}
