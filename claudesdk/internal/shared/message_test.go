package shared

import (
	"encoding/json"
	"reflect"
	"testing"
)

func ptr[T any](v T) *T { return &v }

// marshalMap marshals v and decodes the result into a generic map.
func marshalMap(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal(%T): %v", v, err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("Unmarshal(%s): %v", data, err)
	}
	return out
}

func TestMessageAndBlockTypes(t *testing.T) {
	t.Parallel()
	messages := []struct {
		msg  Message
		want string
	}{
		{&UserMessage{}, "user"},
		{&AssistantMessage{}, "assistant"},
		{&SystemMessage{}, "system"},
		{&ResultMessage{}, "result"},
		{&StreamEvent{}, "stream_event"},
		{&RawControlMessage{MessageType: "control_request"}, "control_request"},
		{&RawControlMessage{MessageType: "control_response"}, "control_response"},
	}
	for _, tt := range messages {
		if got := tt.msg.Type(); got != tt.want {
			t.Errorf("%T.Type() = %q, want %q", tt.msg, got, tt.want)
		}
	}

	blocks := []struct {
		block ContentBlock
		want  string
	}{
		{&TextBlock{}, "text"},
		{&ThinkingBlock{}, "thinking"},
		{&ToolUseBlock{}, "tool_use"},
		{&ToolResultBlock{}, "tool_result"},
	}
	for _, tt := range blocks {
		if got := tt.block.BlockType(); got != tt.want {
			t.Errorf("%T.BlockType() = %q, want %q", tt.block, got, tt.want)
		}
	}
}

func TestUserMessageAccessors(t *testing.T) {
	t.Parallel()
	empty := &UserMessage{}
	if empty.GetUUID() != "" || empty.GetParentToolUseID() != "" {
		t.Errorf("nil pointers: uuid %q, parent %q; want empty strings", empty.GetUUID(), empty.GetParentToolUseID())
	}
	if empty.GetToolUseResult() != nil || empty.HasToolUseResult() {
		t.Error("empty message reports a tool use result")
	}
	if (&UserMessage{ToolUseResult: map[string]any{}}).HasToolUseResult() {
		t.Error("an empty tool_use_result map counts as present")
	}

	full := &UserMessage{
		UUID:            ptr("u-1"),
		ParentToolUseID: ptr("toolu_1"),
		ToolUseResult:   map[string]any{"stdout": "ok"},
	}
	if full.GetUUID() != "u-1" || full.GetParentToolUseID() != "toolu_1" {
		t.Errorf("uuid %q, parent %q", full.GetUUID(), full.GetParentToolUseID())
	}
	if !full.HasToolUseResult() || full.GetToolUseResult()["stdout"] != "ok" {
		t.Errorf("tool use result = %v", full.GetToolUseResult())
	}
}

func TestAssistantMessageAccessors(t *testing.T) {
	t.Parallel()
	ok := &AssistantMessage{}
	if ok.HasError() || ok.GetError() != "" || ok.IsRateLimited() {
		t.Errorf("error-free message: HasError %v, GetError %q, IsRateLimited %v", ok.HasError(), ok.GetError(), ok.IsRateLimited())
	}

	limited := &AssistantMessage{Error: ptr(AssistantMessageErrorRateLimit)}
	if !limited.HasError() || limited.GetError() != "rate_limit" || !limited.IsRateLimited() {
		t.Errorf("rate-limited message: HasError %v, GetError %q, IsRateLimited %v", limited.HasError(), limited.GetError(), limited.IsRateLimited())
	}

	billing := &AssistantMessage{Error: ptr(AssistantMessageErrorBilling)}
	if !billing.HasError() || billing.GetError() != "billing_error" || billing.IsRateLimited() {
		t.Errorf("billing message: HasError %v, GetError %q, IsRateLimited %v", billing.HasError(), billing.GetError(), billing.IsRateLimited())
	}
}

