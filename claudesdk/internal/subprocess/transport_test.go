package subprocess

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/claudesdk/internal/control"
	"github.com/jdpedrie/psmith/claudesdk/internal/shared"
)

// guard bounds every wait so a broken transport fails the test instead of
// hanging it. It never fires on a passing run.
const guard = 20 * time.Second

func fakeOptions(t *testing.T, mode string) *shared.Options {
	t.Helper()
	o := shared.NewOptions()
	o.ExtraEnv[fakeModeEnv] = mode
	// Under `go test -cover` every child writes coverage data at exit and
	// complains on stderr when two of them collide in the shared directory.
	// A private directory keeps stderr to what the fake itself prints.
	o.ExtraEnv["GOCOVERDIR"] = t.TempDir()
	return o
}

type session struct {
	t    *testing.T
	tr   *Transport
	msgs <-chan shared.Message
	errs <-chan error
}

func start(t *testing.T, ctx context.Context, tr *Transport) *session {
	t.Helper()
	if err := tr.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	msgs, errs := tr.ReceiveMessages(ctx)
	return &session{t: t, tr: tr, msgs: msgs, errs: errs}
}

func (s *session) next() shared.Message {
	s.t.Helper()
	select {
	case m, ok := <-s.msgs:
		if !ok {
			s.t.Fatal("message channel closed while a message was expected")
		}
		return m
	case <-time.After(guard):
		s.t.Fatal("no message arrived")
	}
	return nil
}

func (s *session) system(subtype string) map[string]any {
	s.t.Helper()
	m := s.next()
	sys, ok := m.(*shared.SystemMessage)
	if !ok || sys.Subtype != subtype {
		s.t.Fatalf("got %T %+v, want system/%s", m, m, subtype)
	}
	return sys.Data
}

func (s *session) text() string {
	s.t.Helper()
	m := s.next()
	a, ok := m.(*shared.AssistantMessage)
	if !ok || len(a.Content) != 1 {
		s.t.Fatalf("got %T %+v, want an assistant message with one block", m, m)
	}
	return a.Content[0].(*shared.TextBlock).Text
}

func (s *session) result() {
	s.t.Helper()
	if m, ok := s.next().(*shared.ResultMessage); !ok || m.SessionID != "fake-session" {
		s.t.Fatalf("want the fake result message, got %+v", m)
	}
}

func (s *session) closed() {
	s.t.Helper()
	select {
	case m, ok := <-s.msgs:
		if ok {
			s.t.Fatalf("unexpected message %+v, want channel closed", m)
		}
	case <-time.After(guard):
		s.t.Fatal("message channel never closed")
	}
}

func (s *session) send(content string) {
	s.t.Helper()
	err := s.tr.SendMessage(context.Background(), shared.StreamMessage{
		Type:    "user",
		Message: map[string]any{"role": "user", "content": content},
	})
	if err != nil {
		s.t.Fatalf("SendMessage(%q): %v", content, err)
	}
}

func argStrings(t *testing.T, init map[string]any) []string {
	t.Helper()
	var out []string
	for _, a := range init["args"].([]any) {
		out = append(out, a.(string))
	}
	return out
}

