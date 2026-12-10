package parser

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jdpedrie/psmith/claudesdk/internal/shared"
)

// one parses a single complete line and returns its only message.
func one(t *testing.T, line string) shared.Message {
	t.Helper()
	msgs, err := New().ProcessLine(line)
	if err != nil {
		t.Fatalf("ProcessLine(%s): %v", line, err)
	}
	if len(msgs) != 1 {
		t.Fatalf("ProcessLine(%s) returned %d messages, want 1", line, len(msgs))
	}
	return msgs[0]
}

// parseErr asserts the line fails with a MessageParseError carrying wantMsg.
func parseErr(t *testing.T, line, wantMsg string) *shared.MessageParseError {
	t.Helper()
	p := New()
	msgs, err := p.ProcessLine(line)
	if err == nil {
		t.Fatalf("ProcessLine(%s) = %v, want error %q", line, msgs, wantMsg)
	}
	pe := shared.AsMessageParseError(err)
	if pe == nil {
		t.Fatalf("ProcessLine(%s) error = %v (%T), want *MessageParseError", line, err, err)
	}
	if pe.Error() != wantMsg {
		t.Errorf("ProcessLine(%s) parse error = %q, want %q", line, pe.Error(), wantMsg)
	}
	if len(msgs) != 0 {
		t.Errorf("ProcessLine(%s) returned messages %v alongside the error", line, msgs)
	}
	if p.BufferSize() != 0 {
		t.Errorf("buffer holds %d bytes after a parse error, want 0", p.BufferSize())
	}
	return pe
}

func TestNew(t *testing.T) {
	t.Parallel()
	p := New()
	if p.maxBufferSize != 1024*1024 {
		t.Errorf("maxBufferSize = %d, want 1MiB", p.maxBufferSize)
	}
	if p.BufferSize() != 0 {
		t.Errorf("BufferSize = %d, want 0", p.BufferSize())
	}
}

func TestProcessLine_Blank(t *testing.T) {
	t.Parallel()
	p := New()
	for _, line := range []string{"", "   ", "\n", "\t\r\n  "} {
		msgs, err := p.ProcessLine(line)
		if err != nil || msgs != nil {
			t.Errorf("ProcessLine(%q) = %v, %v; want nil, nil", line, msgs, err)
		}
	}
	if p.BufferSize() != 0 {
		t.Errorf("blank lines buffered %d bytes", p.BufferSize())
	}
}

