package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openai/openai-go/responses"

	"github.com/jdpedrie/psmith/server/providers"
)

func responsesTestDriver(t *testing.T, baseURL string) providers.StatelessProvider {
	t.Helper()
	d := newOpenAIDriverForTest(t, Config{APIKey: "test-key", BaseURL: baseURL})
	d.chatCompletions = false
	return d
}

func TestResponses_FullRequestTranslation(t *testing.T) {
	srv, seen := recordingServer(t, 200, "text/event-stream", responsesDone)
	p := responsesTestDriver(t, srv.URL)

	ch, err := p.Send(context.Background(), providers.SendRequest{
		ModelID:        "some-model",
		ConversationID: "conv-9",
		Messages: []providers.WireMessage{
			{Role: "system", Content: "be brief"},
			{Role: "system", Content: "second system"},
			{Role: "user", Content: "look it up"},
			{
				Role:     "assistant",
				Content:  "calling",
				Thinking: json.RawMessage(`{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"considered it"}]}`),
				ToolUses: []providers.ToolUseBlock{
					{ID: "call_1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)},
					{ID: "call_2", Name: "noargs"},
				},
			},
			{
				Role:    "user",
				Content: "and also this",
				ToolResults: []providers.ToolResultBlock{
					{ToolUseID: "call_1", Output: json.RawMessage(`{"answer":42}`)},
					{ToolUseID: "call_2", Error: "boom"},
				},
			},
			// Thinking this driver did not produce is not replayed.
			{Role: "assistant", Content: "foreign", Thinking: json.RawMessage(`[{"type":"thinking","thinking":"x"}]`)},
			{Role: "assistant", Content: "no id", Thinking: json.RawMessage(`{"type":"reasoning","summary":[{"type":"summary_text","text":"t"}]}`)},
			{Role: "assistant", Content: "no summary", Thinking: json.RawMessage(`{"id":"rs_2","type":"reasoning","summary":[]}`)},
			{
				Role: "user",
				Attachments: []providers.Attachment{
					{Kind: providers.AttachmentDocument, MimeType: "application/pdf", Data: []byte("PDF")},
					{Kind: providers.AttachmentImage, MimeType: "image/png", Data: []byte("PNG")},
				},
			},
		},
		Tools: []providers.ToolDef{
			{Name: "lookup", Description: "Look a thing up", InputSchema: json.RawMessage(`{"type":"object","required":["q"]}`)},
			{Name: "noargs"},
		},
		Settings: providers.CallSettings{
			Temperature:     f64Ptr(0.25),
			TopP:            f64Ptr(0.5),
			MaxOutputTokens: intPtr(900),
		},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := collect(ch)
	if len(got) != 2 || got[0].Type != providers.ChunkUsage || got[1].Type != providers.ChunkDone {
		t.Fatalf("chunks=%+v want usage then done", got)
	}

	if len(*seen) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(*seen))
	}
	req := (*seen)[0]
	if req.method != http.MethodPost || req.path != "/responses" {
		t.Errorf("request %s %s, want POST /responses", req.method, req.path)
	}
	if a := req.header.Get("Authorization"); a != "Bearer test-key" {
		t.Errorf("Authorization=%q", a)
	}

	jsonEqual(t, req.body, `{
		"model": "some-model",
		"stream": true,
		"instructions": "be brief",
		"prompt_cache_key": "conv-9",
		"temperature": 0.25,
		"top_p": 0.5,
		"max_output_tokens": 900,
		"input": [
			{"role": "system", "content": "second system"},
			{"role": "user", "content": "look it up"},
			{"type": "reasoning", "id": "rs_1", "summary": [{"type": "summary_text", "text": "considered it"}]},
			{"role": "assistant", "content": "calling"},
			{"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": "{\"q\":\"x\"}"},
			{"type": "function_call", "call_id": "call_2", "name": "noargs", "arguments": "{}"},
			{"type": "function_call_output", "call_id": "call_1", "output": "{\"answer\":42}"},
			{"type": "function_call_output", "call_id": "call_2", "output": "boom"},
			{"role": "user", "content": "and also this"},
			{"role": "assistant", "content": "foreign"},
			{"role": "assistant", "content": "no id"},
			{"role": "assistant", "content": "no summary"},
			{"role": "user", "content": [
				{"type": "input_image", "detail": "auto", "image_url": "data:image/png;base64,UE5H"}
			]}
		],
		"tools": [
			{"type": "function", "name": "lookup", "description": "Look a thing up", "strict": false,
				"parameters": {"type": "object", "required": ["q"]}},
			{"type": "function", "name": "noargs", "strict": false,
				"parameters": {"type": "object", "properties": {}}}
		]
	}`)
}

func TestResponses_RejectsUntranslatableRequests(t *testing.T) {
	srv, seen := recordingServer(t, 200, "text/event-stream", responsesDone)
	cases := []struct {
		name string
		req  providers.SendRequest
		want string
	}{
		{"no model", providers.SendRequest{}, "openai-compatible: build params: model_id is required"},
		{
			"unknown role",
			providers.SendRequest{ModelID: "m", Messages: []providers.WireMessage{{Role: "function"}}},
			`openai-compatible: build params: unsupported wire role "function"`,
		},
		{
			"tool schema not JSON",
			providers.SendRequest{ModelID: "m", Tools: []providers.ToolDef{{Name: "bad", InputSchema: json.RawMessage(`{"type":`)}}},
			`openai-compatible: build params: tool "bad" input schema: unexpected end of JSON input`,
		},
		{
			"tool schema null",
			providers.SendRequest{ModelID: "m", Tools: []providers.ToolDef{{Name: "nul", InputSchema: json.RawMessage(`null`)}}},
			`openai-compatible: build params: tool "nul" input schema must be an object`,
		},
	}
	for _, tc := range cases {
		ch, err := responsesTestDriver(t, srv.URL).Send(context.Background(), tc.req)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: err=%v want %q", tc.name, err, tc.want)
		}
		if ch != nil {
			t.Errorf("%s: failed Send returned a channel", tc.name)
		}
	}
	if len(*seen) != 0 {
		t.Errorf("upstream saw %d requests for sends that never translated", len(*seen))
	}
}