func flagValue(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func TestStreaming_RoundTripAndLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	opts := fakeOptions(t, "echo")
	opts.ExtraEnv["FAKE_EXTRA"] = "from-options"
	model := "opus"
	opts.Model = &model
	tr := New(os.Args[0], opts, false, "sdk-go-client")

	if tr.IsConnected() {
		t.Fatal("connected before Connect")
	}
	s := start(t, ctx, tr)
	if !tr.IsConnected() {
		t.Fatal("not connected after Connect")
	}
	if err := tr.Connect(ctx); err == nil || !strings.Contains(err.Error(), "already connected") {
		t.Errorf("second Connect err=%v", err)
	}

	init := s.system("init")
	args := argStrings(t, init)
	wantPrefix := []string{"--output-format", "stream-json", "--verbose", "--input-format", "stream-json"}
	if len(args) < 5 || !reflect.DeepEqual(args[:5], wantPrefix) {
		t.Errorf("args=%v, want prefix %v", args, wantPrefix)
	}
	if v, _ := flagValue(args, "--model"); v != "opus" {
		t.Errorf("--model=%q in %v", v, args)
	}
	if _, ok := flagValue(args, "--mcp-config"); ok {
		t.Errorf("--mcp-config passed with no MCP servers: %v", args)
	}
	if init["entrypoint"] != "sdk-go-client" || init["extra"] != "from-options" {
		t.Errorf("child env: %+v", init)
	}

	s.send("hello")
	if got := s.text(); got != "echo: hello" {
		t.Errorf("text=%q", got)
	}
	s.result()
	// Streaming mode keeps stdin open across turns.
	s.send("again")
	if got := s.text(); got != "echo: again" {
		t.Errorf("text=%q", got)
	}
	s.result()

	stderrPath := tr.stderr.Name()
	if _, err := os.Stat(stderrPath); err != nil {
		t.Errorf("stderr isolation file missing while connected: %v", err)
	}

	if err := tr.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	s.closed()
	if tr.IsConnected() {
		t.Error("still connected after Close")
	}
	if _, err := os.Stat(stderrPath); !os.IsNotExist(err) {
		t.Errorf("stderr file not removed on Close: %v", err)
	}
	stats := tr.GetValidator().GetStats()
	if !stats.HasResult || !stats.StreamEnded {
		t.Errorf("validator stats=%+v, want result seen and stream ended", stats)
	}
	if err := tr.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestNotConnected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr := New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client")
	m := "x"

	for name, err := range map[string]error{
		"SendMessage":       tr.SendMessage(ctx, shared.StreamMessage{Type: "user"}),
		"Interrupt":         tr.Interrupt(ctx),
		"SetModel":          tr.SetModel(ctx, &m),
		"SetPermissionMode": tr.SetPermissionMode(ctx, "plan"),
		"RewindFiles":       tr.RewindFiles(ctx, "u1"),
	} {
		if err == nil || !strings.Contains(err.Error(), "not connected") && !strings.Contains(err.Error(), "not running") {
			t.Errorf("%s on a fresh transport: err=%v", name, err)
		}
	}
	msgs, errs := tr.ReceiveMessages(ctx)
	if _, ok := <-msgs; ok {
		t.Error("message channel open on a fresh transport")
	}
	if _, ok := <-errs; ok {
		t.Error("error channel open on a fresh transport")
	}
	if err := tr.Close(); err != nil {
		t.Errorf("Close on a fresh transport: %v", err)
	}

	// Connected in streaming mode but with no protocol: the control calls
	// must refuse rather than dereference nil.
	tr.connected = true
	for name, err := range map[string]error{
		"SetModel":          tr.SetModel(ctx, &m),
		"SetPermissionMode": tr.SetPermissionMode(ctx, "plan"),
		"RewindFiles":       tr.RewindFiles(ctx, "u1"),
	} {
		if err == nil || !strings.Contains(err.Error(), "control protocol not initialized") {
			t.Errorf("%s without protocol: err=%v", name, err)
		}
	}
	tr.connected = false
}

func TestOneShot_PromptArgument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr := NewWithPrompt(os.Args[0], fakeOptions(t, "prompt"), "what is 2+2")
	s := start(t, ctx, tr)

	// The prompt already travelled as an argument; nothing goes over stdin.
	if tr.stdin != nil {
		t.Error("stdin pipe created for a prompt-argument query")
	}
	if err := tr.SendMessage(ctx, shared.StreamMessage{Type: "user"}); err != nil {
		t.Errorf("SendMessage should be a no-op, got %v", err)
	}

	init := s.system("init")
	args := argStrings(t, init)
	want := []string{"--output-format", "stream-json", "--verbose", "--print", "what is 2+2"}
	if len(args) < 5 || !reflect.DeepEqual(args[:5], want) {
		t.Errorf("args=%v, want prefix %v", args, want)
	}
	if init["entrypoint"] != "sdk-go" {
		t.Errorf("entrypoint=%v", init["entrypoint"])
	}
	if got := s.text(); got != "answer to: what is 2+2" {
		t.Errorf("text=%q", got)
	}
	s.result()
	s.closed()

	m := "x"
	for name, err := range map[string]error{
		"SetModel":          tr.SetModel(ctx, &m),
		"SetPermissionMode": tr.SetPermissionMode(ctx, "plan"),
		"RewindFiles":       tr.RewindFiles(ctx, "u1"),
	} {
		if err == nil || !strings.Contains(err.Error(), name+" not available in one-shot mode") {
			t.Errorf("%s in one-shot mode: err=%v", name, err)
		}
	}
	if err := tr.Close(); err != nil {
		t.Errorf("Close after the child exited on its own: %v", err)
	}
}

func TestOneShot_StdinClosesAfterTheMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr := New(os.Args[0], fakeOptions(t, "echo"), true, "sdk-go")
	s := start(t, ctx, tr)

	args := argStrings(t, s.system("init"))
	if len(args) < 4 || args[3] != "--print" {
		t.Errorf("args=%v, want --print in one-shot mode", args)
	}
	s.send("only")
	if got := s.text(); got != "echo: only" {
		t.Errorf("text=%q", got)
	}
	s.result()
	// The child only exits on stdin EOF, so a closed channel proves the
	// transport closed stdin after the one message.
	s.closed()

	err := tr.SendMessage(ctx, shared.StreamMessage{Type: "user"})
	if err == nil || !strings.Contains(err.Error(), "stdin closed") {
		t.Errorf("second SendMessage err=%v", err)
	}
}