func TestParse_UserMessage(t *testing.T) {
	t.Parallel()

	t.Run("string content", func(t *testing.T) {
		t.Parallel()
		msg, ok := one(t, `{"type":"user","message":{"role":"user","content":"hello"}}`).(*shared.UserMessage)
		if !ok {
			t.Fatal("not a *UserMessage")
		}
		if msg.Content != "hello" {
			t.Errorf("Content = %#v, want \"hello\"", msg.Content)
		}
		if msg.UUID != nil || msg.ParentToolUseID != nil || msg.ToolUseResult != nil {
			t.Errorf("optional fields set on a minimal message: %+v", msg)
		}
	})

	t.Run("optional top-level fields", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"user","uuid":"u-1","parent_tool_use_id":"toolu_p","tool_use_result":{"stdout":"ok","exit":0},"message":{"content":"x"}}`).(*shared.UserMessage)
		if msg.GetUUID() != "u-1" {
			t.Errorf("UUID = %q, want u-1", msg.GetUUID())
		}
		if msg.GetParentToolUseID() != "toolu_p" {
			t.Errorf("ParentToolUseID = %q, want toolu_p", msg.GetParentToolUseID())
		}
		want := map[string]any{"stdout": "ok", "exit": float64(0)}
		if !reflect.DeepEqual(msg.ToolUseResult, want) {
			t.Errorf("ToolUseResult = %v, want %v", msg.ToolUseResult, want)
		}
	})

	t.Run("wrong-typed optional fields are ignored", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"user","uuid":7,"parent_tool_use_id":null,"tool_use_result":"text","message":{"content":"x"}}`).(*shared.UserMessage)
		if msg.UUID != nil || msg.ParentToolUseID != nil || msg.ToolUseResult != nil {
			t.Errorf("wrong-typed optional fields were kept: %+v", msg)
		}
	})

	t.Run("content blocks", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"user","uuid":"u-2","message":{"content":[
			{"type":"text","text":"see result"},
			{"type":"tool_result","tool_use_id":"toolu_1","content":"42","is_error":false}
		]}}`).(*shared.UserMessage)
		blocks, ok := msg.Content.([]shared.ContentBlock)
		if !ok {
			t.Fatalf("Content is %T, want []shared.ContentBlock", msg.Content)
		}
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want 2", len(blocks))
		}
		if tb, ok := blocks[0].(*shared.TextBlock); !ok || tb.Text != "see result" {
			t.Errorf("block 0 = %#v, want text block \"see result\"", blocks[0])
		}
		tr, ok := blocks[1].(*shared.ToolResultBlock)
		if !ok {
			t.Fatalf("block 1 is %T, want *ToolResultBlock", blocks[1])
		}
		if tr.ToolUseID != "toolu_1" || tr.Content != "42" || tr.IsError == nil || *tr.IsError {
			t.Errorf("tool result = %+v, want id toolu_1, content 42, is_error false", tr)
		}
		if msg.GetUUID() != "u-2" {
			t.Errorf("UUID = %q, want u-2", msg.GetUUID())
		}
	})

	t.Run("empty block array", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"user","message":{"content":[]}}`).(*shared.UserMessage)
		blocks, ok := msg.Content.([]shared.ContentBlock)
		if !ok || len(blocks) != 0 {
			t.Errorf("Content = %#v, want an empty block slice", msg.Content)
		}
	})
}

func TestParse_UserMessageErrors(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, line, want string }{
		{"no message", `{"type":"user"}`, "user message missing message field"},
		{"message not an object", `{"type":"user","message":"hi"}`, "user message missing message field"},
		{"no content", `{"type":"user","message":{"role":"user"}}`, "user message missing content field"},
		{"null content", `{"type":"user","message":{"content":null}}`, "user message missing content field"},
		{"numeric content", `{"type":"user","message":{"content":12}}`, "invalid user message content type"},
		{"object content", `{"type":"user","message":{"content":{"type":"text"}}}`, "invalid user message content type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pe := parseErr(t, tt.line, tt.want)
			if data, ok := pe.Data.(map[string]any); !ok || data["type"] != "user" {
				t.Errorf("error Data = %#v, want the offending message", pe.Data)
			}
		})
	}

	t.Run("bad block reports its index", func(t *testing.T) {
		t.Parallel()
		_, err := New().ProcessLine(`{"type":"user","message":{"content":[{"type":"text","text":"ok"},{"type":"text"}]}}`)
		if err == nil {
			t.Fatal("want error")
		}
		if want := "failed to parse content block 1: text block missing text field"; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
		if !shared.IsMessageParseError(err) {
			t.Errorf("error %v does not wrap a MessageParseError", err)
		}
	})
}