func responsesEvents(t *testing.T, raw ...string) []responses.ResponseStreamEventUnion {
	t.Helper()
	out := make([]responses.ResponseStreamEventUnion, len(raw))
	for i, r := range raw {
		if err := json.Unmarshal([]byte(r), &out[i]); err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
	}
	return out
}

func pump(t *testing.T, d *Driver, ctx context.Context, s *scriptedStream) []chunkView {
	t.Helper()
	out := make(chan providers.Chunk, 32)
	if d.pumpAttempt(ctx, s, out, nil) {
		t.Fatal("pumpAttempt asked for a retry with no retriable predicate")
	}
	close(out)
	return collect(out)
}

func TestPumpAttempt_EventTranslation(t *testing.T) {
	d := &Driver{}
	ctx := context.Background()

	t.Run("summary text falls back to the text field", func(t *testing.T) {
		got := pump(t, d, ctx, &scriptedStream{events: responsesEvents(t,
			`{"type":"response.created","response":{"id":"r"}}`,
			`{"type":"response.reasoning_summary.delta","delta":"from delta"}`,
			`{"type":"response.reasoning_summary_text.delta","text":"from text"}`,
			`{"type":"response.output_item.done","item":{"type":"message","id":"m"}}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":1}"}}`,
		)})
		assertChunks(t, got, []chunkView{
			{providers.ChunkThinking, `{"text":"from delta"}`},
			{providers.ChunkThinking, `{"text":"from text"}`},
			{providers.ChunkToolUseStart, `{"id":"call_1","name":"lookup"}`},
			{providers.ChunkToolUseDelta, `{"partial_json":"{\"q\":1}"}`},
			{providers.ChunkToolUseEnd, `{}`},
			// No response.completed: a terminator is synthesized.
			{providers.ChunkDone, `{}`},
		})
	})

	t.Run("response.failed carries the upstream message", func(t *testing.T) {
		got := pump(t, d, ctx, &scriptedStream{events: responsesEvents(t,
			`{"type":"response.failed","response":{"id":"r","error":{"code":"server_error","message":"model crashed"}}}`,
		)})
		assertChunks(t, got, []chunkView{
			{providers.ChunkError, `{"message":"model crashed"}`},
			{providers.ChunkDone, `{}`},
		})
	})

	t.Run("response.failed without a message", func(t *testing.T) {
		got := pump(t, d, ctx, &scriptedStream{events: responsesEvents(t,
			`{"type":"response.failed","response":{"id":"r"}}`,
		)})
		assertChunks(t, got, []chunkView{
			{providers.ChunkError, `{"message":"response failed"}`},
			{providers.ChunkDone, `{}`},
		})
	})

	t.Run("plan usage rewords a failed response by its code", func(t *testing.T) {
		plan := &Driver{quirks: Quirks{PlanUsage: true}}
		got := pump(t, plan, ctx, &scriptedStream{events: responsesEvents(t,
			`{"type":"response.failed","response":{"id":"r","error":{"code":"subscription_sharing_user_not_eligible","message":"nope"}}}`,
		)})
		if len(got) != 2 || got[0].Type != providers.ChunkError || !strings.Contains(got[0].Payload, "needs Plus or Pro") {
			t.Errorf("chunks=%+v, want the eligibility wording", got)
		}
	})

	t.Run("stream error after output", func(t *testing.T) {
		got := pump(t, d, ctx, &scriptedStream{
			events: responsesEvents(t, `{"type":"response.output_text.delta","delta":"par"}`),
			err:    errors.New("connection reset"),
		})
		assertChunks(t, got, []chunkView{
			{providers.ChunkText, `{"text":"par"}`},
			{providers.ChunkError, `{"message":"connection reset"}`},
		})
	})

	t.Run("cancelled context stops at the first event", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		s := &scriptedStream{events: responsesEvents(t,
			`{"type":"response.output_text.delta","delta":"never"}`,
			`{"type":"response.output_text.delta","delta":"delivered"}`,
		)}
		assertChunks(t, pump(t, d, cctx, s), []chunkView{
			{providers.ChunkError, `{"message":"context canceled"}`},
		})
		if s.i != 1 {
			t.Errorf("read %d events after cancellation", s.i)
		}
	})

	t.Run("a cancelled context is never retried", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		out := make(chan providers.Chunk, 4)
		retry := d.pumpAttempt(cctx, &scriptedStream{err: errors.New("reasoning.summary rejected")}, out, func(error) bool { return true })
		close(out)
		if retry {
			t.Error("retried on a cancelled context")
		}
		assertChunks(t, collect(out), []chunkView{{providers.ChunkError, `{"message":"reasoning.summary rejected"}`}})
	})
}

