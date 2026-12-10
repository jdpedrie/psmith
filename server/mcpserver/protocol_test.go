package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/store"
)

func rawRPC(t *testing.T, f *fixture, body string) rpcResponse {
	t.Helper()
	out, err := f.server.HandleRPC(f.ctx, []byte(body))
	if err != nil {
		t.Fatalf("HandleRPC: %v", err)
	}
	var resp rpcResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("decode response: %v (%s)", err, out)
	}
	return resp
}

func TestServer_RejectsWrongJSONRPCVersion(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	resp := rawRPC(t, f, `{"jsonrpc":"1.0","id":"abc","method":"tools/list"}`)
	if resp.Error == nil || resp.Error.Code != rpcCodeInvalidRequest {
		t.Fatalf("expected invalid-request error, got %+v", resp)
	}
	if string(resp.ID) != `"abc"` {
		t.Errorf("request id must be echoed verbatim, got %s", resp.ID)
	}
	if resp.Result != nil {
		t.Errorf("an error response must not carry a result: %s", resp.Result)
	}
}

func TestServer_PingReturnsEmptyResult(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	resp := rawRPC(t, f, `{"jsonrpc":"2.0","id":42,"method":"ping"}`)
	if resp.Error != nil || string(resp.Result) != `{}` || string(resp.ID) != "42" {
		t.Errorf("ping response = %+v (result %s)", resp, resp.Result)
	}
}

func TestServer_CancelledNotificationHasNoResponse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	out, err := f.server.HandleRPC(f.ctx, []byte(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`))
	if err != nil || out != nil {
		t.Errorf("notification should produce (nil, nil), got (%s, %v)", out, err)
	}
}

func TestServer_ToolsCallMalformedParams(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	resp := rawRPC(t, f, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":"list_profiles"}`)
	if resp.Error == nil || resp.Error.Code != rpcCodeInvalidParams {
		t.Fatalf("expected invalid-params error, got %+v", resp)
	}
}

func TestServer_ToolsCallWithoutArgumentsGetsEmptyObject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var seen string
	f.server.register("echo_args", "test tool", `{"type":"object"}`, func(_ context.Context, args json.RawMessage) (ToolResult, error) {
		seen = string(args)
		return textResult(map[string]any{"ok": true}), nil
	})
	resp := rawRPC(t, f, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo_args"}}`)
	if resp.Error != nil {
		t.Fatalf("rpc error: %+v", resp.Error)
	}
	if seen != `{}` {
		t.Errorf("tool received %q, want {} so its Unmarshal never sees empty input", seen)
	}
}

func TestServer_ToolGoErrorBecomesInBandError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.server.register("boom", "test tool", `{"type":"object"}`, func(context.Context, json.RawMessage) (ToolResult, error) {
		return ToolResult{}, errors.New("disk on fire")
	})
	res := callTool(t, f.server, f.ctx, "boom", nil)
	wantToolError(t, res, "tool error: disk on fire")
}

func TestServer_ToolListIsSortedByName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	list := f.server.toolList()
	if len(list) < 20 {
		t.Fatalf("expected the full registry, got %d tools", len(list))
	}
	for i := 1; i < len(list); i++ {
		if list[i-1].Name >= list[i].Name {
			t.Fatalf("tools out of order: %q before %q", list[i-1].Name, list[i].Name)
		}
	}
}

func TestNew_NilLoggerFallsBackToDefault(t *testing.T) {
	t.Parallel()
	s := New(nil, nil, nil, nil)
	if s.log == nil {
		t.Fatal("nil logger must be replaced so tools can log unconditionally")
	}
	if _, ok := s.tools["list_profiles"]; !ok {
		t.Error("registry not populated at construction")
	}
}

func TestTextResult_UnmarshalableValueIsAnErrorResult(t *testing.T) {
	t.Parallel()
	res := textResult(map[string]any{"ch": make(chan int)})
	if !res.IsError || len(res.Content) != 1 || !strings.HasPrefix(res.Content[0].Text, "marshal result:") {
		t.Errorf("expected an in-band marshal error, got %+v", res)
	}
}

func TestOkResponse_UnmarshalableResultIsInternalError(t *testing.T) {
	t.Parallel()
	s := New(nil, nil, nil, nil)
	out, err := s.okResponse(json.RawMessage(`7`), make(chan int))
	if err != nil {
		t.Fatalf("okResponse: %v", err)
	}
	var resp rpcResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != rpcCodeInternalError || string(resp.ID) != "7" {
		t.Errorf("expected an internal error echoing id 7, got %+v", resp)
	}
}

// With the database gone, tools must report the failure in-band rather than
// surface a protocol error or an empty success.
func TestTools_DatabaseFailureIsInBand(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pool.Close()
	for _, tool := range []string{"list_profiles", "list_providers", "list_models"} {
		res := callTool(t, f.server, f.ctx, tool, nil)
		if !res.IsError {
			t.Errorf("%s reported success with the database closed: %s", tool, resultText(t, res))
		}
	}
	res := callTool(t, f.server, f.ctx, "get_user_plugin_settings", map[string]any{"plugin_name": "text_injector"})
	if !res.IsError {
		t.Errorf("get_user_plugin_settings reported success with the database closed: %s", resultText(t, res))
	}
}

// --- HTTP handler --------------------------------------------------------------

func session(t *testing.T, f *fixture, token string, expires time.Time) {
	t.Helper()
	if err := f.queries.CreateSession(f.ctx, store.CreateSessionParams{
		TokenHash: hashTokenForTest(token),
		UserID:    f.user.ID,
		ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
}

func post(t *testing.T, h http.Handler, token string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandler_UnknownAndExpiredTokensAre401(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	session(t, f, "expired-token", time.Now().Add(-time.Hour))
	h := Handler(f.server, f.queries)

	for _, token := range []string{"never-issued", "expired-token"} {
		rec := post(t, h, token, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", token, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "list_profiles") {
			t.Errorf("token %q: tool list served without auth", token)
		}
	}
}

func TestHandler_ToolCallRunsAsTheSessionUser(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, bobCtx := addUser(t, f, "bob")
	createProfile(t, f, f.ctx, map[string]any{"name": "Alice's profile"})
	createProfile(t, f, bobCtx, map[string]any{"name": "Bob's profile"})
	session(t, f, "alice-token", time.Now().Add(time.Hour))

	rec := post(t, Handler(f.server, f.queries), "alice-token",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_profiles","arguments":{}}}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var resp rpcResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var tr ToolResult
	if err := json.Unmarshal(resp.Result, &tr); err != nil {
		t.Fatalf("decode tool result: %v", err)
	}
	text := resultText(t, tr)
	if !strings.Contains(text, "Alice's profile") || strings.Contains(text, "Bob's profile") {
		t.Errorf("handler did not scope the call to the session's user: %s", text)
	}
}

func TestHandler_AuthLookupFailureIs500(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pool.Close()
	rec := post(t, Handler(f.server, f.queries), "any-token", strings.NewReader(`{}`))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500 when the session lookup itself fails", rec.Code)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestHandler_UnreadableBodyIs400(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	session(t, f, "tok", time.Now().Add(time.Hour))
	rec := post(t, Handler(f.server, f.queries), "tok", failingReader{})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "connection reset") {
		t.Errorf("status %d body %q, want 400 naming the read failure", rec.Code, rec.Body.String())
	}
}