func TestSendMessage_Errors(t *testing.T) {
	t.Parallel()
	tr := New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client")
	s := start(t, context.Background(), tr)
	s.system("init")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tr.SendMessage(cancelled, shared.StreamMessage{Type: "user"}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: err=%v", err)
	}
	err := tr.SendMessage(context.Background(), shared.StreamMessage{Type: "user", Message: make(chan int)})
	if err == nil || !strings.Contains(err.Error(), "failed to marshal message") {
		t.Errorf("unmarshalable message: err=%v", err)
	}
	// Neither failure reached the child or broke the session.
	s.send("still fine")
	if got := s.text(); got != "echo: still fine" {
		t.Errorf("text=%q", got)
	}
}

func TestControlRequests_RoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr := New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client")
	s := start(t, ctx, tr)
	s.system("init")

	model := "haiku"
	if err := tr.SetModel(ctx, &model); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	// With nothing that needs a handshake configured, set_model is the first
	// control request the CLI sees: no initialize precedes it.
	req := s.system("saw_control")["request"].(map[string]any)
	if req["subtype"] != "set_model" || req["model"] != "haiku" {
		t.Errorf("request=%v", req)
	}

	if err := tr.SetPermissionMode(ctx, "plan"); err != nil {
		t.Fatalf("SetPermissionMode: %v", err)
	}
	req = s.system("saw_control")["request"].(map[string]any)
	if req["subtype"] != "set_permission_mode" || req["mode"] != "plan" {
		t.Errorf("request=%v", req)
	}

	err := tr.SetPermissionMode(ctx, "reject")
	if err == nil || !strings.Contains(err.Error(), "bad mode") {
		t.Errorf("CLI error response not surfaced: %v", err)
	}
	s.system("saw_control")

	if err := tr.RewindFiles(ctx, "user-msg-7"); err != nil {
		t.Fatalf("RewindFiles: %v", err)
	}
	req = s.system("saw_control")["request"].(map[string]any)
	if req["subtype"] != "rewind_files" || req["user_message_id"] != "user-msg-7" {
		t.Errorf("request=%v", req)
	}
}

type fakeMcpServer struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeMcpServer) Name() string    { return "calc" }
func (f *fakeMcpServer) Version() string { return "1.0.0" }
func (f *fakeMcpServer) ListTools(context.Context) ([]shared.McpToolDefinition, error) {
	return nil, nil
}
func (f *fakeMcpServer) CallTool(_ context.Context, name string, args map[string]any) (*shared.McpToolResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%s(%v,%v)", name, args["a"], args["b"]))
	return &shared.McpToolResult{Content: []shared.McpContent{{Type: "text", Text: "3"}}}, nil
}

