package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/modelmeta"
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

func TestSend_FullRequestTranslation(t *testing.T) {
	var body []byte
	var header http.Header
	var method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		header = r.Header.Clone()
		method, path = r.Method, r.URL.Path
		sseEvents(w, [2]string{"message_stop", `{"type":"message_stop"}`})
	}))
	defer srv.Close()

	d := newTestDriver(t, srv.URL, nil)
	temp, topP, topK, maxOut := 0.3, 0.9, 12, 777
	off := false
	ch, err := d.Send(context.Background(), providers.SendRequest{
		ModelID: "claude-sonnet-4-5",
		Messages: []providers.WireMessage{
			{Role: "system", Content: "sys one"},
			{Role: "system", Content: "sys two"},
			{Role: "user", Content: "look this up"},
			{
				Role:     "assistant",
				Content:  "calling",
				Thinking: json.RawMessage(`[{"type":"thinking","thinking":"hmm","signature":"sig1"},{"type":"redacted_thinking","data":"opaque"},{"type":"future_kind"}]`),
				ToolUses: []providers.ToolUseBlock{
					{ID: "toolu_1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)},
					{ID: "toolu_2", Name: "noargs"},
				},
			},
			{
				Role: "user",
				ToolResults: []providers.ToolResultBlock{
					{
						ToolUseID: "toolu_1",
						Output:    json.RawMessage(`{"answer":42}`),
						Attachments: []providers.Attachment{
							{Kind: providers.AttachmentImage, MimeType: "image/png", Data: []byte("PNG")},
							{Kind: providers.AttachmentDocument, MimeType: "application/pdf", Data: []byte("PDF")},
							{Kind: providers.AttachmentImage, MimeType: "image/png"},
						},
					},
					{ToolUseID: "toolu_2", Output: json.RawMessage(`{"ignored":true}`), Error: "boom"},
				},
				Attachments: []providers.Attachment{
					{Kind: providers.AttachmentImage, MimeType: "image/jpeg", URL: "https://example.test/x.jpg"},
					{Kind: providers.AttachmentDocument, MimeType: "text/plain", Data: []byte("txt")},
				},
			},
		},
		Settings: providers.CallSettings{
			Temperature:     &temp,
			TopP:            &topP,
			TopK:            &topK,
			MaxOutputTokens: &maxOut,
			StopSequences:   []string{"END", "STOP"},
			Anthropic:       &providers.AnthropicExtras{CacheEnabled: &off},
		},
		Tools: []providers.ToolDef{
			{
				Name:        "lookup",
				Description: "Look a thing up",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := drainChunks(t, ch)
	if len(got) != 1 || got[0].Type != providers.ChunkDone {
		t.Fatalf("chunks=%+v want a single done", got)
	}

	if method != http.MethodPost || path != "/v1/messages" {
		t.Errorf("request %s %s, want POST /v1/messages", method, path)
	}
	if k := header.Get("X-Api-Key"); k != "sk-test" {
		t.Errorf("X-Api-Key=%q want sk-test", k)
	}
	if v := header.Get("Anthropic-Version"); v == "" {
		t.Error("Anthropic-Version header missing")
	}
	if ct := header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type=%q", ct)
	}

	jsonEqual(t, body, `{
		"model": "claude-sonnet-4-5",
		"stream": true,
		"max_tokens": 777,
		"temperature": 0.3,
		"top_p": 0.9,
		"top_k": 12,
		"stop_sequences": ["END", "STOP"],
		"system": [
			{"type": "text", "text": "sys one"},
			{"type": "text", "text": "sys two"}
		],
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "look this up"}]},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "hmm", "signature": "sig1"},
				{"type": "redacted_thinking", "data": "opaque"},
				{"type": "text", "text": "calling"},
				{"type": "tool_use", "id": "toolu_1", "name": "lookup", "input": {"q": "x"}},
				{"type": "tool_use", "id": "toolu_2", "name": "noargs", "input": {}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "toolu_1", "is_error": false, "content": [
					{"type": "text", "text": "{\"answer\":42}"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "UE5H"}}
				]},
				{"type": "tool_result", "tool_use_id": "toolu_2", "is_error": true, "content": [
					{"type": "text", "text": "boom"}
				]}
			]}
		],
		"tools": [
			{"name": "lookup", "description": "Look a thing up", "input_schema": {
				"type": "object", "properties": {"q": {"type": "string"}}, "required": ["q"]
			}}
		]
	}`)
}

func TestSend_DefaultMaxTokensAndEmptyUserTurn(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		sseEvents(w, [2]string{"message_stop", `{"type":"message_stop"}`})
	}))
	defer srv.Close()

	d := newTestDriver(t, srv.URL, nil)
	ch, err := d.Send(context.Background(), providers.SendRequest{
		ModelID:  "claude-sonnet-4-5",
		Messages: []providers.WireMessage{{Role: "user"}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	drainChunks(t, ch)

	// A user turn with nothing in it still needs one block: the API
	// rejects an empty content array.
	jsonEqual(t, body, `{
		"model": "claude-sonnet-4-5",
		"stream": true,
		"max_tokens": `+itoa(defaultMaxOutputTokens)+`,
		"messages": [{"role": "user", "content": [{"type": "text", "text": ""}]}]
	}`)
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestSend_RejectsUntranslatableRequests(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		sseEvents(w, [2]string{"message_stop", `{"type":"message_stop"}`})
	}))
	defer srv.Close()
	d := newTestDriver(t, srv.URL, nil)

	cases := []struct {
		name    string
		req     providers.SendRequest
		wantErr string
	}{
		{
			name: "unknown role",
			req: providers.SendRequest{Messages: []providers.WireMessage{
				{Role: "tool", Content: "x"},
			}},
			wantErr: `anthropic: unsupported role "tool"`,
		},
		{
			name: "stored thinking is not an array",
			req: providers.SendRequest{Messages: []providers.WireMessage{
				{Role: "assistant", Content: "x", Thinking: json.RawMessage(`{"type":"thinking"}`)},
			}},
			wantErr: "anthropic: parse stored thinking",
		},
		{
			name: "tool schema is not JSON",
			req: providers.SendRequest{
				Messages: []providers.WireMessage{{Role: "user", Content: "x"}},
				Tools:    []providers.ToolDef{{Name: "bad", InputSchema: json.RawMessage(`{"type":`)}},
			},
			wantErr: `anthropic: tool "bad" input schema`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.ModelID = "claude-sonnet-4-5"
			ch, err := d.Send(context.Background(), tc.req)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err=%v want it to contain %q", err, tc.wantErr)
			}
			if ch != nil {
				t.Error("a failed Send returned a channel")
			}
		})
	}
	if hits != 0 {
		t.Errorf("upstream was called %d times for requests that never translated", hits)
	}
}

