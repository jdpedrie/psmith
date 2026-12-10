package stream

import (
	"encoding/json"
	"testing"

	"github.com/jdpedrie/psmith/server/providers"
)

func toolChunk(t providers.ChunkType, payload string) providers.Chunk {
	return providers.Chunk{Type: t, Payload: []byte(payload)}
}

func TestToolCallAggregator_NoCallsSerialisesToNil(t *testing.T) {
	t.Parallel()
	a := newToolCallAggregator()
	a.observe(textChunk("just text"))
	if got := a.serialise(); got != nil {
		t.Errorf("serialise() = %s, want nil so no empty array lands on the row", got)
	}
}

func TestToolCallAggregator_FullLifecycle(t *testing.T) {
	t.Parallel()
	a := newToolCallAggregator()
	a.observe(toolChunk(providers.ChunkToolUseStart, `{"id":"call_1","name":"search","provider_opaque":"sig"}`))
	a.observe(toolChunk(providers.ChunkToolUseDelta, `{"partial_json":"{\"q\":"}`))
	a.observe(toolChunk(providers.ChunkToolUseDelta, `{"partial_json":"\"cats\"}"}`))
	a.observe(toolChunk(providers.ChunkToolUseEnd, `{}`))
	// A second call that takes no arguments.
	a.observe(toolChunk(providers.ChunkToolUseStart, `{"id":"call_2","name":"now"}`))
	a.observe(toolChunk(providers.ChunkToolUseEnd, `{}`))
	a.observe(toolChunk(providers.ChunkToolResult, `{"tool_use_id":"call_1","output":{"hits":3},"elapsed_ms":42}`))
	a.observe(toolChunk(providers.ChunkToolResult, `{"tool_use_id":"call_2","error":"clock broke","elapsed_ms":7}`))

	var got []map[string]any
	if err := json.Unmarshal(a.serialise(), &got); err != nil {
		t.Fatalf("serialise output is not JSON: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("entries = %d, want 2", len(got))
	}
	first, second := got[0], got[1]
	if first["id"] != "call_1" || first["name"] != "search" || first["provider_opaque"] != "sig" {
		t.Errorf("first entry identity = %v", first)
	}
	if in, _ := first["input"].(map[string]any); in["q"] != "cats" {
		t.Errorf("first input = %v, want the deltas joined into {q: cats}", first["input"])
	}
	if out, _ := first["output"].(map[string]any); out["hits"] != float64(3) {
		t.Errorf("first output = %v", first["output"])
	}
	if first["elapsed_ms"] != float64(42) {
		t.Errorf("first elapsed_ms = %v", first["elapsed_ms"])
	}
	if _, has := first["error"]; has {
		t.Errorf("first entry has an error: %v", first["error"])
	}
	if in, ok := second["input"].(map[string]any); !ok || len(in) != 0 {
		t.Errorf("second input = %v, want {} for a call with no argument deltas", second["input"])
	}
	if second["error"] != "clock broke" || second["elapsed_ms"] != float64(7) {
		t.Errorf("second entry result = %v", second)
	}
	if _, has := second["provider_opaque"]; has {
		t.Errorf("second entry has provider_opaque: %v", second)
	}
}

func TestToolCallAggregator_IgnoresMalformedAndOrphanChunks(t *testing.T) {
	t.Parallel()
	a := newToolCallAggregator()
	// Nothing open yet: a delta, an end and a result have no entry to land on.
	a.observe(toolChunk(providers.ChunkToolUseDelta, `{"partial_json":"{}"}`))
	a.observe(toolChunk(providers.ChunkToolUseEnd, `{}`))
	a.observe(toolChunk(providers.ChunkToolResult, `{"tool_use_id":"ghost","output":1}`))
	a.observe(toolChunk(providers.ChunkToolUseStart, `not json`))
	a.observe(toolChunk(providers.ChunkToolUseStart, `{"name":"no id"}`))
	if got := a.serialise(); got != nil {
		t.Fatalf("serialise() = %s, want nil: none of those opened a call", got)
	}

	a.observe(toolChunk(providers.ChunkToolUseStart, `{"id":"c","name":"n"}`))
	a.observe(toolChunk(providers.ChunkToolUseDelta, `not json`))
	a.observe(toolChunk(providers.ChunkToolUseDelta, `{"partial_json":"{\"a\":1}"}`))
	a.observe(toolChunk(providers.ChunkToolUseEnd, `{}`))
	a.observe(toolChunk(providers.ChunkToolResult, `not json`))
	a.observe(toolChunk(providers.ChunkToolResult, `{"tool_use_id":"other","output":"x"}`))

	var got []toolCallEntry
	if err := json.Unmarshal(a.serialise(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("entries = %d, want 1", len(got))
	}
	if string(got[0].Input) != `{"a":1}` {
		t.Errorf("input = %s, want only the well-formed delta", got[0].Input)
	}
	if got[0].Output != nil || got[0].Error != "" || got[0].ElapsedMs != 0 {
		t.Errorf("entry took a result that was not addressed to it: %+v", got[0])
	}
}

// Input that never became valid JSON (a call cut off at the output limit)
// stays on the record as the text that arrived, with its error. Dropping it
// took every other tool call on the turn with it.
func TestToolCallAggregator_BrokenInputIsKeptAsText(t *testing.T) {
	t.Parallel()
	a := newToolCallAggregator()
	a.observe(toolChunk(providers.ChunkToolUseStart, `{"id":"ok","name":"now"}`))
	a.observe(toolChunk(providers.ChunkToolUseEnd, `{}`))
	a.observe(toolChunk(providers.ChunkToolUseStart, `{"id":"c","name":"n"}`))
	a.observe(toolChunk(providers.ChunkToolUseDelta, `{"partial_json":"{\"truncated\":"}`))
	a.observe(toolChunk(providers.ChunkToolUseEnd, `{}`))
	a.observe(toolChunk(providers.ChunkToolResult, `{"tool_use_id":"c","error":"cut off"}`))

	var got []struct {
		ID    string          `json:"id"`
		Input json.RawMessage `json:"input"`
		Error string          `json:"error"`
	}
	if err := json.Unmarshal(a.serialise(), &got); err != nil {
		t.Fatalf("serialise output is not JSON: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want both calls on the record, got %d", len(got))
	}
	if string(got[1].Input) != `"{\"truncated\":"` || got[1].Error != "cut off" {
		t.Errorf("broken call = input %s error %q, want the raw text as a string and its error", got[1].Input, got[1].Error)
	}
}
