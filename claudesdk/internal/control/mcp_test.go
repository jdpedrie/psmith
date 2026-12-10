package control

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type toolCall struct {
	name string
	args map[string]any
}

type fakeMcpServer struct {
	tools    []McpToolDefinition
	listErr  error
	result   *McpToolResult
	callErr  error
	panicMsg string
	calls    chan toolCall
}

func newFakeMcpServer() *fakeMcpServer {
	return &fakeMcpServer{calls: make(chan toolCall, 8)}
}

func (s *fakeMcpServer) Name() string    { return "calc" }
func (s *fakeMcpServer) Version() string { return "1.2.3" }

func (s *fakeMcpServer) ListTools(context.Context) ([]McpToolDefinition, error) {
	return s.tools, s.listErr
}

func (s *fakeMcpServer) CallTool(_ context.Context, name string, args map[string]any) (*McpToolResult, error) {
	if s.panicMsg != "" {
		panic(s.panicMsg)
	}
	s.calls <- toolCall{name, args}
	return s.result, s.callErr
}

func mcpRequest(id, server string, message any) map[string]any {
	req := map[string]any{"subtype": "mcp_message"}
	if server != "" {
		req["server_name"] = server
	}
	if message != nil {
		req["message"] = message
	}
	return controlRequest(id, req)
}

func wantMcpResponse(t *testing.T, got map[string]any, requestID string, want map[string]any) {
	t.Helper()
	wantSuccessPayload(t, got, requestID, map[string]any{"mcp_response": want})
}

func startedWithServer(t *testing.T, s *fakeMcpServer) *fakeTransport {
	t.Helper()
	_, ft := newStarted(t, WithSdkMcpServers(map[string]McpServer{"calc": s}))
	return ft
}

func TestMcpInitialize(t *testing.T) {
	t.Parallel()
	ft := startedWithServer(t, newFakeMcpServer())
	ft.deliver(t, mcpRequest("m1", "calc", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}))
	wantMcpResponse(t, ft.nextWrite(t), "m1", map[string]any{
		"jsonrpc": "2.0",
		"id":      float64(1),
		"result": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "calc", "version": "1.2.3"},
		},
	})
}

func TestMcpToolsList(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	s.tools = []McpToolDefinition{
		{Name: "add", Description: "Add two numbers", InputSchema: map[string]any{"type": "object", "required": []string{"a", "b"}}},
		{Name: "noop", Description: "Does nothing"},
	}
	ft := startedWithServer(t, s)
	ft.deliver(t, mcpRequest("m2", "calc", map[string]any{"jsonrpc": "2.0", "id": "abc", "method": "tools/list"}))
	wantMcpResponse(t, ft.nextWrite(t), "m2", map[string]any{
		"jsonrpc": "2.0",
		"id":      "abc",
		"result": map[string]any{"tools": []any{
			map[string]any{"name": "add", "description": "Add two numbers", "inputSchema": map[string]any{"type": "object", "required": []any{"a", "b"}}},
			map[string]any{"name": "noop", "description": "Does nothing", "inputSchema": nil},
		}},
	})
}

func TestMcpToolsListEmptyAndError(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	ft := startedWithServer(t, s)
	ft.deliver(t, mcpRequest("m3", "calc", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}))
	wantMcpResponse(t, ft.nextWrite(t), "m3", map[string]any{
		"jsonrpc": "2.0", "id": float64(2), "result": map[string]any{"tools": []any{}},
	})

	failing := newFakeMcpServer()
	failing.listErr = errors.New("registry offline")
	ft = startedWithServer(t, failing)
	ft.deliver(t, mcpRequest("m4", "calc", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"}))
	wantMcpResponse(t, ft.nextWrite(t), "m4", map[string]any{
		"jsonrpc": "2.0", "id": float64(3),
		"error": map[string]any{"code": float64(-32603), "message": "registry offline"},
	})
}

func TestMcpToolsCallSuccess(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	s.result = &McpToolResult{Content: []McpContent{
		{Type: "text", Text: "5"},
		{Type: "image", Data: "aGVsbG8=", MimeType: "image/png"},
		{Type: "resource", Text: "dropped: only text and image carry a body"},
	}}
	ft := startedWithServer(t, s)
	ft.deliver(t, mcpRequest("m5", "calc", map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": "add", "arguments": map[string]any{"a": 2, "b": 3}},
	}))
	wantMcpResponse(t, ft.nextWrite(t), "m5", map[string]any{
		"jsonrpc": "2.0",
		"id":      float64(7),
		"result": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "5"},
			map[string]any{"type": "image", "data": "aGVsbG8=", "mimeType": "image/png"},
			map[string]any{"type": "resource"},
		}},
	})
	got := <-s.calls
	if got.name != "add" || !reflect.DeepEqual(got.args, map[string]any{"a": float64(2), "b": float64(3)}) {
		t.Fatalf("CallTool(%q, %v)", got.name, got.args)
	}
}

func TestMcpToolsCallWithoutParams(t *testing.T) {
	t.Parallel()
	for name, msg := range map[string]map[string]any{
		"no params":    {"jsonrpc": "2.0", "id": 8, "method": "tools/call"},
		"no arguments": {"jsonrpc": "2.0", "id": 8, "method": "tools/call", "params": map[string]any{"name": "noop"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newFakeMcpServer()
			s.result = &McpToolResult{}
			ft := startedWithServer(t, s)
			ft.deliver(t, mcpRequest("m6", "calc", msg))
			wantMcpResponse(t, ft.nextWrite(t), "m6", map[string]any{
				"jsonrpc": "2.0", "id": float64(8), "result": map[string]any{"content": []any{}},
			})
			got := <-s.calls
			if got.args == nil || len(got.args) != 0 {
				t.Fatalf("args = %#v, want an empty non-nil map", got.args)
			}
			wantName := ""
			if name == "no arguments" {
				wantName = "noop"
			}
			if got.name != wantName {
				t.Fatalf("name = %q, want %q", got.name, wantName)
			}
		})
	}
}

