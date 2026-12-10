package fakellm_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/fakellm"
)

type sseEvent struct {
	Name string
	Raw  string
	Data map[string]any
}

// post sends one request to the fake and returns the status, content type,
// and the parsed SSE events (or the raw body for non-stream responses).
func post(t *testing.T, ctx context.Context, fake *fakellm.Server, path, body string) (int, string, []sseEvent, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fake.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("X-Probe", "yes")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var events []sseEvent
	var cur sseEvent
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			cur.Name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.Raw = strings.TrimPrefix(line, "data: ")
			_ = json.Unmarshal([]byte(cur.Raw), &cur.Data)
		case line == "":
			if cur.Raw != "" {
				events = append(events, cur)
			}
			cur = sseEvent{}
		}
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), events, string(raw)
}

func names(evs []sseEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Name
	}
	return out
}

func eqStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func dig(t *testing.T, m map[string]any, path ...string) any {
	t.Helper()
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("dig %v: %q is not an object in %v", path, p, m)
		}
		cur = mm[p]
	}
	return cur
}

func TestServer_RecordsRequestsAndDrainsQueue(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
	fake.Enqueue(fakellm.Script{})
	fake.Enqueue(fakellm.Script{})
	if fake.QueueLen() != 2 {
		t.Fatalf("QueueLen=%d want 2", fake.QueueLen())
	}

	status, ctype, _, _ := post(t, t.Context(), fake, "/v1/messages", `{"model":"m"}`)
	if status != http.StatusOK || ctype != "text/event-stream" {
		t.Fatalf("status=%d ctype=%q", status, ctype)
	}
	if fake.QueueLen() != 1 {
		t.Errorf("QueueLen=%d want 1 after one request", fake.QueueLen())
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Requests=%d want 1", len(reqs))
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.Path != "/v1/messages" || string(r.Body) != `{"model":"m"}` {
		t.Errorf("captured request = %s %s %q", r.Method, r.Path, r.Body)
	}
	if got := r.Headers["X-Probe"]; len(got) != 1 || got[0] != "yes" {
		t.Errorf("X-Probe header = %v", got)
	}

	// The snapshot is a copy: mutating it must not change the server's log.
	reqs[0].Path = "/mutated"
	if fake.Requests()[0].Path != "/v1/messages" {
		t.Error("Requests() returned a shared slice")
	}
}

func TestServer_EmptyQueueIs500(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorOpenAIChat)
	status, _, _, raw := post(t, t.Context(), fake, "/chat/completions", `{}`)
	if status != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500", status)
	}
	if !strings.Contains(raw, "no script enqueued") {
		t.Errorf("body=%q", raw)
	}
	if len(fake.Requests()) != 1 {
		t.Errorf("the request is still recorded; got %d", len(fake.Requests()))
	}
}