func TestCountTokens_RequestShapeAndBadRole(t *testing.T) {
	var body []byte
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		path = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"input_tokens": 321}`))
	}))
	defer srv.Close()
	d := newTestDriver(t, srv.URL, nil)

	n, err := d.CountTokens(context.Background(), "claude-sonnet-4-5", []providers.WireMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
	})
	if err != nil {
		t.Fatalf("CountTokens: %v", err)
	}
	if n != 321 {
		t.Errorf("n=%d want 321", n)
	}
	if path != "/v1/messages/count_tokens" {
		t.Errorf("path=%q", path)
	}
	jsonEqual(t, body, `{
		"model": "claude-sonnet-4-5",
		"system": [{"type": "text", "text": "sys"}],
		"messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]
	}`)

	body = nil
	if _, err := d.CountTokens(context.Background(), "m", []providers.WireMessage{{Role: "function"}}); err == nil ||
		!strings.Contains(err.Error(), `unsupported role "function"`) {
		t.Errorf("err=%v want unsupported role", err)
	}
	if body != nil {
		t.Error("upstream was called for a prefix that never translated")
	}
}

const messageStartEvent = `{"type":"message_start","message":{"id":"msg_c","type":"message","role":"assistant","content":[],"model":"m","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":11,"output_tokens":0,"cache_creation_input_tokens":3,"cache_read_input_tokens":5,"server_tool_use":{"web_search_requests":0},"service_tier":"standard"}}}`

func TestSend_SignatureUnknownDeltaAndUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sseEvents(w,
			[2]string{"message_start", messageStartEvent},
			[2]string{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`},
			[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"why"}}`},
			[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SIG=="}}`},
			[2]string{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			[2]string{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`},
			[2]string{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"char_location","cited_text":"c","document_index":0,"document_title":"d","start_char_index":0,"end_char_index":1}}}`},
			[2]string{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"answer"}}`},
			[2]string{"content_block_stop", `{"type":"content_block_stop","index":1}`},
			[2]string{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"input_tokens":11,"output_tokens":7,"cache_creation_input_tokens":3,"cache_read_input_tokens":5,"server_tool_use":{"web_search_requests":0}}}`},
			[2]string{"message_stop", `{"type":"message_stop"}`},
		)
	}))
	defer srv.Close()

	d := newTestDriver(t, srv.URL, nil)
	ch, err := d.Send(context.Background(), providers.SendRequest{
		ModelID:  "claude-sonnet-4-5",
		Messages: []providers.WireMessage{{Role: "user", Content: "x"}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := drainChunks(t, ch)

	want := []struct {
		typ     providers.ChunkType
		payload string
	}{
		{providers.ChunkThinking, `{"text":"why"}`},
		{providers.ChunkThinkingSignature, `{"signature":"SIG=="}`},
		{providers.ChunkText, `{"text":"answer"}`},
		{providers.ChunkUsage, ""},
		{providers.ChunkDone, `{}`},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d chunks want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Type != w.typ {
			t.Errorf("chunk %d type=%q want %q", i, got[i].Type, w.typ)
		}
		if w.payload != "" && string(got[i].Payload) != w.payload {
			t.Errorf("chunk %d payload=%s want %s", i, got[i].Payload, w.payload)
		}
	}

	var u providers.Usage
	if err := json.Unmarshal(got[3].Payload, &u); err != nil {
		t.Fatalf("usage payload: %v", err)
	}
	if u.InputTokens == nil || *u.InputTokens != 11 ||
		u.OutputTokens == nil || *u.OutputTokens != 7 ||
		u.CacheReadTokens == nil || *u.CacheReadTokens != 5 ||
		u.CacheWriteTokens == nil || *u.CacheWriteTokens != 3 {
		t.Errorf("usage=%s", got[3].Payload)
	}
	if u.FinishReason == nil || *u.FinishReason != "max_tokens" {
		t.Errorf("finish reason=%v want max_tokens", u.FinishReason)
	}
	var raw struct {
		OutputTokens int `json:"output_tokens"`
	}
	if err := json.Unmarshal(u.ProviderRaw, &raw); err != nil || raw.OutputTokens != 7 {
		t.Errorf("provider_raw=%s err=%v, want the final message_delta usage", u.ProviderRaw, err)
	}
}

// An upstream that closes the stream without message_stop ends the turn
// quietly: what arrived is delivered and no done or error chunk is invented.
func TestSend_StreamEndsWithoutStop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sseEvents(w,
			[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`},
		)
	}))
	defer srv.Close()

	d := newTestDriver(t, srv.URL, nil)
	ch, err := d.Send(context.Background(), providers.SendRequest{
		ModelID:  "claude-sonnet-4-5",
		Messages: []providers.WireMessage{{Role: "user", Content: "x"}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := drainChunks(t, ch)
	if len(got) != 1 || got[0].Type != providers.ChunkText || string(got[0].Payload) != `{"text":"partial"}` {
		t.Fatalf("chunks=%+v want only the partial text", got)
	}
}

// An error after output has streamed surfaces as an error chunk and is not
// retried, even one a remedy would otherwise answer: replaying the request
// would duplicate what was already delivered.
func TestSend_RemediableErrorAfterOutputIsTerminal(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		sseEvents(w,
			[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}`},
			[2]string{"error", `{"type":"error","error":{"type":"invalid_request_error","message":"temperature is not supported"}}`},
		)
	}))
	defer srv.Close()

	d := newTestDriver(t, srv.URL, nil)
	temp := 0.5
	ch, err := d.Send(context.Background(), providers.SendRequest{
		ModelID:  "claude-sonnet-4-5",
		Messages: []providers.WireMessage{{Role: "user", Content: "x"}},
		Settings: providers.CallSettings{Temperature: &temp},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := drainChunks(t, ch)
	if len(got) != 2 || got[0].Type != providers.ChunkText || got[1].Type != providers.ChunkError {
		t.Fatalf("chunks=%+v want text then error", got)
	}
	var p struct{ Message string }
	if err := json.Unmarshal(got[1].Payload, &p); err != nil || !isSamplingConstraintError(errors.New(p.Message)) {
		t.Errorf("error payload=%s err=%v, want the upstream sampling rejection", got[1].Payload, err)
	}
	if hits != 1 {
		t.Errorf("upstream hit %d times; a stream that already produced output must not be retried", hits)
	}
}

// A consumer that stops reading and cancels must not strand the producer:
// the channel closes with only what fit in its buffer.
func TestSend_CancelWhileConsumerStalled(t *testing.T) {
	const textDelta = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"t"}}`
	repeat := func(n int, ev [2]string) [][2]string {
		out := make([][2]string, n)
		for i := range out {
			out[i] = ev
		}
		return out
	}
	toolPairs := [][2]string{{"content_block_delta", textDelta}}
	for i := 0; i < 12; i++ {
		idx := itoa(int64(i + 1))
		toolPairs = append(toolPairs,
			[2]string{"content_block_start", `{"type":"content_block_start","index":` + idx + `,"content_block":{"type":"tool_use","id":"t","name":"n","input":{}}}`},
			[2]string{"content_block_stop", `{"type":"content_block_stop","index":` + idx + `}`},
		)
	}
	var toolStarts [][2]string
	for i := 0; i < 24; i++ {
		toolStarts = append(toolStarts, [2]string{"content_block_start", `{"type":"content_block_start","index":` + itoa(int64(i)) + `,"content_block":{"type":"tool_use","id":"t","name":"n","input":{}}}`})
	}

	cases := map[string][][2]string{
		"text":       repeat(24, [2]string{"content_block_delta", textDelta}),
		"thinking":   repeat(24, [2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"t"}}`}),
		"signature":  repeat(24, [2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"s"}}`}),
		"input json": repeat(24, [2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{"}}`}),
		"tool start": toolStarts,
		"tool end":   toolPairs,
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sseEvents(w, events...)
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			defer srv.Close()
			defer close(release)

			d := newTestDriver(t, srv.URL, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ch, err := d.Send(ctx, providers.SendRequest{
				ModelID:  "claude-sonnet-4-5",
				Messages: []providers.WireMessage{{Role: "user", Content: "x"}},
			})
			if err != nil {
				t.Fatalf("Send: %v", err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for len(ch) < cap(ch) {
				if time.Now().After(deadline) {
					t.Fatalf("buffer never filled: %d/%d", len(ch), cap(ch))
				}
				time.Sleep(time.Millisecond)
			}
			// Let the producer reach the send it will block on.
			time.Sleep(20 * time.Millisecond)
			cancel()

			got := drainChunks(t, ch)
			if len(got) != cap(ch) {
				t.Errorf("got %d chunks after cancel, want the %d that were buffered", len(got), cap(ch))
			}
			for _, c := range got {
				if c.Type == providers.ChunkError || c.Type == providers.ChunkDone {
					t.Errorf("cancelled stream produced a %q chunk", c.Type)
				}
			}
		})
	}
}