func TestParse_AssistantMessage(t *testing.T) {
	t.Parallel()

	msg, ok := one(t, `{"type":"assistant","message":{"model":"claude-opus-4","content":[
		{"type":"thinking","thinking":"hmm","signature":"sig=="},
		{"type":"text","text":"Running it."},
		{"type":"tool_use","id":"toolu_9","name":"Bash","input":{"command":"ls","timeout":5}}
	]}}`).(*shared.AssistantMessage)
	if !ok {
		t.Fatal("not an *AssistantMessage")
	}
	if msg.Model != "claude-opus-4" {
		t.Errorf("Model = %q", msg.Model)
	}
	if msg.Error != nil {
		t.Errorf("Error = %v, want nil", *msg.Error)
	}
	want := []shared.ContentBlock{
		&shared.ThinkingBlock{Thinking: "hmm", Signature: "sig=="},
		&shared.TextBlock{Text: "Running it."},
		&shared.ToolUseBlock{ToolUseID: "toolu_9", Name: "Bash", Input: map[string]any{"command": "ls", "timeout": float64(5)}},
	}
	if !reflect.DeepEqual(msg.Content, want) {
		t.Errorf("Content = %#v\nwant %#v", msg.Content, want)
	}

	t.Run("error field", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"assistant","message":{"model":"m","content":[],"error":"rate_limit"}}`).(*shared.AssistantMessage)
		if msg.Error == nil || *msg.Error != shared.AssistantMessageErrorRateLimit {
			t.Errorf("Error = %v, want rate_limit", msg.Error)
		}
		if len(msg.Content) != 0 {
			t.Errorf("Content = %v, want empty", msg.Content)
		}
	})

	t.Run("non-string error is ignored", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"assistant","message":{"model":"m","content":[],"error":{"code":1}}}`).(*shared.AssistantMessage)
		if msg.Error != nil {
			t.Errorf("Error = %v, want nil", *msg.Error)
		}
	})
}

func TestParse_AssistantMessageErrors(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, line, want string }{
		{"no message", `{"type":"assistant"}`, "assistant message missing message field"},
		{"message is array", `{"type":"assistant","message":[]}`, "assistant message missing message field"},
		{"no content", `{"type":"assistant","message":{"model":"m"}}`, "assistant message content must be array"},
		{"string content", `{"type":"assistant","message":{"model":"m","content":"hi"}}`, "assistant message content must be array"},
		{"no model", `{"type":"assistant","message":{"content":[]}}`, "assistant message missing model field"},
		{"numeric model", `{"type":"assistant","message":{"content":[],"model":4}}`, "assistant message missing model field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			parseErr(t, tt.line, tt.want)
		})
	}

	t.Run("bad block reports its index", func(t *testing.T) {
		t.Parallel()
		_, err := New().ProcessLine(`{"type":"assistant","message":{"model":"m","content":[{"type":"image"}]}}`)
		if err == nil {
			t.Fatal("want error")
		}
		if want := "failed to parse content block 0: unknown content block type: image"; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	})
}