func TestHandshake_WiresPermissionHooksAndSdkMcp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	opts := fakeOptions(t, "echo")
	opts.EnableFileCheckpointing = true
	keep := "kept"
	opts.ExtraArgs["debug-to"] = &keep

	opts.CanUseTool = func(_ context.Context, tool string, input map[string]any, permCtx any) (any, error) {
		if _, ok := permCtx.(control.ToolPermissionContext); !ok {
			return nil, fmt.Errorf("permCtx is %T", permCtx)
		}
		switch input["command"] {
		case "ls":
			allow := control.NewPermissionResultAllow()
			allow.UpdatedInput = map[string]any{"command": tool + ":ls -la"}
			return allow, nil
		case "rm":
			return control.NewPermissionResultDeny("too dangerous"), nil
		case "weird":
			return "not a permission result", nil
		default:
			return nil, errors.New("callback exploded")
		}
	}

	type hookCall struct {
		input     any
		toolUseID string
	}
	hookCalls := make(chan hookCall, 1)
	opts.Hooks = map[control.HookEvent][]control.HookMatcher{
		control.HookEventPreToolUse: {{
			Matcher: "Bash",
			Hooks: []control.HookCallback{func(_ context.Context, input any, id *string, _ control.HookContext) (control.HookJSONOutput, error) {
				hookCalls <- hookCall{input, *id}
				decision := "block"
				return control.HookJSONOutput{Decision: &decision}, nil
			}},
		}},
	}

	mcp := &fakeMcpServer{}
	opts.McpServers["calc"] = &shared.McpSdkServerConfig{Type: shared.McpServerTypeSdk, Name: "calc", Instance: mcp}
	opts.McpServers["ext"] = &shared.McpStdioServerConfig{Type: shared.McpServerTypeStdio, Command: "ext-server"}

	tr := New(os.Args[0], opts, false, "sdk-go-client")
	s := start(t, ctx, tr)

	init := s.system("init")
	if init["checkpointing"] != "true" {
		t.Errorf("checkpointing env=%v", init["checkpointing"])
	}
	args := argStrings(t, init)
	if v, _ := flagValue(args, "--debug-to"); v != "kept" {
		t.Errorf("caller's extra arg lost when the MCP config was added: %v", args)
	}
	if _, ok := opts.ExtraArgs["mcp-config"]; ok {
		t.Error("Connect wrote mcp-config into the caller's ExtraArgs")
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(init["mcp_config"].(string)), &cfg); err != nil {
		t.Fatalf("mcp config the CLI read is not JSON: %v", err)
	}
	wantCfg := map[string]any{"mcpServers": map[string]any{
		// The Go instance stays in-process; the CLI only learns the name.
		"calc": map[string]any{"type": "sdk", "name": "calc"},
		"ext":  map[string]any{"type": "stdio", "command": "ext-server"},
	}}
	if !reflect.DeepEqual(cfg, wantCfg) {
		t.Errorf("mcp config=%v\nwant %v", cfg, wantCfg)
	}

	initReq := s.system("saw_control")["request"].(map[string]any)
	if initReq["subtype"] != "initialize" {
		t.Fatalf("first control request=%v, want initialize", initReq)
	}
	matchers := initReq["hooks"].(map[string]any)["PreToolUse"].([]any)
	if len(matchers) != 1 || matchers[0].(map[string]any)["matcher"] != "Bash" {
		t.Errorf("hooks config=%v", initReq["hooks"])
	}

	respFor := func(content string) map[string]any {
		t.Helper()
		s.send(content)
		return s.system("saw_response")["response"].(map[string]any)
	}

	resp := respFor("permission:ls")
	if resp["request_id"] != "cli-perm" || resp["subtype"] != "success" {
		t.Errorf("allow response envelope=%v", resp)
	}
	body := resp["response"].(map[string]any)
	if body["behavior"] != "allow" || body["updatedInput"].(map[string]any)["command"] != "Bash:ls -la" {
		t.Errorf("allow body=%v", body)
	}

	body = respFor("permission:rm")["response"].(map[string]any)
	if body["behavior"] != "deny" || body["message"] != "too dangerous" {
		t.Errorf("deny body=%v", body)
	}

	body = respFor("permission:weird")["response"].(map[string]any)
	if body["behavior"] != "deny" || body["message"] != "invalid permission result type" {
		t.Errorf("a callback result of the wrong type must deny, got %v", body)
	}

	resp = respFor("permission:boom")
	if resp["subtype"] != "error" || !strings.Contains(resp["error"].(string), "callback exploded") {
		t.Errorf("callback error response=%v", resp)
	}

	resp = respFor("hook")
	if resp["request_id"] != "cli-hook" || resp["response"].(map[string]any)["decision"] != "block" {
		t.Errorf("hook response=%v", resp)
	}
	call := <-hookCalls
	in, ok := call.input.(*control.PreToolUseHookInput)
	if !ok || in.ToolName != "Bash" || in.SessionID != "s1" || call.toolUseID != "toolu_1" {
		t.Errorf("hook callback got %+v id=%q", call.input, call.toolUseID)
	}

	resp = respFor("mcp")
	rpc := resp["response"].(map[string]any)["mcp_response"].(map[string]any)
	content := rpc["result"].(map[string]any)["content"].([]any)
	if rpc["id"] != float64(7) || len(content) != 1 || content[0].(map[string]any)["text"] != "3" {
		t.Errorf("mcp response=%v", rpc)
	}
	mcp.mu.Lock()
	calls := mcp.calls
	mcp.mu.Unlock()
	if !reflect.DeepEqual(calls, []string{"add(1,2)"}) {
		t.Errorf("mcp server calls=%v", calls)
	}

	cfgPath := init["mcp_config_path"].(string)
	if _, err := os.Stat(cfgPath); err != nil {
		t.Errorf("mcp config file gone while connected: %v", err)
	}
	if err := tr.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Errorf("mcp config file not removed on Close: %v", err)
	}
}

