package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/openai/openai-go"

	"github.com/jdpedrie/psmith/server/providers"
)

// jsonEqual compares two JSON documents structurally.
func jsonEqual(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got is not JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want is not JSON: %v\n%s", err, want)
	}
	if !reflect.DeepEqual(g, w) {
		gb, _ := json.MarshalIndent(g, "", " ")
		wb, _ := json.MarshalIndent(w, "", " ")
		t.Errorf("JSON mismatch\n got: %s\nwant: %s", gb, wb)
	}
}

// sentRequest is what a recording server saw.
type sentRequest struct {
	method string
	path   string
	header http.Header
	body   []byte
}

// recordingServer records every request and answers with reply.
func recordingServer(t *testing.T, status int, contentType, reply string) (*httptest.Server, *[]sentRequest) {
	t.Helper()
	var seen []sentRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, sentRequest{r.Method, r.URL.Path, r.Header.Clone(), body})
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

const chatDone = "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"

func chatDriver(t *testing.T, cfg Config) providers.StatelessProvider {
	t.Helper()
	return newOpenAIDriverForTest(t, cfg)
}

type chunkView struct {
	Type    providers.ChunkType
	Payload string
}

func collect(ch <-chan providers.Chunk) []chunkView {
	var out []chunkView
	for c := range ch {
		out = append(out, chunkView{c.Type, string(c.Payload)})
	}
	return out
}

func assertChunks(t *testing.T, got, want []chunkView) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("chunks mismatch\n got: %+v\nwant: %+v", got, want)
	}
}

func TestChat_FullRequestTranslation(t *testing.T) {
	srv, seen := recordingServer(t, 200, "text/event-stream", chatDone)
	p := chatDriver(t, Config{APIKey: "test-key", BaseURL: srv.URL})

	tier := providers.ServiceTierStandard
	isText := true
	ch, err := p.Send(context.Background(), providers.SendRequest{
		ModelID: "some-model",
		Messages: []providers.WireMessage{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: "look it up"},
			{
				Role:    "assistant",
				Content: "calling",
				ToolUses: []providers.ToolUseBlock{
					{ID: "call_1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)},
					{ID: "call_2", Name: "noargs"},
					{ID: "call_3", Name: "silent"},
				},
			},
			{
				Role:    "user",
				Content: "prose riding with tool results is not sent on this surface",
				ToolResults: []providers.ToolResultBlock{
					{ToolUseID: "call_1", Output: json.RawMessage(`{"answer":42}`)},
					{ToolUseID: "call_2", Output: json.RawMessage(`{"ignored":true}`), Error: "boom"},
					{ToolUseID: "call_3"},
				},
			},
			{
				Role:    "user",
				Content: "what is this",
				Attachments: []providers.Attachment{
					{Kind: providers.AttachmentDocument, MimeType: "application/pdf", Data: []byte("PDF")},
					{Kind: providers.AttachmentImage, MimeType: "image/png", Data: []byte("PNG")},
					{Kind: providers.AttachmentImage, MimeType: "image/png"},
				},
			},
			{
				Role: "user",
				Attachments: []providers.Attachment{
					{Kind: providers.AttachmentImage, MimeType: "image/jpeg", Data: []byte("JPG")},
				},
			},
		},
		Tools: []providers.ToolDef{
			{
				Name:        "lookup",
				Description: "Look a thing up",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
			},
			{Name: "noargs"},
			{Name: "silent", InputSchema: json.RawMessage(`[1,2]`)},
		},
		Settings: providers.CallSettings{
			MaxOutputTokens: intPtr(512),
			TopK:            intPtr(40),
			Thinking:        &providers.ThinkingSettings{Effort: providers.ThinkingEffortHigh},
			OpenAI: &providers.OpenAIExtras{
				ServiceTier:    &tier,
				ResponseFormat: &providers.ResponseFormat{Text: &isText},
			},
		},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	assertChunks(t, collect(ch), []chunkView{{providers.ChunkDone, `{}`}})

	if len(*seen) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(*seen))
	}
	req := (*seen)[0]
	if req.method != http.MethodPost || req.path != "/chat/completions" {
		t.Errorf("request %s %s, want POST /chat/completions", req.method, req.path)
	}
	if got := req.header.Get("Authorization"); got != "Bearer test-key" {
		t.Errorf("Authorization=%q", got)
	}
	if got := req.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type=%q", got)
	}

	jsonEqual(t, req.body, `{
		"model": "some-model",
		"stream": true,
		"stream_options": {"include_usage": true},
		"max_completion_tokens": 512,
		"reasoning_effort": "high",
		"service_tier": "default",
		"messages": [
			{"role": "system", "content": "be brief"},
			{"role": "user", "content": "look it up"},
			{"role": "assistant", "content": "calling", "tool_calls": [
				{"id": "call_1", "type": "function", "function": {"name": "lookup", "arguments": "{\"q\":\"x\"}"}},
				{"id": "call_2", "type": "function", "function": {"name": "noargs", "arguments": "{}"}},
				{"id": "call_3", "type": "function", "function": {"name": "silent", "arguments": "{}"}}
			]},
			{"role": "tool", "tool_call_id": "call_1", "content": "{\"answer\":42}"},
			{"role": "tool", "tool_call_id": "call_2", "content": "boom"},
			{"role": "tool", "tool_call_id": "call_3", "content": ""},
			{"role": "user", "content": [
				{"type": "image_url", "image_url": {"url": "data:image/png;base64,UE5H"}},
				{"type": "text", "text": "what is this"}
			]},
			{"role": "user", "content": [
				{"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,SlBH"}}
			]}
		],
		"tools": [
			{"type": "function", "function": {
				"name": "lookup", "description": "Look a thing up",
				"parameters": {"type": "object", "properties": {"q": {"type": "string"}}}
			}},
			{"type": "function", "function": {"name": "noargs"}},
			{"type": "function", "function": {"name": "silent"}}
		]
	}`)
}