type failingCatalog struct {
	fakeCatalog
	err error
}

func (f *failingCatalog) LookupModel(context.Context, string, string) (*modelmeta.Model, error) {
	return nil, f.err
}

func TestDiscoverModels_CatalogFailureIsLoggedAndTolerated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-x","display_name":"X","created_at":"2026-04-01T00:00:00Z","type":"model"}],"has_more":false,"first_id":"claude-x","last_id":"claude-x"}`))
	}))
	defer srv.Close()

	var logs bytes.Buffer
	cfg, _ := json.Marshal(Config{APIKey: "sk-test", BaseURL: srv.URL})
	p, err := New(providers.Deps{
		Catalog: &failingCatalog{err: errors.New("catalog db down")},
		Logger:  slog.New(slog.NewTextHandler(&logs, nil)),
	}, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	models, err := p.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 1 || models[0].ID != "claude-x" || models[0].DisplayName != "X" {
		t.Fatalf("models=%+v", models)
	}
	if models[0].MetadataSource != modelmeta.SourceDriver {
		t.Errorf("MetadataSource=%q want driver", models[0].MetadataSource)
	}
	out := logs.String()
	if !strings.Contains(out, "catalog lookup failed") || !strings.Contains(out, "claude-x") || !strings.Contains(out, "catalog db down") {
		t.Errorf("warning not logged with model and cause: %q", out)
	}
}