func TestHandshake_Triggers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		configure func(*shared.Options)
		want      bool
	}{
		{"nothing configured", func(*shared.Options) {}, false},
		{"file checkpointing", func(o *shared.Options) { o.EnableFileCheckpointing = true }, true},
		{"permission callback", func(o *shared.Options) {
			o.CanUseTool = func(context.Context, string, map[string]any, any) (any, error) { return nil, nil }
		}, true},
		// Hooks of a type the protocol cannot use still force the handshake,
		// but must not be sent.
		{"hooks of the wrong type", func(o *shared.Options) { o.Hooks = "nonsense" }, true},
		{"external mcp server only", func(o *shared.Options) {
			o.McpServers["ext"] = &shared.McpStdioServerConfig{Type: shared.McpServerTypeStdio, Command: "x"}
		}, false},
		{"sdk mcp server without an instance", func(o *shared.Options) {
			o.McpServers["calc"] = &shared.McpSdkServerConfig{Type: shared.McpServerTypeSdk, Name: "calc"}
		}, false},
		{"sdk mcp server", func(o *shared.Options) {
			o.McpServers["calc"] = &shared.McpSdkServerConfig{Type: shared.McpServerTypeSdk, Name: "calc", Instance: &fakeMcpServer{}}
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := fakeOptions(t, "echo")
			tc.configure(opts)
			tr := New(os.Args[0], opts, false, "sdk-go-client")
			s := start(t, context.Background(), tr)
			s.system("init")
			if tc.want {
				req := s.system("saw_control")["request"].(map[string]any)
				if req["subtype"] != "initialize" {
					t.Errorf("request=%v, want initialize", req)
				}
				if _, sent := req["hooks"]; sent {
					t.Errorf("hooks sent in %v", req)
				}
			}
			// Whatever arrives next is the echo, so no initialize was sent
			// when none was wanted.
			s.send("ping")
			if got := s.text(); got != "echo: ping" {
				t.Errorf("text=%q", got)
			}
		})
	}

	t.Run("nil options", func(t *testing.T) {
		t.Parallel()
		tr := New("unused", nil, false, "sdk-go-client")
		if tr.needsProtocolHandshake() || tr.hasSdkMcpServers() || len(tr.buildProtocolOptions()) != 0 {
			t.Error("nil options must configure nothing")
		}
		opts, err := tr.prepareMcpConfig()
		if opts != nil || err != nil {
			t.Errorf("prepareMcpConfig=%v, %v", opts, err)
		}
		env := tr.buildEnvironment()
		if env[len(env)-1] != "CLAUDE_CODE_ENTRYPOINT=sdk-go-client" {
			t.Errorf("env tail=%q", env[len(env)-1])
		}
	})
}

func TestHandshake_RejectedByCLI(t *testing.T) {
	t.Parallel()
	// The transport does not reap the child when the handshake fails, so the
	// context is what ends it.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := fakeOptions(t, "reject-init")
	opts.EnableFileCheckpointing = true
	tr := New(os.Args[0], opts, false, "sdk-go-client")

	err := tr.Connect(ctx)
	if err == nil || !strings.Contains(err.Error(), "failed to initialize control protocol") || !strings.Contains(err.Error(), "init refused") {
		t.Fatalf("Connect err=%v", err)
	}
	if tr.IsConnected() {
		t.Error("connected after a failed handshake")
	}
	if tr.stderr != nil || tr.stdout != nil {
		t.Error("pipes and temp files not cleaned up after a failed handshake")
	}
}

type unmarshalableServer struct {
	Ch chan int `json:"ch"`
}

func (unmarshalableServer) GetType() shared.McpServerType { return shared.McpServerTypeStdio }

func TestConnect_Failures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("missing binary", func(t *testing.T) {
		t.Parallel()
		tr := New(filepath.Join(t.TempDir(), "no-such-claude"), fakeOptions(t, "echo"), false, "sdk-go-client")
		err := tr.Connect(ctx)
		if !shared.IsConnectionError(err) || !strings.Contains(err.Error(), "failed to start Claude CLI") {
			t.Fatalf("err=%v, want a ConnectionError", err)
		}
		if tr.IsConnected() || tr.stderr != nil || tr.cmd != nil {
			t.Error("state left behind after a failed start")
		}
	})

	t.Run("working directory does not exist", func(t *testing.T) {
		t.Parallel()
		opts := fakeOptions(t, "echo")
		dir := filepath.Join(t.TempDir(), "missing")
		opts.Cwd = &dir
		err := New(os.Args[0], opts, false, "sdk-go-client").Connect(ctx)
		if !shared.IsConnectionError(err) || !strings.Contains(err.Error(), "working directory does not exist") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("mcp config cannot be serialized", func(t *testing.T) {
		t.Parallel()
		opts := fakeOptions(t, "echo")
		opts.McpServers["bad"] = unmarshalableServer{}
		tr := New(os.Args[0], opts, false, "sdk-go-client")
		err := tr.Connect(ctx)
		if err == nil || !strings.Contains(err.Error(), "failed to generate MCP config file") {
			t.Fatalf("err=%v", err)
		}
		if tr.mcpConfigFile != nil {
			t.Error("config file recorded despite the failure")
		}
	})

	t.Run("context already cancelled", func(t *testing.T) {
		t.Parallel()
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		err := New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client").Connect(cancelled)
		if !shared.IsConnectionError(err) || !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v, want a ConnectionError wrapping context.Canceled", err)
		}
	})
}