func TestChat_ServiceTierMapping(t *testing.T) {
	cases := []struct {
		tier providers.ServiceTier
		want string
	}{
		{providers.ServiceTierAuto, `"auto"`},
		{providers.ServiceTierStandard, `"default"`},
		{providers.ServiceTierPriority, `"priority"`},
		{providers.ServiceTierUnspecified, ""},
		{providers.ServiceTier(99), ""},
	}
	for _, tc := range cases {
		for _, surface := range []string{"chat", "responses"} {
			path, done := "/chat/completions", chatDone
			if surface == "responses" {
				path, done = "/responses", responsesDone
			}
			srv, captured := captureRequest(t, path, done)
			p, err := New(providers.Deps{}, validConfig(t, srv.URL, ""))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if surface == "responses" {
				forceResponsesAPI(t, p)
			}
			tier := tc.tier
			ch, err := p.(providers.StatelessProvider).Send(context.Background(), providers.SendRequest{
				ModelID:  "m",
				Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
				Settings: providers.CallSettings{OpenAI: &providers.OpenAIExtras{ServiceTier: &tier}},
			})
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			collect(ch)
			got := string(sentBody(t, *captured)["service_tier"])
			if got != tc.want {
				t.Errorf("%s tier %d: service_tier=%q want %q", surface, tc.tier, got, tc.want)
			}
		}
	}
}

func TestChatResponseFormat(t *testing.T) {
	yes := true
	if _, ok := chatResponseFormat(nil); ok {
		t.Error("nil format reported as set")
	}
	if _, ok := chatResponseFormat(&providers.ResponseFormat{}); ok {
		t.Error("empty format reported as set")
	}
	if _, ok := chatResponseFormat(&providers.ResponseFormat{Text: &yes}); ok {
		t.Error("text format should be left to the API default")
	}

	// Schema bytes that are not JSON go out as given, for the API to reject.
	rf, ok := chatResponseFormat(&providers.ResponseFormat{
		JSONSchema: &providers.JSONSchema{Name: "bare", Schema: []byte(`{"type":`)},
	})
	if !ok || rf.OfJSONSchema == nil {
		t.Fatalf("json_schema format not produced: ok=%v", ok)
	}
	raw, isRaw := rf.OfJSONSchema.JSONSchema.Schema.(json.RawMessage)
	if !isRaw || string(raw) != `{"type":` {
		t.Errorf("schema=%#v, want the raw bytes", rf.OfJSONSchema.JSONSchema.Schema)
	}
	if rf.OfJSONSchema.JSONSchema.Description.Valid() || rf.OfJSONSchema.JSONSchema.Strict.Valid() {
		t.Error("description and strict should stay unset when not given")
	}

	rf, ok = chatResponseFormat(&providers.ResponseFormat{JSONSchema: &providers.JSONSchema{Name: "noschema"}})
	if !ok || rf.OfJSONSchema.JSONSchema.Name != "noschema" || rf.OfJSONSchema.JSONSchema.Schema != nil {
		t.Errorf("schema-less format = %+v ok=%v", rf.OfJSONSchema, ok)
	}
}