func TestParse_ContentBlocks(t *testing.T) {
	t.Parallel()
	block := func(t *testing.T, blockJSON string) shared.ContentBlock {
		t.Helper()
		msg := one(t, `{"type":"assistant","message":{"model":"m","content":[`+blockJSON+`]}}`).(*shared.AssistantMessage)
		return msg.Content[0]
	}

	t.Run("thinking without signature", func(t *testing.T) {
		t.Parallel()
		b := block(t, `{"type":"thinking","thinking":"t"}`).(*shared.ThinkingBlock)
		if b.Thinking != "t" || b.Signature != "" {
			t.Errorf("block = %+v", b)
		}
	})

	t.Run("tool_use without input gets an empty map", func(t *testing.T) {
		t.Parallel()
		b := block(t, `{"type":"tool_use","id":"a","name":"Read"}`).(*shared.ToolUseBlock)
		if b.Input == nil || len(b.Input) != 0 {
			t.Errorf("Input = %#v, want an empty non-nil map", b.Input)
		}
	})

	t.Run("tool_use with wrong-typed input gets an empty map", func(t *testing.T) {
		t.Parallel()
		b := block(t, `{"type":"tool_use","id":"a","name":"Read","input":"str"}`).(*shared.ToolUseBlock)
		if b.Input == nil || len(b.Input) != 0 {
			t.Errorf("Input = %#v, want an empty non-nil map", b.Input)
		}
	})

	t.Run("tool_result variants", func(t *testing.T) {
		t.Parallel()
		b := block(t, `{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"out"}],"is_error":true}`).(*shared.ToolResultBlock)
		want := []any{map[string]any{"type": "text", "text": "out"}}
		if !reflect.DeepEqual(b.Content, want) {
			t.Errorf("Content = %#v, want %#v", b.Content, want)
		}
		if b.IsError == nil || !*b.IsError {
			t.Errorf("IsError = %v, want true", b.IsError)
		}

		b = block(t, `{"type":"tool_result","tool_use_id":"b"}`).(*shared.ToolResultBlock)
		if b.ToolUseID != "b" || b.Content != nil || b.IsError != nil {
			t.Errorf("minimal tool_result = %+v, want only the id", b)
		}

		b = block(t, `{"type":"tool_result","tool_use_id":"c","is_error":"yes"}`).(*shared.ToolResultBlock)
		if b.IsError != nil {
			t.Errorf("non-bool is_error kept as %v", *b.IsError)
		}
	})

	errs := []struct{ name, block, want string }{
		{"block is a string", `"text"`, "content block must be an object"},
		{"block is null", `null`, "content block must be an object"},
		{"no type", `{"text":"x"}`, "content block missing type field"},
		{"numeric type", `{"type":1}`, "content block missing type field"},
		{"unknown type", `{"type":"server_tool_use"}`, "unknown content block type: server_tool_use"},
		{"text without text", `{"type":"text"}`, "text block missing text field"},
		{"text with numeric text", `{"type":"text","text":5}`, "text block missing text field"},
		{"thinking without thinking", `{"type":"thinking","signature":"s"}`, "thinking block missing thinking field"},
		{"tool_use without id", `{"type":"tool_use","name":"Read"}`, "tool_use block missing id field"},
		{"tool_use without name", `{"type":"tool_use","id":"a"}`, "tool_use block missing name field"},
		{"tool_use with numeric name", `{"type":"tool_use","id":"a","name":3}`, "tool_use block missing name field"},
		{"tool_result without id", `{"type":"tool_result","content":"x"}`, "tool_result block missing tool_use_id field"},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pe := parseErr(t, `{"type":"assistant","message":{"model":"m","content":[`+tt.block+`]}}`, tt.want)
			if tt.block == `"text"` && pe.Data != "text" {
				t.Errorf("error Data = %#v, want the raw block", pe.Data)
			}
		})
	}
}

func TestParse_SystemMessage(t *testing.T) {
	t.Parallel()
	msg, ok := one(t, `{"type":"system","subtype":"init","session_id":"s-1","tools":["Read"],"cwd":"/w"}`).(*shared.SystemMessage)
	if !ok {
		t.Fatal("not a *SystemMessage")
	}
	if msg.Subtype != "init" {
		t.Errorf("Subtype = %q", msg.Subtype)
	}
	want := map[string]any{"type": "system", "subtype": "init", "session_id": "s-1", "tools": []any{"Read"}, "cwd": "/w"}
	if !reflect.DeepEqual(msg.Data, want) {
		t.Errorf("Data = %v, want the whole original object %v", msg.Data, want)
	}

	parseErr(t, `{"type":"system"}`, "system message missing subtype field")
	parseErr(t, `{"type":"system","subtype":1}`, "system message missing subtype field")
}

const resultRequired = `"subtype":"success","duration_ms":1500,"duration_api_ms":1200,"is_error":false,"num_turns":3,"session_id":"sess-9"`