func TestConnect_RunsInTheConfiguredDirectory(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := fakeOptions(t, "echo")
	opts.Cwd = &dir
	// A nil ExtraArgs map must not stop the MCP config flag being added.
	opts.ExtraArgs = nil
	opts.McpServers["ext"] = &shared.McpStdioServerConfig{Type: shared.McpServerTypeStdio, Command: "x"}
	s := start(t, context.Background(), New(os.Args[0], opts, false, "sdk-go-client"))

	init := s.system("init")
	got, err := filepath.EvalSymlinks(init["cwd"].(string))
	if err != nil || got != dir {
		t.Errorf("child cwd=%q (%v), want %q", got, err, dir)
	}
	if _, ok := flagValue(argStrings(t, init), "--mcp-config"); !ok {
		t.Errorf("--mcp-config missing: %v", init["args"])
	}
	if opts.ExtraArgs != nil {
		t.Error("Connect replaced the caller's nil ExtraArgs")
	}
}

func TestStdout_ParseErrorsDoNotEndTheStream(t *testing.T) {
	t.Parallel()
	s := start(t, context.Background(), New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client"))
	s.system("init")

	s.send("badline")
	select {
	case err := <-s.errs:
		if !shared.IsMessageParseError(err) {
			t.Errorf("err=%v (%T), want a MessageParseError", err, err)
		}
	case <-time.After(guard):
		t.Fatal("parse error never reported")
	}
	if got := s.text(); got != "badline" {
		t.Errorf("message after the bad line=%q", got)
	}
}

func TestStdout_SkipsBlankAndUnknownLines(t *testing.T) {
	t.Parallel()
	s := start(t, context.Background(), New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client"))
	s.system("init")
	s.send("noise")
	if got := s.text(); got != "noise" {
		t.Errorf("text=%q", got)
	}
}

// bufio.Scanner's default 64KB token limit would truncate the stream at the
// first large tool result.
func TestStdout_LinesLargerThanTheDefaultScannerLimit(t *testing.T) {
	t.Parallel()
	s := start(t, context.Background(), New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client"))
	s.system("init")
	s.send("big")
	if got := s.text(); len(got) != 200_000 {
		t.Errorf("len(text)=%d, want 200000", len(got))
	}
}

func TestChildCrash_ClosesTheStream(t *testing.T) {
	t.Parallel()
	var stderr syncBuffer
	opts := fakeOptions(t, "echo")
	opts.DebugWriter = &stderr
	tr := New(os.Args[0], opts, false, "sdk-go-client")
	s := start(t, context.Background(), tr)
	s.system("init")
	s.send("crash")
	s.closed()
	if _, ok := <-s.errs; ok {
		t.Error("error channel not closed after the child died")
	}
	// The pipe's reader is gone, so the write fails instead of blocking.
	err := tr.SendMessage(context.Background(), shared.StreamMessage{Type: "user"})
	if err == nil || !strings.Contains(err.Error(), "failed to write message") {
		t.Errorf("SendMessage to a dead child: err=%v", err)
	}
	_ = tr.Close()
	if got := stderr.String(); got != "fatal: boom\n" {
		t.Errorf("DebugWriter got %q", got)
	}
	if tr.stderr != nil {
		t.Error("stderr temp file created despite a DebugWriter")
	}
}

func TestChildExitsBeforeAnyInput(t *testing.T) {
	t.Parallel()
	s := start(t, context.Background(), New(os.Args[0], fakeOptions(t, "crash"), false, "sdk-go-client"))
	s.system("init")
	s.closed()
}

func TestContextCancel_KillsTheChild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tr := New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client")
	s := start(t, ctx, tr)
	s.system("init")
	cancel()
	// The echo child never exits on its own while stdin is open.
	for {
		select {
		case _, ok := <-s.msgs:
			if !ok {
				if err := tr.Close(); err != nil {
					t.Errorf("Close after the context killed the child: %v", err)
				}
				return
			}
		case <-time.After(guard):
			t.Fatal("stream still open after the context was cancelled")
		}
	}
}

func TestInterrupt_SignalsTheChild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr := New(os.Args[0], fakeOptions(t, "sigint"), false, "sdk-go-client")
	s := start(t, ctx, tr)
	// The child installs its handler before it prints init.
	s.system("init")
	if err := tr.Interrupt(ctx); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	s.system("interrupted")
	// It survived the signal and still serves the session.
	s.send("after")
	if got := s.text(); got != "echo: after" {
		t.Errorf("text=%q", got)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestStderrCallback(t *testing.T) {
	t.Parallel()
	lines := make(chan string, 8)
	opts := fakeOptions(t, "echo")
	// The callback wins over a DebugWriter when both are set.
	var debug syncBuffer
	opts.DebugWriter = &debug
	opts.StderrCallback = func(line string) {
		lines <- line
		if line == "warn one" {
			panic("callback bug")
		}
	}
	tr := New(os.Args[0], opts, false, "sdk-go-client")
	s := start(t, context.Background(), tr)
	s.system("init")
	s.send("stderr")

	// Trailing whitespace is stripped, blank lines are dropped, and a
	// panicking callback does not stop later lines.
	for _, want := range []string{"warn one", "warn two"} {
		select {
		case got := <-lines:
			if got != want {
				t.Errorf("line=%q, want %q", got, want)
			}
		case <-time.After(guard):
			t.Fatalf("stderr line %q never delivered", want)
		}
	}
	if got := s.text(); got != "stderr" {
		t.Errorf("text=%q", got)
	}
	if err := tr.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if debug.String() != "" {
		t.Errorf("DebugWriter received %q although a callback was set", debug.String())
	}
	if tr.stderrPipe != nil {
		t.Error("stderr pipe not released on Close")
	}
}

// Close cancels the transport's context before the stderr reader has
// necessarily caught up. Lines already written must still be delivered.
func TestStderrCallback_DeliversLinesWrittenBeforeClose(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var got []string
	opts := fakeOptions(t, "echo")
	opts.StderrCallback = func(line string) {
		if line == "warn one" {
			close(entered)
			<-release
		}
		mu.Lock()
		got = append(got, line)
		mu.Unlock()
	}
	tr := New(os.Args[0], opts, false, "sdk-go-client")
	s := start(t, context.Background(), tr)
	s.system("init")
	s.send("stderr")
	<-entered

	closed := make(chan error, 1)
	go func() { closed <- tr.Close() }()
	// Hold the reader on the first line until Close has cancelled.
	<-tr.ctx.Done()
	close(release)
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(guard):
		t.Fatal("Close never returned")
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(got, []string{"warn one", "warn two"}) {
		t.Errorf("stderr lines=%q", got)
	}
}

func TestCLIVersionWarning(t *testing.T) {
	t.Setenv(fakeVersionEnv, "1.0.0")

	t.Run("reported through the stderr callback", func(t *testing.T) {
		var got []string
		opts := fakeOptions(t, "echo")
		opts.StderrCallback = func(line string) { got = append(got, line) }
		tr := New(os.Args[0], opts, false, "sdk-go-client")
		// The warning is emitted synchronously inside Connect, before the
		// stderr reader goroutine exists.
		if err := tr.Connect(context.Background()); err != nil {
			t.Fatal(err)
		}
		warned := len(got) == 1 && strings.Contains(got[0], "version 1.0.0 is unsupported")
		_ = tr.Close()
		if !warned {
			t.Errorf("callback lines=%q", got)
		}
	})

	t.Run("dropped without a callback", func(t *testing.T) {
		s := start(t, context.Background(), New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client"))
		s.system("init")
		s.send("ok")
		if got := s.text(); got != "echo: ok" {
			t.Errorf("an outdated CLI must still connect, text=%q", got)
		}
	})
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestProtocolAdapter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var buf bytes.Buffer
	pa := NewProtocolAdapter(&buf)
	if err := pa.Write(ctx, []byte("{\"a\":1}\n")); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "{\"a\":1}\n" {
		t.Errorf("wrote %q", buf.String())
	}

	// The protocol's own read loop must end at once: stdout is routed by the
	// transport instead.
	if _, ok := <-pa.Read(ctx); ok {
		t.Error("Read channel is open")
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := pa.Write(cancelled, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: err=%v", err)
	}

	boom := errors.New("pipe burst")
	if err := NewProtocolAdapter(failingWriter{boom}).Write(ctx, []byte("x")); !errors.Is(err, boom) {
		t.Errorf("write error not propagated: %v", err)
	}
	if err := NewProtocolAdapter(nil).Write(ctx, []byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("nil stdin: err=%v", err)
	}

	if err := pa.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pa.Write(ctx, []byte("late")); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("write after Close: err=%v", err)
	}
	if buf.String() != "{\"a\":1}\n" {
		t.Errorf("data written after Close: %q", buf.String())
	}
}

func TestIsProcessAlreadyFinishedError(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"os: process already finished":  true,
		"os: process already released":  true,
		"wait: no child processes":      true,
		"signal: killed":                true,
		"operation not permitted":       false,
		"exit status 1":                 false,
		"signal: terminated (whatever)": false,
	}
	for msg, want := range cases {
		if got := isProcessAlreadyFinishedError(errors.New(msg)); got != want {
			t.Errorf("%q: got %v, want %v", msg, got, want)
		}
	}
	if isProcessAlreadyFinishedError(nil) {
		t.Error("nil counted as already finished")
	}
	if err := (&Transport{}).terminateProcess(); err != nil {
		t.Errorf("terminateProcess with no process: %v", err)
	}
}

func TestClose_ConsumerStoppedReading(t *testing.T) {
	t.Parallel()
	tr := New(os.Args[0], fakeOptions(t, "echo"), false, "sdk-go-client")
	s := start(t, context.Background(), tr)
	s.system("init")
	// 50 messages against a 10-slot channel nobody drains: the stdout
	// goroutine ends up parked on the send.
	s.send("flood")
	for deadline := time.Now().Add(guard); len(tr.msgChan) < channelBufferSize; {
		if time.Now().After(deadline) {
			t.Fatal("message channel never filled")
		}
		time.Sleep(time.Millisecond)
	}

	closed := make(chan error, 1)
	go func() { closed <- tr.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(guard):
		t.Fatal("Close hung behind a full message channel")
	}
	n := 0
	for range s.msgs {
		n++
	}
	if n != channelBufferSize {
		t.Errorf("%d messages left after Close, want exactly the %d buffered", n, channelBufferSize)
	}
}

func TestClose_KillsAChildThatIgnoresEverything(t *testing.T) {
	t.Parallel()
	tr := New(os.Args[0], fakeOptions(t, "stubborn"), false, "sdk-go-client")
	tr.terminationTimeout = 20 * time.Millisecond
	s := start(t, context.Background(), tr)
	s.system("init")
	cmd := tr.cmd

	if err := tr.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.String() != "signal: killed" {
		t.Errorf("process state=%v, want killed", cmd.ProcessState)
	}
	s.closed()
}

// rawChild starts the fake CLI outside Connect so terminateProcess can be
// driven with a live context, which Close never gives it.
func rawChild(t *testing.T, mode string) (*Transport, io.WriteCloser) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fakeModeEnv+"="+mode, "GOCOVERDIR="+t.TempDir())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	// The init line is printed after the child's signal handlers are in place.
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatalf("fake CLI printed no init line: %v", err)
	}
	return &Transport{cmd: cmd, ctx: context.Background(), terminationTimeout: time.Minute}, stdin
}