func TestServer_HTTPErrorBodies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		flavor fakellm.Flavor
		spec   fakellm.ErrorSpec
		want   map[string]any
	}{
		{"anthropic coded", fakellm.FlavorAnthropic,
			fakellm.ErrorSpec{HTTPStatus: 429, Code: "rate_limit_error", Message: "slow down"},
			map[string]any{"type": "error", "error": map[string]any{"type": "rate_limit_error", "message": "slow down"}}},
		{"anthropic default code", fakellm.FlavorAnthropic,
			fakellm.ErrorSpec{HTTPStatus: 500, Message: "boom"},
			map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": "boom"}}},
		{"openai chat coded", fakellm.FlavorOpenAIChat,
			fakellm.ErrorSpec{HTTPStatus: 401, Code: "invalid_api_key", Message: "bad key"},
			map[string]any{"error": map[string]any{"message": "bad key", "type": "invalid_request_error", "code": "invalid_api_key"}}},
		{"openai responses default code", fakellm.FlavorOpenAIResponses,
			fakellm.ErrorSpec{HTTPStatus: 503, Message: "down"},
			map[string]any{"error": map[string]any{"message": "down", "type": "invalid_request_error", "code": "error"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := fakellm.NewServer(t, tc.flavor)
			fake.Enqueue(fakellm.Script{
				Events: []fakellm.Event{{Type: fakellm.EventText, Text: "never sent"}},
				Error:  &tc.spec,
			})
			status, ctype, _, raw := post(t, t.Context(), fake, "/x", `{}`)
			if status != tc.spec.HTTPStatus {
				t.Errorf("status=%d want %d", status, tc.spec.HTTPStatus)
			}
			if ctype != "application/json" {
				t.Errorf("content-type=%q", ctype)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatalf("body not JSON: %v (%q)", err, raw)
			}
			wantJSON, _ := json.Marshal(tc.want)
			gotJSON, _ := json.Marshal(got)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("body=%s want %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestAnthropicWire_ToolUseBlocksShareOneIndex(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
	fake.Enqueue(fakellm.Script{
		Events: []fakellm.Event{
			{Type: fakellm.EventText, Text: "calling"},
			{Type: fakellm.EventToolUseStart, ToolName: "lookup", ToolID: "toolu_1"},
			{Type: fakellm.EventToolUseDelta, ToolInput: json.RawMessage(`{"q":`)},
			{Type: fakellm.EventToolUseDelta, ToolInput: json.RawMessage(`"x"}`)},
			{Type: fakellm.EventToolUseEnd},
			{Type: fakellm.EventType(99)},
			{Type: fakellm.EventThinking, Text: "hmm"},
		},
		Usage: &fakellm.Usage{InputTokens: 7, OutputTokens: 9, CacheReadTokens: 2, CacheWriteTokens: 4},
	})
	_, _, evs, _ := post(t, t.Context(), fake, "/v1/messages", `{}`)

	want := []string{
		"message_start",
		"content_block_start", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_stop",
		"message_delta", "message_stop",
	}
	if !eqStrings(names(evs), want) {
		t.Fatalf("events=%v\nwant  %v", names(evs), want)
	}

	start := dig(t, evs[0].Data, "message", "usage").(map[string]any)
	if start["input_tokens"] != float64(7) || start["cache_read_input_tokens"] != float64(2) || start["cache_creation_input_tokens"] != float64(4) {
		t.Errorf("message_start usage=%v", start)
	}

	// Text is block 0; the whole tool call is block 1; the unknown event
	// type consumes no index, so thinking is block 2.
	wantIdx := []float64{0, 0, 0, 1, 1, 1, 1, 2, 2, 2}
	for i, w := range wantIdx {
		if got := evs[i+1].Data["index"]; got != w {
			t.Errorf("event %d (%s) index=%v want %v", i+1, evs[i+1].Name, got, w)
		}
	}

	block := dig(t, evs[4].Data, "content_block").(map[string]any)
	if block["type"] != "tool_use" || block["id"] != "toolu_1" || block["name"] != "lookup" {
		t.Errorf("tool_use block=%v", block)
	}
	var args string
	for _, e := range evs[5:7] {
		if dig(t, e.Data, "delta", "type") != "input_json_delta" {
			t.Errorf("delta type=%v", dig(t, e.Data, "delta", "type"))
		}
		args += dig(t, e.Data, "delta", "partial_json").(string)
	}
	if args != `{"q":"x"}` {
		t.Errorf("concatenated tool input=%q", args)
	}

	if dig(t, evs[8].Data, "content_block", "type") != "thinking" || dig(t, evs[9].Data, "delta", "thinking") != "hmm" {
		t.Errorf("thinking block=%s / %s", evs[8].Raw, evs[9].Raw)
	}

	delta := evs[11].Data
	if dig(t, delta, "delta", "stop_reason") != "end_turn" {
		t.Errorf("stop_reason=%v", dig(t, delta, "delta", "stop_reason"))
	}
	u := delta["usage"].(map[string]any)
	if u["output_tokens"] != float64(9) || u["input_tokens"] != float64(7) || u["cache_read_input_tokens"] != float64(2) || u["cache_creation_input_tokens"] != float64(4) {
		t.Errorf("message_delta usage=%v", u)
	}
}

func TestAnthropicWire_NoUsageReportsZeros(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
	fake.Enqueue(fakellm.Script{})
	_, _, evs, _ := post(t, t.Context(), fake, "/v1/messages", `{}`)
	if !eqStrings(names(evs), []string{"message_start", "message_delta", "message_stop"}) {
		t.Fatalf("events=%v", names(evs))
	}
	if got := dig(t, evs[0].Data, "message", "usage", "input_tokens"); got != float64(0) {
		t.Errorf("input_tokens=%v want 0", got)
	}
	u := evs[1].Data["usage"].(map[string]any)
	if u["output_tokens"] != float64(0) {
		t.Errorf("output_tokens=%v want 0", u["output_tokens"])
	}
	if _, ok := u["input_tokens"]; ok {
		t.Errorf("message_delta repeats input_tokens without a Usage: %v", u)
	}
}

func TestAnthropicWire_InStreamError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ code, want string }{{"overloaded_error", "overloaded_error"}, {"", "api_error"}} {
		fake := fakellm.NewServer(t, fakellm.FlavorAnthropic)
		fake.Enqueue(fakellm.Script{
			Events: []fakellm.Event{{Type: fakellm.EventText, Text: "never sent"}},
			Error:  &fakellm.ErrorSpec{Code: tc.code, Message: "try later"},
		})
		status, _, evs, _ := post(t, t.Context(), fake, "/v1/messages", `{}`)
		if status != http.StatusOK {
			t.Errorf("in-stream error must open the stream; status=%d", status)
		}
		if !eqStrings(names(evs), []string{"message_start", "error"}) {
			t.Fatalf("events=%v", names(evs))
		}
		if dig(t, evs[1].Data, "error", "type") != tc.want || dig(t, evs[1].Data, "error", "message") != "try later" {
			t.Errorf("error event=%s", evs[1].Raw)
		}
	}
}

func TestOpenAIChatWire_DropsNonTextAndReportsUsageDetails(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorOpenAIChat)
	fake.Enqueue(fakellm.Script{
		Events: []fakellm.Event{
			{Type: fakellm.EventThinking, Text: "dropped"},
			{Type: fakellm.EventText, Text: "kept"},
			{Type: fakellm.EventToolUseStart, ToolName: "t", ToolID: "c"},
		},
		Usage: &fakellm.Usage{InputTokens: 10, OutputTokens: 6, CacheReadTokens: 4, ReasoningTokens: 3},
	})
	_, _, evs, raw := post(t, t.Context(), fake, "/chat/completions", `{}`)
	if !strings.HasSuffix(raw, "data: [DONE]\n\n") {
		t.Errorf("stream does not end with [DONE]: %q", raw)
	}
	// text chunk, finish chunk, usage chunk, [DONE]
	if len(evs) != 4 {
		t.Fatalf("got %d chunks, want 4: %s", len(evs), raw)
	}
	choice := evs[0].Data["choices"].([]any)[0].(map[string]any)
	if choice["delta"].(map[string]any)["content"] != "kept" || choice["finish_reason"] != nil {
		t.Errorf("text chunk=%s", evs[0].Raw)
	}
	finish := evs[1].Data["choices"].([]any)[0].(map[string]any)
	if finish["finish_reason"] != "stop" {
		t.Errorf("finish chunk=%s", evs[1].Raw)
	}
	if len(evs[2].Data["choices"].([]any)) != 0 {
		t.Errorf("usage chunk carries choices: %s", evs[2].Raw)
	}
	u := evs[2].Data["usage"].(map[string]any)
	if u["prompt_tokens"] != float64(10) || u["completion_tokens"] != float64(6) || u["total_tokens"] != float64(16) {
		t.Errorf("usage=%v", u)
	}
	if dig(t, u, "prompt_tokens_details", "cached_tokens") != float64(4) {
		t.Errorf("cached_tokens missing: %v", u)
	}
	if dig(t, u, "completion_tokens_details", "reasoning_tokens") != float64(3) {
		t.Errorf("reasoning_tokens missing: %v", u)
	}
}

func TestOpenAIChatWire_NoUsageOmitsUsageChunk(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorOpenAIChat)
	fake.Enqueue(fakellm.Script{Events: []fakellm.Event{{Type: fakellm.EventText, Text: "a"}}})
	_, _, evs, raw := post(t, t.Context(), fake, "/chat/completions", `{}`)
	if strings.Contains(raw, `"usage"`) {
		t.Errorf("usage chunk emitted without a Usage: %s", raw)
	}
	if len(evs) != 3 {
		t.Errorf("got %d chunks, want text+finish+[DONE]", len(evs))
	}
}

func TestOpenAIChatWire_InStreamErrorSkipsDone(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorOpenAIChat)
	fake.Enqueue(fakellm.Script{Error: &fakellm.ErrorSpec{Message: "context too long"}})
	_, _, evs, raw := post(t, t.Context(), fake, "/chat/completions", `{}`)
	if strings.Contains(raw, "[DONE]") {
		t.Errorf("error stream must not terminate cleanly: %q", raw)
	}
	if len(evs) != 1 {
		t.Fatalf("got %d chunks want 1", len(evs))
	}
	e := evs[0].Data["error"].(map[string]any)
	if e["message"] != "context too long" || e["code"] != "error" || e["type"] != "invalid_request_error" {
		t.Errorf("error chunk=%v", e)
	}
}