func TestUserMessageMarshalJSON(t *testing.T) {
	t.Parallel()

	got := marshalMap(t, &UserMessage{Content: "hello"})
	want := map[string]any{"type": "user", "content": "hello"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("minimal = %v, want %v (optional fields omitted)", got, want)
	}

	// A stale MessageType must not override the discriminator.
	got = marshalMap(t, &UserMessage{
		MessageType:     "assistant",
		Content:         "hi",
		UUID:            ptr("u-1"),
		ParentToolUseID: ptr("toolu_1"),
		ToolUseResult:   map[string]any{"exit": 0},
	})
	want = map[string]any{
		"type":               "user",
		"content":            "hi",
		"uuid":               "u-1",
		"parent_tool_use_id": "toolu_1",
		"tool_use_result":    map[string]any{"exit": float64(0)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("full = %v, want %v", got, want)
	}

	got = marshalMap(t, &UserMessage{Content: []ContentBlock{&TextBlock{Text: "block text"}}})
	blocks, ok := got["content"].([]any)
	if !ok || len(blocks) != 1 {
		t.Fatalf("content = %#v, want one block", got["content"])
	}
	if blocks[0].(map[string]any)["text"] != "block text" {
		t.Errorf("block = %v", blocks[0])
	}
}

func TestAssistantMessageMarshalJSON(t *testing.T) {
	t.Parallel()
	got := marshalMap(t, &AssistantMessage{
		Model: "claude-opus-4",
		Content: []ContentBlock{
			&ThinkingBlock{Thinking: "hmm", Signature: "sig"},
			&ToolResultBlock{ToolUseID: "toolu_1", Content: "out", IsError: ptr(true)},
		},
	})
	if got["type"] != "assistant" || got["model"] != "claude-opus-4" {
		t.Errorf("type/model = %v/%v", got["type"], got["model"])
	}
	if _, present := got["error"]; present {
		t.Errorf("nil error was serialised: %v", got["error"])
	}
	blocks := got["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("got %d blocks, want 2", len(blocks))
	}
	thinking := blocks[0].(map[string]any)
	if thinking["thinking"] != "hmm" || thinking["signature"] != "sig" {
		t.Errorf("thinking block = %v", thinking)
	}
	result := blocks[1].(map[string]any)
	if result["tool_use_id"] != "toolu_1" || result["content"] != "out" || result["is_error"] != true {
		t.Errorf("tool result block = %v", result)
	}

	got = marshalMap(t, &AssistantMessage{Model: "m", Error: ptr(AssistantMessageErrorServer)})
	if got["error"] != "server_error" {
		t.Errorf("error = %v, want server_error", got["error"])
	}
}

func TestSystemMessageMarshalJSON(t *testing.T) {
	t.Parallel()
	data := map[string]any{"type": "stale", "subtype": "stale", "session_id": "s-1", "tools": []any{"Read"}}
	msg := &SystemMessage{Subtype: "init", Data: data}

	got := marshalMap(t, msg)
	want := map[string]any{"type": "system", "subtype": "init", "session_id": "s-1", "tools": []any{"Read"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("marshalled = %v, want %v", got, want)
	}
	if data["type"] != "stale" || data["subtype"] != "stale" {
		t.Errorf("MarshalJSON mutated Data: %v", data)
	}

	got = marshalMap(t, &SystemMessage{Subtype: "compact_boundary"})
	want = map[string]any{"type": "system", "subtype": "compact_boundary"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("nil Data = %v, want %v", got, want)
	}
}

func TestResultMessageMarshalJSON(t *testing.T) {
	t.Parallel()
	got := marshalMap(t, &ResultMessage{Subtype: "success", DurationMs: 1500, DurationAPIMs: 1200, NumTurns: 2, SessionID: "s"})
	want := map[string]any{
		"type":            "result",
		"subtype":         "success",
		"duration_ms":     float64(1500),
		"duration_api_ms": float64(1200),
		"is_error":        false,
		"num_turns":       float64(2),
		"session_id":      "s",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("minimal = %v, want %v", got, want)
	}

	usage := map[string]any{"input_tokens": 10}
	got = marshalMap(t, &ResultMessage{
		MessageType:      "user",
		Subtype:          "error_during_execution",
		IsError:          true,
		SessionID:        "s",
		TotalCostUSD:     ptr(0.25),
		Usage:            &usage,
		Result:           ptr("partial"),
		StructuredOutput: []string{"a"},
	})
	if got["type"] != "result" || got["is_error"] != true {
		t.Errorf("type/is_error = %v/%v", got["type"], got["is_error"])
	}
	if got["total_cost_usd"] != 0.25 || got["result"] != "partial" {
		t.Errorf("cost/result = %v/%v", got["total_cost_usd"], got["result"])
	}
	if !reflect.DeepEqual(got["usage"], map[string]any{"input_tokens": float64(10)}) {
		t.Errorf("usage = %v", got["usage"])
	}
	if !reflect.DeepEqual(got["structured_output"], []any{"a"}) {
		t.Errorf("structured_output = %v", got["structured_output"])
	}
}

func TestMarshalJSON_Errors(t *testing.T) {
	t.Parallel()
	unserialisable := make(chan int)
	values := []any{
		&UserMessage{Content: unserialisable},
		&SystemMessage{Subtype: "s", Data: map[string]any{"bad": unserialisable}},
		&ResultMessage{StructuredOutput: unserialisable},
		&AssistantMessage{Content: []ContentBlock{&ToolResultBlock{Content: unserialisable}}},
	}
	for _, v := range values {
		if data, err := json.Marshal(v); err == nil {
			t.Errorf("Marshal(%T) = %s, want an error for a channel value", v, data)
		}
	}
}

func TestStreamEventJSON(t *testing.T) {
	t.Parallel()
	got := marshalMap(t, &StreamEvent{UUID: "e-1", SessionID: "s-1", Event: map[string]any{"type": StreamEventTypeMessageStop}})
	want := map[string]any{"uuid": "e-1", "session_id": "s-1", "event": map[string]any{"type": "message_stop"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("marshalled = %v, want %v", got, want)
	}
}

func TestStreamMessageJSON(t *testing.T) {
	t.Parallel()
	got := marshalMap(t, StreamMessage{Type: "user"})
	if want := map[string]any{"type": "user"}; !reflect.DeepEqual(got, want) {
		t.Errorf("minimal = %v, want %v (empty fields omitted)", got, want)
	}

	got = marshalMap(t, StreamMessage{
		Type:            "control_request",
		Message:         map[string]any{"role": "user", "content": "hi"},
		ParentToolUseID: ptr("toolu_1"),
		SessionID:       "default",
		RequestID:       "req_1",
		Request:         map[string]interface{}{"subtype": "interrupt"},
		Response:        map[string]interface{}{"ok": true},
	})
	want := map[string]any{
		"type":               "control_request",
		"message":            map[string]any{"role": "user", "content": "hi"},
		"parent_tool_use_id": "toolu_1",
		"session_id":         "default",
		"request_id":         "req_1",
		"request":            map[string]any{"subtype": "interrupt"},
		"response":           map[string]any{"ok": true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("full = %v, want %v", got, want)
	}
}