func TestTerminateProcess(t *testing.T) {
	t.Parallel()

	t.Run("death by SIGTERM is not an error", func(t *testing.T) {
		t.Parallel()
		tr, _ := rawChild(t, "echo")
		if err := tr.terminateProcess(); err != nil {
			t.Errorf("err=%v", err)
		}
		if got := tr.cmd.ProcessState.String(); got != "signal: terminated" {
			t.Errorf("process state=%q", got)
		}
	})

	t.Run("clean exit on SIGTERM", func(t *testing.T) {
		t.Parallel()
		tr, _ := rawChild(t, "term-exit0")
		if err := tr.terminateProcess(); err != nil {
			t.Errorf("err=%v", err)
		}
		if !tr.cmd.ProcessState.Success() {
			t.Errorf("process state=%v", tr.cmd.ProcessState)
		}
	})

	t.Run("failing exit on SIGTERM is reported", func(t *testing.T) {
		t.Parallel()
		tr, _ := rawChild(t, "term-exit3")
		err := tr.terminateProcess()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
			t.Errorf("err=%v, want exit status 3", err)
		}
	})

	t.Run("SIGKILL after the grace period", func(t *testing.T) {
		t.Parallel()
		tr, _ := rawChild(t, "stubborn")
		tr.terminationTimeout = 20 * time.Millisecond
		if err := tr.terminateProcess(); err != nil {
			t.Errorf("err=%v", err)
		}
		if got := tr.cmd.ProcessState.String(); got != "signal: killed" {
			t.Errorf("process state=%q", got)
		}
	})

	t.Run("already reaped", func(t *testing.T) {
		t.Parallel()
		tr, stdin := rawChild(t, "echo")
		_ = stdin.Close()
		if err := tr.cmd.Wait(); err != nil {
			t.Fatalf("child did not exit cleanly on EOF: %v", err)
		}
		if err := tr.terminateProcess(); err != nil {
			t.Errorf("err=%v", err)
		}
	})
}