func TestChat_RejectsUntranslatableRequests(t *testing.T) {
	srv, seen := recordingServer(t, 200, "text/event-stream", chatDone)
	cases := []struct {
		name string
		req  providers.SendRequest
		want string
	}{
		{"no model", providers.SendRequest{}, "openai-compatible: build chat params: model_id is required"},
		{
			"unknown role",
			providers.SendRequest{ModelID: "m", Messages: []providers.WireMessage{{Role: "tool"}}},
			`openai-compatible: build chat params: unsupported wire role "tool"`,
		},
	}
	for _, tc := range cases {
		ch, err := chatDriver(t, Config{APIKey: "k", BaseURL: srv.URL}).Send(context.Background(), tc.req)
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

func chatLine(delta, finish string) string {
	return `data: {"id":"x","object":"chat.completion.chunk","created":0,"model":"m","choices":[{"index":0,"delta":` + delta + `,"finish_reason":"` + finish + `"}]}` + "\n\n"
}

func TestChat_StreamsToolCallsAndReasoning(t *testing.T) {
	sse := chatLine(`{"reasoning":"think "}`, "") +
		chatLine(`{"reasoning_content":"deep"}`, "") +
		chatLine(`{"reasoning":"a","reasoning_content":"b"}`, "") +
		chatLine(`{"reasoning":null,"reasoning_content":{"not":"a string"}}`, "") +
		chatLine(`{"reasoning":""}`, "") +
		chatLine(`{"content":"hi"}`, "") +
		chatLine(`{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"lookup","arguments":""}}]}`, "") +
		chatLine(`{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]}`, "") +
		chatLine(`{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}`, "") +
		// A gateway that names the function before it assigns an id.
		chatLine(`{"tool_calls":[{"index":1,"function":{"name":"second","arguments":"{}"}}]}`, "") +
		// Arguments for an index that never announced itself open no call.
		chatLine(`{"tool_calls":[{"index":2,"function":{"arguments":"orphan"}}]}`, "") +
		chatLine(`{}`, "tool_calls") +
		`data: {"id":"x","object":"chat.completion.chunk","created":0,"model":"m","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}` + "\n\n" +
		"data: [DONE]\n\n"
	srv, _ := recordingServer(t, 200, "text/event-stream", sse)

	ch, err := chatDriver(t, Config{APIKey: "k", BaseURL: srv.URL}).Send(context.Background(), providers.SendRequest{
		ModelID: "m", Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := collect(ch)
	if len(got) < 2 {
		t.Fatalf("chunks=%+v", got)
	}
	usage := got[len(got)-2]
	got = append(got[:len(got)-2], got[len(got)-1])
	assertChunks(t, got, []chunkView{
		{providers.ChunkThinking, `{"text":"think "}`},
		{providers.ChunkThinking, `{"text":"deep"}`},
		{providers.ChunkThinking, `{"text":"ab"}`},
		{providers.ChunkText, `{"text":"hi"}`},
		{providers.ChunkToolUseStart, `{"id":"call_a","name":"lookup"}`},
		{providers.ChunkToolUseDelta, `{"partial_json":"{\"q\":"}`},
		{providers.ChunkToolUseDelta, `{"partial_json":"1}"}`},
		{providers.ChunkToolUseStart, `{"id":"","name":"second"}`},
		{providers.ChunkToolUseDelta, `{"partial_json":"{}"}`},
		{providers.ChunkToolUseDelta, `{"partial_json":"orphan"}`},
		{providers.ChunkToolUseEnd, `{}`},
		{providers.ChunkToolUseEnd, `{}`},
		{providers.ChunkDone, `{}`},
	})

	if usage.Type != providers.ChunkUsage {
		t.Fatalf("second-to-last chunk is %q, want usage", usage.Type)
	}
	var u providers.Usage
	if err := json.Unmarshal([]byte(usage.Payload), &u); err != nil {
		t.Fatalf("usage: %v", err)
	}
	if u.InputTokens == nil || *u.InputTokens != 10 || u.OutputTokens == nil || *u.OutputTokens != 4 {
		t.Errorf("usage=%s", usage.Payload)
	}
	if u.CacheReadTokens != nil || u.ReasoningTokens != nil {
		t.Errorf("cache and reasoning counts should be absent when upstream reports none: %s", usage.Payload)
	}
	if u.FinishReason == nil || *u.FinishReason != "tool_calls" {
		t.Errorf("finish_reason=%v want tool_calls", u.FinishReason)
	}
}

func TestEmitChatUsage_ClampsAndOmitsFinishReason(t *testing.T) {
	var u sdk.CompletionUsage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5,"prompt_tokens_details":{"cached_tokens":9}}`), &u); err != nil {
		t.Fatal(err)
	}
	out := make(chan providers.Chunk, 1)
	emitChatUsage(out, u, "")
	c := <-out
	var got providers.Usage
	if err := json.Unmarshal(c.Payload, &got); err != nil {
		t.Fatal(err)
	}
	if c.Type != providers.ChunkUsage || got.InputTokens == nil || *got.InputTokens != 0 {
		t.Errorf("input tokens = %v, want 0 when cached exceeds prompt", got.InputTokens)
	}
	if got.CacheReadTokens == nil || *got.CacheReadTokens != 9 {
		t.Errorf("cache read = %v want 9", got.CacheReadTokens)
	}
	if got.FinishReason != nil {
		t.Errorf("finish reason = %q, want none", *got.FinishReason)
	}
	if len(got.ProviderRaw) == 0 {
		t.Error("provider_raw missing")
	}
}

// A call still open when the stream closes without a finish_reason is
// ended before the terminator, so the consumer never holds a dangling call.
func TestChat_StreamClosesWithOpenToolCall(t *testing.T) {
	sse := chatLine(`{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"lookup","arguments":"{}"}}]}`, "") +
		"data: [DONE]\n\n"
	srv, _ := recordingServer(t, 200, "text/event-stream", sse)
	ch, err := chatDriver(t, Config{APIKey: "k", BaseURL: srv.URL}).Send(context.Background(), providers.SendRequest{
		ModelID: "m", Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	assertChunks(t, collect(ch), []chunkView{
		{providers.ChunkToolUseStart, `{"id":"call_a","name":"lookup"}`},
		{providers.ChunkToolUseDelta, `{"partial_json":"{}"}`},
		{providers.ChunkToolUseEnd, `{}`},
		{providers.ChunkDone, `{}`},
	})
}

func TestChat_UpstreamFailures(t *testing.T) {
	t.Run("http error", func(t *testing.T) {
		srv, _ := recordingServer(t, 429, "application/json", `{"error":{"message":"slow down","type":"rate_limit","code":"rate_limited"}}`)
		ch, err := chatDriver(t, Config{APIKey: "k", BaseURL: srv.URL}).Send(context.Background(), providers.SendRequest{
			ModelID: "m", Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		got := collect(ch)
		if len(got) != 1 || got[0].Type != providers.ChunkError {
			t.Fatalf("chunks=%+v want one error", got)
		}
		if !strings.Contains(got[0].Payload, "429") || !strings.Contains(got[0].Payload, "slow down") {
			t.Errorf("error payload %s should carry the status and upstream message", got[0].Payload)
		}
	})

	t.Run("malformed event mid-stream", func(t *testing.T) {
		sse := chatLine(`{"content":"par"}`, "") + "data: {not json\n\n"
		srv, _ := recordingServer(t, 200, "text/event-stream", sse)
		ch, err := chatDriver(t, Config{APIKey: "k", BaseURL: srv.URL}).Send(context.Background(), providers.SendRequest{
			ModelID: "m", Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		got := collect(ch)
		if len(got) != 2 || got[0] != (chunkView{providers.ChunkText, `{"text":"par"}`}) || got[1].Type != providers.ChunkError {
			t.Fatalf("chunks=%+v want the text then an error, no done", got)
		}
	})
}

type scriptedChatStream struct {
	events []sdk.ChatCompletionChunk
	i      int
	err    error
	closed bool
}

func (s *scriptedChatStream) Next() bool {
	if s.i >= len(s.events) {
		return false
	}
	s.i++
	return true
}
func (s *scriptedChatStream) Current() sdk.ChatCompletionChunk { return s.events[s.i-1] }
func (s *scriptedChatStream) Err() error                       { return s.err }
func (s *scriptedChatStream) Close() error                     { s.closed = true; return nil }

func TestPumpChatStream_CancelledContextStopsWithError(t *testing.T) {
	var ev sdk.ChatCompletionChunk
	if err := json.Unmarshal([]byte(`{"choices":[{"index":0,"delta":{"content":"never delivered"}}]}`), &ev); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &scriptedChatStream{events: []sdk.ChatCompletionChunk{ev, ev}}
	out := make(chan providers.Chunk, 8)
	(&Driver{}).pumpChatStream(ctx, stream, out)

	assertChunks(t, collect(out), []chunkView{
		{providers.ChunkError, `{"message":"context canceled"}`},
	})
	if !stream.closed {
		t.Error("stream was not closed")
	}
	if stream.i != 1 {
		t.Errorf("read %d events after cancellation, want to stop at the first", stream.i)
	}
}

func TestPumpChatStream_StreamErrorAfterToolStart(t *testing.T) {
	var ev sdk.ChatCompletionChunk
	if err := json.Unmarshal([]byte(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"n"}}]}}]}`), &ev); err != nil {
		t.Fatal(err)
	}
	out := make(chan providers.Chunk, 8)
	(&Driver{}).pumpChatStream(context.Background(), &scriptedChatStream{
		events: []sdk.ChatCompletionChunk{ev}, err: errors.New("connection reset"),
	}, out)
	assertChunks(t, collect(out), []chunkView{
		{providers.ChunkToolUseStart, `{"id":"c","name":"n"}`},
		{providers.ChunkToolUseEnd, `{}`},
		{providers.ChunkError, `{"message":"connection reset"}`},
	})
}