func TestOpenAIResponsesWire_ToolCallAndUsageDetails(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorOpenAIResponses)
	fake.Enqueue(fakellm.Script{
		Events: []fakellm.Event{
			{Type: fakellm.EventThinking, Text: "plan"},
			{Type: fakellm.EventText, Text: "hi"},
			{Type: fakellm.EventToolUseStart, ToolName: "lookup", ToolID: "call_1"},
			{Type: fakellm.EventToolUseDelta, ToolID: "call_1", ToolInput: json.RawMessage(`{"q":1}`)},
			{Type: fakellm.EventToolUseEnd, ToolName: "lookup", ToolID: "call_1", ToolInput: json.RawMessage(`{"q":1}`)},
			{Type: fakellm.EventToolUseEnd, ToolName: "noargs", ToolID: "call_2"},
			{Type: fakellm.EventType(99)},
		},
		Usage: &fakellm.Usage{InputTokens: 20, OutputTokens: 8, CacheReadTokens: 5, ReasoningTokens: 2},
	})
	_, _, evs, _ := post(t, t.Context(), fake, "/responses", `{}`)

	want := []string{
		"response.created",
		"response.reasoning_summary_text.delta",
		"response.output_text.delta",
		"response.output_item.added",
		"response.function_call_arguments.delta",
		"response.output_item.done",
		"response.output_item.done",
		"response.completed",
	}
	if !eqStrings(names(evs), want) {
		t.Fatalf("events=%v\nwant  %v", names(evs), want)
	}
	for _, e := range evs {
		if e.Data["type"] != e.Name {
			t.Errorf("event %q carries type %v", e.Name, e.Data["type"])
		}
	}
	if evs[1].Data["delta"] != "plan" || evs[2].Data["delta"] != "hi" {
		t.Errorf("deltas: %s / %s", evs[1].Raw, evs[2].Raw)
	}
	added := evs[3].Data["item"].(map[string]any)
	if added["type"] != "function_call" || added["call_id"] != "call_1" || added["name"] != "lookup" {
		t.Errorf("output_item.added=%v", added)
	}
	if evs[4].Data["item_id"] != "call_1" || evs[4].Data["delta"] != `{"q":1}` {
		t.Errorf("arguments delta=%s", evs[4].Raw)
	}
	if got := dig(t, evs[5].Data, "item", "arguments"); got != `{"q":1}` {
		t.Errorf("done arguments=%v", got)
	}
	if got := dig(t, evs[6].Data, "item", "arguments"); got != "{}" {
		t.Errorf("empty tool input should serialize as {}; got %v", got)
	}

	resp := evs[7].Data["response"].(map[string]any)
	if resp["status"] != "completed" {
		t.Errorf("status=%v", resp["status"])
	}
	u := resp["usage"].(map[string]any)
	if u["input_tokens"] != float64(20) || u["output_tokens"] != float64(8) || u["total_tokens"] != float64(28) {
		t.Errorf("usage=%v", u)
	}
	if dig(t, u, "input_tokens_details", "cached_tokens") != float64(5) || dig(t, u, "output_tokens_details", "reasoning_tokens") != float64(2) {
		t.Errorf("usage details=%v", u)
	}
}