func TestParse_ResultMessage(t *testing.T) {
	t.Parallel()

	t.Run("required only", func(t *testing.T) {
		t.Parallel()
		msg, ok := one(t, `{"type":"result",`+resultRequired+`}`).(*shared.ResultMessage)
		if !ok {
			t.Fatal("not a *ResultMessage")
		}
		want := &shared.ResultMessage{Subtype: "success", DurationMs: 1500, DurationAPIMs: 1200, NumTurns: 3, SessionID: "sess-9"}
		if !reflect.DeepEqual(msg, want) {
			t.Errorf("result = %+v\nwant %+v", msg, want)
		}
	})

	t.Run("all fields", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"result","subtype":"error_max_turns","duration_ms":10,"duration_api_ms":8,"is_error":true,"num_turns":1,"session_id":"s",
			"total_cost_usd":0.0125,"usage":{"input_tokens":100,"output_tokens":20},"result":"done","structured_output":{"answer":4}}`).(*shared.ResultMessage)
		if msg.Subtype != "error_max_turns" || !msg.IsError || msg.DurationMs != 10 || msg.DurationAPIMs != 8 || msg.NumTurns != 1 || msg.SessionID != "s" {
			t.Errorf("required fields wrong: %+v", msg)
		}
		if msg.TotalCostUSD == nil || *msg.TotalCostUSD != 0.0125 {
			t.Errorf("TotalCostUSD = %v, want 0.0125", msg.TotalCostUSD)
		}
		wantUsage := map[string]any{"input_tokens": float64(100), "output_tokens": float64(20)}
		if msg.Usage == nil || !reflect.DeepEqual(*msg.Usage, wantUsage) {
			t.Errorf("Usage = %v, want %v", msg.Usage, wantUsage)
		}
		if msg.Result == nil || *msg.Result != "done" {
			t.Errorf("Result = %v, want done", msg.Result)
		}
		if !reflect.DeepEqual(msg.StructuredOutput, map[string]any{"answer": float64(4)}) {
			t.Errorf("StructuredOutput = %#v", msg.StructuredOutput)
		}
	})

	t.Run("wrong-typed optional fields are ignored", func(t *testing.T) {
		t.Parallel()
		msg := one(t, `{"type":"result",`+resultRequired+`,"total_cost_usd":"free","usage":[1],"result":{"a":1},"structured_output":[1,"two"]}`).(*shared.ResultMessage)
		if msg.TotalCostUSD != nil || msg.Usage != nil || msg.Result != nil {
			t.Errorf("wrong-typed optionals kept: cost=%v usage=%v result=%v", msg.TotalCostUSD, msg.Usage, msg.Result)
		}
		if !reflect.DeepEqual(msg.StructuredOutput, []any{float64(1), "two"}) {
			t.Errorf("StructuredOutput = %#v, want any JSON value passed through", msg.StructuredOutput)
		}
	})
}

func TestParse_ResultMessageErrors(t *testing.T) {
	t.Parallel()
	fields := map[string]string{
		"subtype":         `"success"`,
		"duration_ms":     `1`,
		"duration_api_ms": `2`,
		"is_error":        `false`,
		"num_turns":       `3`,
		"session_id":      `"s"`,
	}
	order := []string{"subtype", "duration_ms", "duration_api_ms", "is_error", "num_turns", "session_id"}
	build := func(override, value string) string {
		parts := []string{`"type":"result"`}
		for _, k := range order {
			v := fields[k]
			if k == override {
				if value == "" {
					continue
				}
				v = value
			}
			parts = append(parts, `"`+k+`":`+v)
		}
		return "{" + strings.Join(parts, ",") + "}"
	}

	tests := []struct{ field, wrong, want string }{
		{"subtype", `5`, "result message missing subtype field"},
		{"duration_ms", `"1500"`, "result message missing or invalid duration_ms field"},
		{"duration_api_ms", `true`, "result message missing or invalid duration_api_ms field"},
		{"is_error", `"false"`, "result message missing or invalid is_error field"},
		{"num_turns", `"3"`, "result message missing or invalid num_turns field"},
		{"session_id", `9`, "result message missing session_id field"},
	}
	for _, tt := range tests {
		t.Run(tt.field+" missing", func(t *testing.T) {
			t.Parallel()
			parseErr(t, build(tt.field, ""), tt.want)
		})
		t.Run(tt.field+" wrong type", func(t *testing.T) {
			t.Parallel()
			parseErr(t, build(tt.field, tt.wrong), tt.want)
		})
	}
}

func TestParse_ControlMessagesPassThrough(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"control_request", "control_response"} {
		msg, ok := one(t, `{"type":"`+typ+`","request_id":"req_1","payload":{"subtype":"interrupt"}}`).(*shared.RawControlMessage)
		if !ok {
			t.Fatalf("%s: not a *RawControlMessage", typ)
		}
		if msg.Type() != typ {
			t.Errorf("Type() = %q, want %q", msg.Type(), typ)
		}
		want := map[string]any{"type": typ, "request_id": "req_1", "payload": map[string]any{"subtype": "interrupt"}}
		if !reflect.DeepEqual(msg.Data, want) {
			t.Errorf("%s Data = %v, want %v", typ, msg.Data, want)
		}
	}
}

func TestParse_StreamEvent(t *testing.T) {
	t.Parallel()
	msg, ok := one(t, `{"type":"stream_event","uuid":"ev-1","session_id":"s-1","parent_tool_use_id":"toolu_p","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}}`).(*shared.StreamEvent)
	if !ok {
		t.Fatal("not a *StreamEvent")
	}
	if msg.UUID != "ev-1" || msg.SessionID != "s-1" {
		t.Errorf("ids = %q/%q", msg.UUID, msg.SessionID)
	}
	if msg.ParentToolUseID == nil || *msg.ParentToolUseID != "toolu_p" {
		t.Errorf("ParentToolUseID = %v, want toolu_p", msg.ParentToolUseID)
	}
	want := map[string]any{"type": "content_block_delta", "index": float64(0), "delta": map[string]any{"type": "text_delta", "text": "Hi"}}
	if !reflect.DeepEqual(msg.Event, want) {
		t.Errorf("Event = %v, want %v", msg.Event, want)
	}

	msg = one(t, `{"type":"stream_event","uuid":"ev-2","session_id":"s","parent_tool_use_id":null,"event":{"type":"message_stop"}}`).(*shared.StreamEvent)
	if msg.ParentToolUseID != nil {
		t.Errorf("ParentToolUseID = %q, want nil for JSON null", *msg.ParentToolUseID)
	}

	parseErr(t, `{"type":"stream_event","session_id":"s","event":{}}`, "stream_event missing uuid field")
	parseErr(t, `{"type":"stream_event","uuid":1,"session_id":"s","event":{}}`, "stream_event missing uuid field")
	parseErr(t, `{"type":"stream_event","uuid":"u","event":{}}`, "stream_event missing session_id field")
	parseErr(t, `{"type":"stream_event","uuid":"u","session_id":"s"}`, "stream_event missing event field")
	parseErr(t, `{"type":"stream_event","uuid":"u","session_id":"s","event":"message_stop"}`, "stream_event missing event field")
}

func TestParse_TypeField(t *testing.T) {
	t.Parallel()
	parseErr(t, `{"message":{"content":"x"}}`, "missing or invalid type field")
	parseErr(t, `{"type":42}`, "missing or invalid type field")
	parseErr(t, `{}`, "missing or invalid type field")

	p := New()
	msgs, err := p.ProcessLine(`{"type":"rate_limit_event","limit":5}`)
	if err != nil || len(msgs) != 0 {
		t.Errorf("unknown type: got %v, %v; want it skipped without error", msgs, err)
	}
	if p.BufferSize() != 0 {
		t.Errorf("unknown type left %d bytes buffered", p.BufferSize())
	}

	msg, err := p.ParseMessage(map[string]any{"type": "some_future_type"})
	if msg != nil || err != nil {
		t.Errorf("ParseMessage(unknown) = %v, %v; want nil, nil", msg, err)
	}
}

func TestProcessLine_MultipleObjects(t *testing.T) {
	t.Parallel()
	p := New()
	line := "  " + `{"type":"system","subtype":"init"}` + "\n\n  " +
		`{"type":"unknown_kind"}` + "\n" +
		`{"type":"user","message":{"content":"hi"}}` + "\r\n"
	msgs, err := p.ProcessLine(line)
	if err != nil {
		t.Fatalf("ProcessLine: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want 2 (unknown type skipped)", len(msgs))
	}
	if s, ok := msgs[0].(*shared.SystemMessage); !ok || s.Subtype != "init" {
		t.Errorf("message 0 = %#v", msgs[0])
	}
	if u, ok := msgs[1].(*shared.UserMessage); !ok || u.Content != "hi" {
		t.Errorf("message 1 = %#v", msgs[1])
	}
}

func TestProcessLine_ErrorKeepsEarlierMessages(t *testing.T) {
	t.Parallel()
	msgs, err := New().ProcessLine(`{"type":"system","subtype":"init"}` + "\n" + `{"type":"system"}` + "\n" + `{"type":"user","message":{"content":"never reached"}}`)
	if !shared.IsMessageParseError(err) {
		t.Fatalf("err = %v, want a MessageParseError", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("got %d messages before the error, want 1", len(msgs))
	}
	if msgs[0].Type() != shared.MessageTypeSystem {
		t.Errorf("message 0 type = %q", msgs[0].Type())
	}
}

func TestProcessLine_PartialLinesAreBuffered(t *testing.T) {
	t.Parallel()
	p := New()
	full := `{"type":"assistant","message":{"model":"m","content":[{"type":"text","text":"split across reads"}]}}`
	cuts := []int{10, 37, 60}

	prev := 0
	for _, cut := range cuts {
		msgs, err := p.ProcessLine(full[prev:cut])
		if err != nil || len(msgs) != 0 {
			t.Fatalf("partial chunk %d:%d returned %v, %v; want nothing yet", prev, cut, msgs, err)
		}
		if p.BufferSize() != cut {
			t.Errorf("after %d bytes BufferSize = %d", cut, p.BufferSize())
		}
		prev = cut
	}

	msgs, err := p.ProcessLine(full[prev:])
	if err != nil {
		t.Fatalf("final chunk: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("got %d messages, want 1", len(msgs))
	}
	a := msgs[0].(*shared.AssistantMessage)
	if got := a.Content[0].(*shared.TextBlock).Text; got != "split across reads" {
		t.Errorf("text = %q", got)
	}
	if p.BufferSize() != 0 {
		t.Errorf("BufferSize = %d after a complete message, want 0", p.BufferSize())
	}

	// The parser is reusable after completing a buffered message.
	if m := one(t, `{"type":"system","subtype":"again"}`); m.Type() != "system" {
		t.Errorf("follow-up type = %q", m.Type())
	}
}

func TestProcessLine_MalformedThenReset(t *testing.T) {
	t.Parallel()
	p := New()
	garbage := `{"type":"user", oops`
	msgs, err := p.ProcessLine(garbage)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("malformed line returned %v, %v; speculative parsing wants nil, nil", msgs, err)
	}
	if p.BufferSize() != len(garbage) {
		t.Errorf("BufferSize = %d, want %d", p.BufferSize(), len(garbage))
	}

	p.Reset()
	if p.BufferSize() != 0 {
		t.Fatalf("BufferSize after Reset = %d", p.BufferSize())
	}
	msgs, err = p.ProcessLine(`{"type":"system","subtype":"init"}`)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("after Reset: %v, %v; want one message", msgs, err)
	}
}

func TestProcessLine_BufferOverflow(t *testing.T) {
	t.Parallel()
	p := New()
	p.maxBufferSize = 32

	// Exactly at the limit is still buffered.
	atLimit := `{"type":"user","message":{"cont`
	atLimit += strings.Repeat("x", 32-len(atLimit))
	if msgs, err := p.ProcessLine(atLimit); err != nil || msgs != nil {
		t.Fatalf("at limit: %v, %v; want nil, nil", msgs, err)
	}
	if p.BufferSize() != 32 {
		t.Fatalf("BufferSize = %d, want 32", p.BufferSize())
	}

	msgs, err := p.ProcessLine("y")
	if len(msgs) != 0 {
		t.Errorf("overflow returned messages %v", msgs)
	}
	je := shared.AsJSONDecodeError(err)
	if je == nil {
		t.Fatalf("err = %v (%T), want *JSONDecodeError", err, err)
	}
	if je.Line != "buffer overflow" || je.Position != 0 {
		t.Errorf("Line/Position = %q/%d", je.Line, je.Position)
	}
	if je.Error() != "Failed to decode JSON: buffer overflow..." {
		t.Errorf("message = %q", je.Error())
	}
	if cause := errors.Unwrap(err); cause == nil || cause.Error() != "buffer size 33 exceeds limit 32" {
		t.Errorf("cause = %v, want the sizes", cause)
	}
	if p.BufferSize() != 0 {
		t.Errorf("BufferSize = %d after overflow, want the buffer discarded", p.BufferSize())
	}

	// The discarded buffer does not poison the next message.
	p.maxBufferSize = MaxBufferSize
	if msgs, err := p.ProcessLine(`{"type":"system","subtype":"ok"}`); err != nil || len(msgs) != 1 {
		t.Errorf("after overflow: %v, %v; want one message", msgs, err)
	}
}

func TestProcessLine_DefaultLimit(t *testing.T) {
	t.Parallel()
	p := New()
	big := `{"type":"user","message":{"content":"` + strings.Repeat("a", MaxBufferSize) + `"}}`
	_, err := p.ProcessLine(big)
	if !shared.IsJSONDecodeError(err) {
		t.Fatalf("err = %v, want a JSONDecodeError for a line over 1MiB", err)
	}

	fits := `{"type":"user","message":{"content":"` + strings.Repeat("a", MaxBufferSize-100) + `"}}`
	msgs, err := p.ProcessLine(fits)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("line under 1MiB: %d messages, err %v", len(msgs), err)
	}
	if got := len(msgs[0].(*shared.UserMessage).Content.(string)); got != MaxBufferSize-100 {
		t.Errorf("content length = %d", got)
	}
}