func TestEmit_UnmarshalablePayloadBecomesEmptyObject(t *testing.T) {
	out := make(chan providers.Chunk, 1)
	emit(out, providers.ChunkText, map[string]any{"bad": make(chan int)})
	c := <-out
	if c.Type != providers.ChunkText || string(c.Payload) != `{}` {
		t.Errorf("chunk=%q %s, want an empty object payload", c.Type, c.Payload)
	}
}

// Presets that register a body-fields hook with nothing to add yet must
// send the plain request.
func TestQuirks_NoOpBodyFieldHooksAddNothing(t *testing.T) {
	for _, preset := range []PresetID{PresetMistral, PresetPerplexity} {
		srv, seen := recordingServer(t, 200, "text/event-stream", chatDone)
		ch, err := chatDriver(t, Config{APIKey: "k", BaseURL: srv.URL, PresetID: preset}).Send(context.Background(), providers.SendRequest{
			ModelID: "m", Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
			Settings: providers.CallSettings{Thinking: &providers.ThinkingSettings{Effort: providers.ThinkingEffortOff}},
		})
		if err != nil {
			t.Fatalf("%s Send: %v", preset, err)
		}
		collect(ch)
		if len(*seen) != 1 {
			t.Fatalf("%s: %d requests", preset, len(*seen))
		}
		jsonEqual(t, (*seen)[0].body, `{
			"model": "m",
			"stream": true,
			"stream_options": {"include_usage": true},
			"messages": [{"role": "user", "content": "hi"}]
		}`)
	}
}
