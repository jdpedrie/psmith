package subprocess

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as the fake Claude CLI: a transport is pointed at
// os.Args[0] and selects a behaviour through fakeModeEnv in Options.ExtraEnv.
const (
	fakeModeEnv    = "CLAUDESDK_FAKE_CLI"
	fakeVersionEnv = "CLAUDESDK_FAKE_CLI_VERSION"
)

func TestMain(m *testing.M) {
	// The transport's version probe runs `<cli> -v` with the parent's
	// environment, so it must be answered before the mode switch. Without
	// this the probe would re-run the whole test suite recursively.
	if len(os.Args) == 2 && os.Args[1] == "-v" {
		v := os.Getenv(fakeVersionEnv)
		if v == "" {
			v = "99.0.0"
		}
		fmt.Printf("%s (Claude Code)\n", v)
		os.Exit(0)
	}
	if mode := os.Getenv(fakeModeEnv); mode != "" {
		os.Exit(runFakeCLI(mode, os.Args[1:]))
	}
	// Under -race every child would otherwise sleep a second at exit
	// waiting for late race reports, which eats into the transport's
	// timeouts. Only children read this; the parent's runtime is already up.
	_ = os.Setenv("GORACE", "atexit_sleep_ms=0")
	os.Exit(m.Run())
}

func fakeAssistant(text string) map[string]any {
	return map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"model":   "fake-model",
			"content": []any{map[string]any{"type": "text", "text": text}},
		},
	}
}

func fakeResult() map[string]any {
	return map[string]any{
		"type": "result", "subtype": "success", "duration_ms": 1, "duration_api_ms": 1,
		"is_error": false, "num_turns": 1, "session_id": "fake-session",
	}
}

func runFakeCLI(mode string, args []string) int {
	var mu sync.Mutex
	enc := json.NewEncoder(os.Stdout)
	emit := func(v any) {
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(v)
	}
	raw := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintln(os.Stdout, s)
	}

	if mode == "sigint" {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT)
		go func() {
			for range sig {
				emit(map[string]any{"type": "system", "subtype": "interrupted"})
			}
		}()
	}

	switch mode {
	case "term-exit0", "term-exit3":
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM)
		go func() {
			<-sig
			if mode == "term-exit3" {
				os.Exit(3)
			}
			os.Exit(0)
		}()
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
	}

	cwd, _ := os.Getwd()
	init := map[string]any{
		"type": "system", "subtype": "init",
		"args":          args,
		"cwd":           cwd,
		"entrypoint":    os.Getenv("CLAUDE_CODE_ENTRYPOINT"),
		"checkpointing": os.Getenv("CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING"),
		"extra":         os.Getenv("FAKE_EXTRA"),
	}
	for i, a := range args {
		if a == "--mcp-config" && i+1 < len(args) {
			b, _ := os.ReadFile(args[i+1])
			init["mcp_config_path"] = args[i+1]
			init["mcp_config"] = string(b)
		}
	}
	emit(init)

	switch mode {
	case "prompt":
		for i, a := range args {
			if a == "--print" && i+1 < len(args) {
				emit(fakeAssistant("answer to: " + args[i+1]))
			}
		}
		emit(fakeResult())
		return 0
	case "crash":
		fmt.Fprintln(os.Stderr, "fatal: boom")
		return 3
	case "stubborn":
		// Outlives both SIGTERM and stdin EOF; only SIGKILL ends it.
		for {
			time.Sleep(time.Hour)
		}
	}

	var hookCallbackID string
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var msg map[string]any
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			emit(map[string]any{"type": "system", "subtype": "bad_input", "line": sc.Text()})
			continue
		}
		switch msg["type"] {
		case "control_request":
			req, _ := msg["request"].(map[string]any)
			id, _ := msg["request_id"].(string)
			emit(map[string]any{"type": "system", "subtype": "saw_control", "request": req})
			resp := map[string]any{"subtype": "success", "request_id": id, "response": map[string]any{}}
			switch req["subtype"] {
			case "initialize":
				if mode == "reject-init" {
					resp = map[string]any{"subtype": "error", "request_id": id, "error": "init refused"}
					break
				}
				resp["response"] = map[string]any{"supported_commands": []string{"compact"}}
				if hooks, ok := req["hooks"].(map[string]any); ok {
					for _, matchers := range hooks {
						for _, m := range matchers.([]any) {
							for _, cb := range m.(map[string]any)["hookCallbackIds"].([]any) {
								hookCallbackID = cb.(string)
							}
						}
					}
				}
			case "set_permission_mode":
				if req["mode"] == "reject" {
					resp = map[string]any{"subtype": "error", "request_id": id, "error": "bad mode"}
				}
			}
			emit(map[string]any{"type": "control_response", "response": resp})
		case "control_response":
			emit(map[string]any{"type": "system", "subtype": "saw_response", "response": msg["response"]})
		default:
			content := ""
			if m, ok := msg["message"].(map[string]any); ok {
				content, _ = m["content"].(string)
			}
			switch {
			case strings.HasPrefix(content, "permission:"):
				emit(map[string]any{"type": "control_request", "request_id": "cli-perm", "request": map[string]any{
					"subtype": "can_use_tool", "tool_name": "Bash",
					"input": map[string]any{"command": strings.TrimPrefix(content, "permission:")},
				}})
			case content == "hook":
				emit(map[string]any{"type": "control_request", "request_id": "cli-hook", "request": map[string]any{
					"subtype": "hook_callback", "callback_id": hookCallbackID, "tool_use_id": "toolu_1",
					"input": map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "session_id": "s1"},
				}})
			case content == "mcp":
				emit(map[string]any{"type": "control_request", "request_id": "cli-mcp", "request": map[string]any{
					"subtype": "mcp_message", "server_name": "calc",
					"message": map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{
						"name": "add", "arguments": map[string]any{"a": 1, "b": 2},
					}},
				}})
			case content == "stderr":
				fmt.Fprint(os.Stderr, "warn one  \t\n\n   \nwarn two\r\n")
				emit(fakeAssistant(content))
			case content == "badline":
				raw(`{"type":"assistant"}`)
				emit(fakeAssistant(content))
			case content == "noise":
				raw("")
				raw(`{"type":"event_from_the_future","x":1}`)
				emit(fakeAssistant(content))
			case content == "big":
				emit(fakeAssistant(strings.Repeat("x", 200_000)))
			case content == "flood":
				for i := 0; i < 50; i++ {
					emit(fakeAssistant(fmt.Sprint(i)))
				}
			case content == "crash":
				fmt.Fprintln(os.Stderr, "fatal: boom")
				return 3
			default:
				emit(fakeAssistant("echo: " + content))
				emit(fakeResult())
			}
		}
	}
	return 0
}