func TestProcessJSONLine_Locked(t *testing.T) {
	t.Parallel()
	p := New()
	msg, err := p.processJSONLine(`{"type":"system",`)
	if msg != nil || err != nil {
		t.Fatalf("partial: %v, %v", msg, err)
	}
	msg, err = p.processJSONLine(`"subtype":"init"}`)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if s, ok := msg.(*shared.SystemMessage); !ok || s.Subtype != "init" {
		t.Errorf("message = %#v", msg)
	}
}

func TestParser_ConcurrentUse(t *testing.T) {
	t.Parallel()
	p := New()
	const workers, perWorker = 8, 50
	counts := make(chan int, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := 0
			for i := 0; i < perWorker; i++ {
				msgs, err := p.ProcessLine(`{"type":"system","subtype":"tick"}`)
				if err != nil {
					t.Errorf("ProcessLine: %v", err)
					return
				}
				n += len(msgs)
				_ = p.BufferSize()
			}
			counts <- n
		}()
	}
	wg.Wait()
	close(counts)
	total := 0
	for n := range counts {
		total += n
	}
	if total != workers*perWorker {
		t.Errorf("parsed %d messages, want %d", total, workers*perWorker)
	}
}

func TestParseMessages(t *testing.T) {
	t.Parallel()

	msgs, err := ParseMessages([]string{
		`{"type":"system","subtype":"init"}`,
		"",
		`{"type":"assistant","message":{"model":"m",`,
		`"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"result",` + resultRequired + `}`,
	})
	if err != nil {
		t.Fatalf("ParseMessages: %v", err)
	}
	var types []string
	for _, m := range msgs {
		types = append(types, m.Type())
	}
	if want := []string{"system", "assistant", "result"}; !reflect.DeepEqual(types, want) {
		t.Errorf("types = %v, want %v", types, want)
	}

	msgs, err = ParseMessages(nil)
	if err != nil || len(msgs) != 0 {
		t.Errorf("ParseMessages(nil) = %v, %v", msgs, err)
	}

	msgs, err = ParseMessages([]string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"result"}`,
		`{"type":"system","subtype":"unreached"}`,
	})
	if err == nil {
		t.Fatal("want error for the bad second line")
	}
	if want := "error parsing line 1: result message missing subtype field"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if !shared.IsMessageParseError(err) {
		t.Errorf("error %v does not wrap a MessageParseError", err)
	}
	if len(msgs) != 1 {
		t.Errorf("got %d messages before the error, want 1", len(msgs))
	}
}
