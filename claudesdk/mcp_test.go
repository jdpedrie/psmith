package claudesdk

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
)

func TestMcpTool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	schema := map[string]any{"type": "object"}
	var gotArgs map[string]any
	tool := NewTool("add", "adds numbers", schema, func(_ context.Context, args map[string]any) (*McpToolResult, error) {
		gotArgs = args
		return &McpToolResult{Content: []McpContent{{Type: "text", Text: "3"}}}, nil
	})
	if tool.Name() != "add" || tool.Description() != "adds numbers" || !reflect.DeepEqual(tool.InputSchema(), schema) {
		t.Errorf("tool=%+v", tool)
	}
	args := map[string]any{"a": 1.0, "b": 2.0}
	res, err := tool.Call(ctx, args)
	if err != nil || res.Content[0].Text != "3" || !reflect.DeepEqual(gotArgs, args) {
		t.Errorf("Call=%+v, %v (handler got %v)", res, err, gotArgs)
	}

	res, err = NewTool("ghost", "", nil, nil).Call(ctx, nil)
	if res != nil || err == nil || err.Error() != "tool 'ghost' has no handler" {
		t.Errorf("Call without a handler=%v, %v", res, err)
	}
}

func TestSdkMcpServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	boom := errors.New("division by zero")
	add := NewTool("add", "adds", map[string]any{"type": "object"}, func(context.Context, map[string]any) (*McpToolResult, error) {
		return &McpToolResult{Content: []McpContent{{Type: "text", Text: "sum"}}}, nil
	})
	div := NewTool("div", "divides", nil, func(context.Context, map[string]any) (*McpToolResult, error) {
		return nil, boom
	})
	shadow := NewTool("add", "replaces the first add", nil, func(context.Context, map[string]any) (*McpToolResult, error) {
		return &McpToolResult{Content: []McpContent{{Type: "text", Text: "shadow"}}}, nil
	})

	cfg := CreateSDKMcpServer("calc", "2.1.0", add, nil, div, shadow)
	if cfg.Type != McpServerTypeSdk || cfg.GetType() != "sdk" || cfg.Name != "calc" {
		t.Errorf("config=%+v", cfg)
	}
	srv, ok := cfg.Instance.(*SdkMcpServer)
	if !ok {
		t.Fatalf("Instance is %T", cfg.Instance)
	}
	if srv.Name() != "calc" || srv.Version() != "2.1.0" {
		t.Errorf("server=%s %s", srv.Name(), srv.Version())
	}

	defs, err := srv.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	want := []McpToolDefinition{
		// Nil tools are skipped and a repeated name keeps the last one.
		{Name: "add", Description: "replaces the first add"},
		{Name: "div", Description: "divides"},
	}
	if !reflect.DeepEqual(defs, want) {
		t.Errorf("tools=%+v\nwant %+v", defs, want)
	}

	res, err := srv.CallTool(ctx, "add", nil)
	if err != nil || res.Content[0].Text != "shadow" {
		t.Errorf("CallTool(add)=%+v, %v", res, err)
	}
	if _, err := srv.CallTool(ctx, "div", nil); !errors.Is(err, boom) {
		t.Errorf("handler error not returned: %v", err)
	}
	res, err = srv.CallTool(ctx, "mul", nil)
	if res != nil || err == nil || err.Error() != "tool 'mul' not found" {
		t.Errorf("CallTool(mul)=%v, %v", res, err)
	}

	empty, err := CreateSDKMcpServer("none", "0").Instance.ListTools(ctx)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("empty server tools=%#v, %v (want an empty, non-nil list)", empty, err)
	}
}
