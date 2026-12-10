package claudesdk

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// These tests run the real subprocess transport against the test binary
// acting as the Claude CLI (see fakecli_test.go).

func fakeCLI(mode string) []Option {
	return []Option{WithCLIPath(os.Args[0]), WithEnvVar(fakeModeEnv, mode)}
}

func nextMessage(t *testing.T, it MessageIterator) Message {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), guard)
	defer cancel()
	msg, err := it.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	return msg
}

func nextSystem(t *testing.T, it MessageIterator, subtype string) map[string]any {
	t.Helper()
	msg := nextMessage(t, it)
	sys, ok := msg.(*SystemMessage)
	if !ok || sys.Subtype != subtype {
		t.Fatalf("got %T %+v, want system/%s", msg, msg, subtype)
	}
	return sys.Data
}

func nextText(t *testing.T, it MessageIterator) string {
	t.Helper()
	msg := nextMessage(t, it)
	a, ok := msg.(*AssistantMessage)
	if !ok || len(a.Content) != 1 {
		t.Fatalf("got %T %+v, want an assistant message", msg, msg)
	}
	return a.Content[0].(*TextBlock).Text
}

func TestQuery_EndToEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	it, err := Query(ctx, "what is 2+2", append(fakeCLI("prompt"), WithModel("opus"), WithMaxTurns(3))...)
	if err != nil {
		t.Fatal(err)
	}
	defer it.Close()

	init := nextSystem(t, it, "init")
	var args []string
	for _, a := range init["args"].([]any) {
		args = append(args, a.(string))
	}
	joined := strings.Join(args, " ")
	if !strings.HasPrefix(joined, "--output-format stream-json --verbose --print what is 2+2") ||
		!strings.Contains(joined, "--model opus") || !strings.Contains(joined, "--max-turns 3") {
		t.Errorf("argv=%q", joined)
	}
	if init["entrypoint"] != "sdk-go" {
		t.Errorf("entrypoint=%v", init["entrypoint"])
	}
	if got := nextText(t, it); got != "answer to: what is 2+2" {
		t.Errorf("text=%q", got)
	}
	res, ok := nextMessage(t, it).(*ResultMessage)
	if !ok || res.IsError || res.SessionID != "fake-session" {
		t.Errorf("result=%+v", res)
	}
	if _, err := it.Next(ctx); !errors.Is(err, ErrNoMoreMessages) {
		t.Errorf("after the result: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestQuery_MissingBinary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	it, err := Query(ctx, "hi", WithCLIPath(t.TempDir()+"/no-such-claude"))
	if err != nil {
		t.Fatalf("Query is lazy and should not fail up front: %v", err)
	}
	_, err = it.Next(ctx)
	if !IsConnectionError(err) {
		t.Errorf("err=%v, want a ConnectionError", err)
	}
}

func TestClient_EndToEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	type permCall struct {
		tool    string
		command any
	}
	perms := make(chan permCall, 1)
	hooks := make(chan string, 1)
	add := NewTool("add", "adds", nil, func(_ context.Context, args map[string]any) (*McpToolResult, error) {
		sum := args["a"].(float64) + args["b"].(float64)
		return &McpToolResult{Content: []McpContent{{Type: "text", Text: strings.Repeat("i", int(sum))}}}, nil
	})

	opts := append(fakeCLI("sigint"),
		WithCanUseTool(func(_ context.Context, tool string, input map[string]any, _ ToolPermissionContext) (PermissionResult, error) {
			perms <- permCall{tool, input["command"]}
			return NewPermissionResultDeny("not on my watch"), nil
		}),
		WithPreToolUseHook("Bash", func(_ context.Context, input any, _ *string, _ HookContext) (HookJSONOutput, error) {
			hooks <- input.(*PreToolUseHookInput).ToolName
			stop := false
			return HookJSONOutput{Continue: &stop}, nil
		}),
		WithSdkMcpServer("calc", CreateSDKMcpServer("calc", "1.0.0", add)),
	)

	err := WithClient(ctx, func(c Client) error {
		it := c.ReceiveResponse(ctx)
		if it == nil {
			t.Fatal("no response iterator on a connected client")
		}

		init := nextSystem(t, it, "init")
		args := init["args"].([]any)
		var joined []string
		for _, a := range args {
			joined = append(joined, a.(string))
		}
		argv := strings.Join(joined, " ")
		if init["entrypoint"] != "sdk-go-client" || !strings.Contains(argv, "--input-format stream-json") ||
			!strings.Contains(argv, "--permission-prompt-tool stdio") || !strings.Contains(argv, "--mcp-config ") {
			t.Errorf("entrypoint=%v argv=%q", init["entrypoint"], argv)
		}
		if req := nextSystem(t, it, "saw_control")["request"].(map[string]any); req["subtype"] != "initialize" {
			t.Errorf("handshake request=%v", req)
		}

		if err := c.Query(ctx, "hello"); err != nil {
			return err
		}
		if got := nextText(t, it); got != "echo: hello" {
			t.Errorf("text=%q", got)
		}
		if _, ok := nextMessage(t, it).(*ResultMessage); !ok {
			t.Error("no result after the echo")
		}

		if err := c.Query(ctx, "permission:rm -rf /"); err != nil {
			return err
		}
		body := nextSystem(t, it, "saw_response")["response"].(map[string]any)["response"].(map[string]any)
		if body["behavior"] != "deny" || body["message"] != "not on my watch" {
			t.Errorf("permission answer=%v", body)
		}
		if got := <-perms; got != (permCall{"Bash", "rm -rf /"}) {
			t.Errorf("permission callback saw %+v", got)
		}

		if err := c.Query(ctx, "hook"); err != nil {
			return err
		}
		body = nextSystem(t, it, "saw_response")["response"].(map[string]any)["response"].(map[string]any)
		if body["continue"] != false || <-hooks != "Bash" {
			t.Errorf("hook answer=%v", body)
		}

		if err := c.Query(ctx, "mcp"); err != nil {
			return err
		}
		rpc := nextSystem(t, it, "saw_response")["response"].(map[string]any)["response"].(map[string]any)["mcp_response"].(map[string]any)
		content := rpc["result"].(map[string]any)["content"].([]any)
		if !reflect.DeepEqual(content, []any{map[string]any{"type": "text", "text": "iii"}}) {
			t.Errorf("mcp tool result=%v", content)
		}

		model := "haiku"
		if err := c.SetModel(ctx, &model); err != nil {
			return err
		}
		if req := nextSystem(t, it, "saw_control")["request"].(map[string]any); req["subtype"] != "set_model" || req["model"] != "haiku" {
			t.Errorf("set_model request=%v", req)
		}
		if err := c.SetPermissionMode(ctx, PermissionModePlan); err != nil {
			return err
		}
		if req := nextSystem(t, it, "saw_control")["request"].(map[string]any); req["mode"] != "plan" {
			t.Errorf("set_permission_mode request=%v", req)
		}
		if err := c.RewindFiles(ctx, "uuid-3"); err != nil {
			return err
		}
		if req := nextSystem(t, it, "saw_control")["request"].(map[string]any); req["user_message_id"] != "uuid-3" {
			t.Errorf("rewind_files request=%v", req)
		}

		if err := c.Interrupt(ctx); err != nil {
			return err
		}
		nextSystem(t, it, "interrupted")

		if stats := c.GetStreamStats(); !stats.HasResult || stats.StreamEnded {
			t.Errorf("stats mid-session=%+v", stats)
		}
		if issues := c.GetStreamIssues(); len(issues) != 0 {
			t.Errorf("issues=%+v", issues)
		}
		return nil
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
}

func TestClient_ChildCrash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := NewClient(fakeCLI("echo")...)
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Disconnect()

	it := c.ReceiveResponse(ctx)
	nextSystem(t, it, "init")
	if err := c.Query(ctx, "crash"); err != nil {
		t.Fatal(err)
	}
	nctx, cancel := context.WithTimeout(ctx, guard)
	defer cancel()
	if msg, err := it.Next(nctx); msg != nil || !errors.Is(err, ErrNoMoreMessages) {
		t.Errorf("after the child died: %v, %v", msg, err)
	}
	select {
	case _, ok := <-c.ReceiveMessages(ctx):
		if ok {
			t.Error("message after the child died")
		}
	case <-time.After(guard):
		t.Fatal("message channel still open after the child died")
	}
}

func TestClient_ConnectWithMissingBinary(t *testing.T) {
	t.Parallel()
	c := NewClient(WithCLIPath(t.TempDir() + "/no-such-claude"))
	err := c.Connect(context.Background())
	if !IsConnectionError(err) {
		t.Fatalf("err=%v, want a ConnectionError", err)
	}
	wantErr(t, "Connect", err, "failed to connect transport")
	wantErr(t, "Query", c.Query(context.Background(), "x"), "client not connected")
}