func TestEmitResponsesUsage(t *testing.T) {
	usageOf := func(raw, reason string) (providers.Usage, bool) {
		var u responses.ResponseUsage
		if err := json.Unmarshal([]byte(raw), &u); err != nil {
			t.Fatal(err)
		}
		out := make(chan providers.Chunk, 1)
		emitResponsesUsage(out, u, reason)
		close(out)
		c, ok := <-out
		if !ok {
			return providers.Usage{}, false
		}
		if c.Type != providers.ChunkUsage {
			t.Fatalf("chunk type %q", c.Type)
		}
		var got providers.Usage
		if err := json.Unmarshal(c.Payload, &got); err != nil {
			t.Fatal(err)
		}
		return got, true
	}

	if _, ok := usageOf(`{}`, "max_output_tokens"); ok {
		t.Error("an all-zero usage emitted a chunk")
	}

	got, ok := usageOf(`{"input_tokens":100,"output_tokens":20,"total_tokens":120,"input_tokens_details":{"cached_tokens":60},"output_tokens_details":{"reasoning_tokens":7}}`, "max_output_tokens")
	if !ok {
		t.Fatal("no usage chunk")
	}
	if *got.InputTokens != 40 || *got.OutputTokens != 20 {
		t.Errorf("input=%d output=%d, want 40 fresh and 20", *got.InputTokens, *got.OutputTokens)
	}
	if got.CacheReadTokens == nil || *got.CacheReadTokens != 60 {
		t.Errorf("cache read=%v want 60", got.CacheReadTokens)
	}
	if got.ReasoningTokens == nil || *got.ReasoningTokens != 7 {
		t.Errorf("reasoning=%v want 7", got.ReasoningTokens)
	}
	if got.FinishReason == nil || *got.FinishReason != "max_output_tokens" {
		t.Errorf("finish reason=%v", got.FinishReason)
	}
	if len(got.ProviderRaw) == 0 {
		t.Error("provider_raw missing")
	}

	got, ok = usageOf(`{"input_tokens":5,"output_tokens":1,"total_tokens":6,"input_tokens_details":{"cached_tokens":8}}`, "")
	if !ok || *got.InputTokens != 0 {
		t.Errorf("input=%v, want 0 when cached exceeds the total", got.InputTokens)
	}
	if got.ReasoningTokens != nil || got.FinishReason != nil {
		t.Errorf("reasoning and finish reason should be absent: %+v", got)
	}
}

func TestDecodeReasoningItem(t *testing.T) {
	if _, ok := decodeReasoningItem(nil); ok {
		t.Error("nil blob decoded")
	}
	if _, ok := decodeReasoningItem(json.RawMessage(`{"id":`)); ok {
		t.Error("truncated JSON decoded")
	}
	item, ok := decodeReasoningItem(json.RawMessage(`{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"t"}]}`))
	if !ok || item.ID != "rs_1" || len(item.Summary) != 1 || item.Summary[0].Text != "t" {
		t.Errorf("item=%+v ok=%v", item, ok)
	}
}