func TestIsSamplingConstraintError_Nil(t *testing.T) {
	if isSamplingConstraintError(nil) {
		t.Error("nil error reported as a sampling constraint")
	}
}

// With no limit in the settings the driver asks for the model's own maximum.
// The fixed 4096 fallback cut any long reply, and any tool call with long
// arguments, off part-way.
func TestSend_NoLimitSetUsesTheModelsMaximum(t *testing.T) {
	for _, tc := range []struct {
		name     string
		modelMax int
		setting  *int
		want     int64
	}{
		{"the model's maximum when nothing is set", 64000, nil, 64000},
		{"the setting wins", 64000, intPtr(1200), 1200},
		{"a setting above the model's maximum is sent as set", 8000, intPtr(9000), 9000},
		{"the fallback when the maximum isn't known", 0, nil, defaultMaxOutputTokens},
	} {
		var body struct {
			MaxTokens int64 `json:"max_tokens"`
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			sseEvents(w, [2]string{"message_stop", `{"type":"message_stop"}`})
		}))
		d := newTestDriver(t, srv.URL, nil)
		ch, err := d.Send(context.Background(), providers.SendRequest{
			ModelID:              "claude-sonnet-4-5",
			Messages:             []providers.WireMessage{{Role: "user", Content: "hi"}},
			Settings:             providers.CallSettings{MaxOutputTokens: tc.setting},
			ModelMaxOutputTokens: tc.modelMax,
		})
		if err != nil {
			t.Fatalf("%s: Send: %v", tc.name, err)
		}
		drainChunks(t, ch)
		srv.Close()
		if body.MaxTokens != tc.want {
			t.Errorf("%s: max_tokens = %d, want %d", tc.name, body.MaxTokens, tc.want)
		}
	}
}

func intPtr(n int) *int { return &n }