func TestOpenAIResponsesWire_NoUsageAndInStreamError(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorOpenAIResponses)
	fake.Enqueue(fakellm.Script{})
	fake.Enqueue(fakellm.Script{Error: &fakellm.ErrorSpec{Code: "server_error", Message: "nope"}})

	_, _, evs, _ := post(t, t.Context(), fake, "/responses", `{}`)
	if !eqStrings(names(evs), []string{"response.created", "response.completed"}) {
		t.Fatalf("events=%v", names(evs))
	}
	if _, ok := evs[1].Data["response"].(map[string]any)["usage"]; ok {
		t.Errorf("usage emitted without a Usage: %s", evs[1].Raw)
	}

	_, _, evs, _ = post(t, t.Context(), fake, "/responses", `{}`)
	if !eqStrings(names(evs), []string{"error"}) {
		t.Fatalf("events=%v", names(evs))
	}
	if evs[0].Data["message"] != "nope" || evs[0].Data["code"] != "server_error" {
		t.Errorf("error event=%s", evs[0].Raw)
	}
}

// A cancelled request stops the script mid-delay: nothing after the delayed
// event (including the terminator) reaches the wire.
func TestDelay_CancelStopsEmission(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		flavor     fakellm.Flavor
		terminator string
	}{
		{"anthropic", fakellm.FlavorAnthropic, "message_stop"},
		{"chat", fakellm.FlavorOpenAIChat, "[DONE]"},
		{"responses", fakellm.FlavorOpenAIResponses, "response.completed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := fakellm.NewServer(t, tc.flavor)
			fake.Enqueue(fakellm.Script{Events: []fakellm.Event{
				{Type: fakellm.EventText, Text: "first"},
				{Type: fakellm.EventText, Text: "second", Delay: time.Hour},
			}})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, fake.URL()+"/x", strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			defer resp.Body.Close()

			// Read until the first text delta arrives, then hang up.
			br := bufio.NewReader(resp.Body)
			var seen strings.Builder
			for !strings.Contains(seen.String(), "first") {
				line, err := br.ReadString('\n')
				if err != nil {
					t.Fatalf("stream ended before first delta: %v (%q)", err, seen.String())
				}
				seen.WriteString(line)
			}
			cancel()
			rest, _ := io.ReadAll(br)
			all := seen.String() + string(rest)
			if strings.Contains(all, "second") || strings.Contains(all, tc.terminator) {
				t.Errorf("emission continued past the cancelled delay: %q", all)
			}
		})
	}
}

// A short delay is honoured and the stream then completes normally.
func TestDelay_ElapsesThenCompletes(t *testing.T) {
	t.Parallel()
	fake := fakellm.NewServer(t, fakellm.FlavorOpenAIResponses)
	fake.Enqueue(fakellm.Script{Events: []fakellm.Event{{Type: fakellm.EventText, Text: "late", Delay: time.Millisecond}}})
	_, _, evs, _ := post(t, t.Context(), fake, "/responses", `{}`)
	if !eqStrings(names(evs), []string{"response.created", "response.output_text.delta", "response.completed"}) {
		t.Fatalf("events=%v", names(evs))
	}
}