func TestMcpToolsCallToolReportedError(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	s.result = &McpToolResult{IsError: true, Content: []McpContent{{Type: "text", Text: "division by zero"}}}
	ft := startedWithServer(t, s)
	ft.deliver(t, mcpRequest("m7", "calc", map[string]any{
		"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": map[string]any{"name": "div"},
	}))
	wantMcpResponse(t, ft.nextWrite(t), "m7", map[string]any{
		"jsonrpc": "2.0",
		"id":      float64(9),
		"result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": "division by zero"}},
			"isError": true,
		},
	})
}

func TestMcpToolsCallHandlerError(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	s.callErr = errors.New("unknown tool: sqrt")
	ft := startedWithServer(t, s)
	ft.deliver(t, mcpRequest("m8", "calc", map[string]any{
		"jsonrpc": "2.0", "id": 10, "method": "tools/call", "params": map[string]any{"name": "sqrt"},
	}))
	wantMcpResponse(t, ft.nextWrite(t), "m8", map[string]any{
		"jsonrpc": "2.0", "id": float64(10),
		"error": map[string]any{"code": float64(-32603), "message": "unknown tool: sqrt"},
	})
}

func TestMcpHandlerPanic(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	s.panicMsg = "nil map write"
	p, ft := newStarted(t, WithSdkMcpServers(map[string]McpServer{"calc": s}))
	ft.deliver(t, mcpRequest("m9", "calc", map[string]any{"jsonrpc": "2.0", "id": 11, "method": "tools/call"}))
	wantMcpResponse(t, ft.nextWrite(t), "m9", map[string]any{
		"jsonrpc": "2.0", "id": float64(11),
		"error": map[string]any{"code": float64(-32603), "message": "MCP handler panicked: nil map write"},
	})
	syncLoop(t, p, ft)
}

func TestMcpNotificationsInitialized(t *testing.T) {
	t.Parallel()
	ft := startedWithServer(t, newFakeMcpServer())
	ft.deliver(t, mcpRequest("m10", "calc", map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}))
	wantMcpResponse(t, ft.nextWrite(t), "m10", map[string]any{"jsonrpc": "2.0", "result": map[string]any{}})
}

func TestMcpUnknownMethod(t *testing.T) {
	t.Parallel()
	ft := startedWithServer(t, newFakeMcpServer())
	ft.deliver(t, mcpRequest("m11", "calc", map[string]any{"jsonrpc": "2.0", "id": 12, "method": "resources/list"}))
	wantMcpResponse(t, ft.nextWrite(t), "m11", map[string]any{
		"jsonrpc": "2.0", "id": float64(12),
		"error": map[string]any{"code": float64(-32603), "message": "method 'resources/list' not found"},
	})
}

func TestMcpUnknownServer(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	ft := startedWithServer(t, s)
	ft.deliver(t, mcpRequest("m12", "weather", map[string]any{"jsonrpc": "2.0", "id": 13, "method": "tools/call"}))
	wantMcpResponse(t, ft.nextWrite(t), "m12", map[string]any{
		"jsonrpc": "2.0", "id": float64(13),
		"error": map[string]any{"code": float64(-32601), "message": "server 'weather' not found"},
	})
	if len(s.calls) != 0 {
		t.Fatal("request for another server reached the registered one")
	}

	_, bare := newStarted(t)
	bare.deliver(t, mcpRequest("m13", "calc", map[string]any{"jsonrpc": "2.0", "id": 14, "method": "initialize"}))
	wantMcpResponse(t, bare.nextWrite(t), "m13", map[string]any{
		"jsonrpc": "2.0", "id": float64(14),
		"error": map[string]any{"code": float64(-32601), "message": "server 'calc' not found"},
	})
}

func TestMcpMalformedRequest(t *testing.T) {
	t.Parallel()
	ft := startedWithServer(t, newFakeMcpServer())

	ft.deliver(t, mcpRequest("b1", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}))
	wantErrorReply(t, ft.nextWrite(t), "b1", "missing server_name")

	ft.deliver(t, mcpRequest("b2", "calc", nil))
	wantErrorReply(t, ft.nextWrite(t), "b2", "missing message")

	ft.deliver(t, mcpRequest("b3", "calc", "not an object"))
	wantErrorReply(t, ft.nextWrite(t), "b3", "missing message")

	ft.deliver(t, mcpRequest("b4", "calc", map[string]any{"jsonrpc": "2.0", "id": 15}))
	wantMcpResponse(t, ft.nextWrite(t), "b4", map[string]any{
		"jsonrpc": "2.0", "id": float64(15),
		"error": map[string]any{"code": float64(-32603), "message": "method '' not found"},
	})
}

func TestSendMcpResponseMarshalFailure(t *testing.T) {
	t.Parallel()
	s := newFakeMcpServer()
	s.tools = []McpToolDefinition{{Name: "bad", InputSchema: map[string]any{"x": make(chan int)}}}
	ft := newFakeTransport()
	p := NewProtocol(ft, WithSdkMcpServers(map[string]McpServer{"calc": s}))
	err := p.HandleIncomingMessage(t.Context(), mcpRequest("m14", "calc", map[string]any{"id": 1, "method": "tools/list"}))
	if err == nil || !strings.HasPrefix(err.Error(), "failed to marshal MCP response: ") {
		t.Fatalf("err = %v", err)
	}
	ft.assertNoWrites(t)
}
