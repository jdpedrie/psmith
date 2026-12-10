package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
)

// scriptedMCP is an HTTP MCP endpoint whose per-method reply is supplied by
// the test. It records every decoded request.
type scriptedMCP struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []recordedCall
	reply func(method string, id int64, w http.ResponseWriter) bool
}

type recordedCall struct {
	Method string
	ID     int64
	Params json.RawMessage
	HasID  bool
}

func newScriptedMCP(t *testing.T, reply func(method string, id int64, w http.ResponseWriter) bool) *scriptedMCP {
	t.Helper()
	s := &scriptedMCP{reply: reply}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		rc := recordedCall{Method: req.Method, Params: req.Params, HasID: req.ID != nil}
		if req.ID != nil {
			rc.ID = *req.ID
		}
		s.mu.Lock()
		s.calls = append(s.calls, rc)
		s.mu.Unlock()
		if s.reply != nil && s.reply(req.Method, rc.ID, w) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2024-11-05"}}`, rc.ID)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"ping","description":"returns pong","inputSchema":{"type":"object"}}]}}`, rc.ID)
		default:
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32601,"message":"method not found"}}`, rc.ID)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *scriptedMCP) recorded() []recordedCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedCall(nil), s.calls...)
}

func (s *scriptedMCP) config(t *testing.T, prefix string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(mcpConfig{Transport: mcpTransportHTTP, URL: s.srv.URL, ToolPrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func toolProvider(t *testing.T, cfg json.RawMessage) pluginapi.ToolProvider {
	t.Helper()
	pl, err := newMCP(cfg)
	if err != nil {
		t.Fatalf("newMCP: %v", err)
	}
	return pl.(pluginapi.ToolProvider)
}

func poolSize() int {
	mcpPool.mu.Lock()
	defer mcpPool.mu.Unlock()
	return len(mcpPool.servers)
}

func TestNewMCP_ConfigParsing(t *testing.T) {
	if _, err := newMCP(json.RawMessage(`{not json`)); err == nil || !strings.Contains(err.Error(), "mcp: parse config") {
		t.Errorf("malformed config: got %v", err)
	}
	if _, err := newMCP(json.RawMessage(`{"transport":"carrier-pigeon"}`)); err == nil || !strings.Contains(err.Error(), `unknown transport "carrier-pigeon"`) {
		t.Errorf("unknown transport: got %v", err)
	}

	pl, err := newMCP(nil)
	if err != nil {
		t.Fatalf("nil config: %v", err)
	}
	mp := pl.(*mcpPlugin)
	if mp.cfg.Transport != mcpTransportStdio {
		t.Errorf("empty transport defaults to stdio, got %q", mp.cfg.Transport)
	}
	if pl.Name() != Name || mp.Description() == "" {
		t.Errorf("identity: name %q description %q", pl.Name(), mp.Description())
	}

	pl, err = newMCP(json.RawMessage(`{"transport":" http ","url":"  https://x.test/mcp \n","headers":"A: 1\n\n  B: 2  \n","args":" -y \n\n pkg ","env":"K=V"}`))
	if err != nil {
		t.Fatalf("newMCP: %v", err)
	}
	got := pl.(*mcpPlugin).spec
	want := mcpServerSpec{
		Transport: "http",
		Args:      []string{"-y", "pkg"},
		Env:       []string{"K=V"},
		URL:       "https://x.test/mcp",
		Headers:   []string{"A: 1", "B: 2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("spec = %+v, want %+v", got, want)
	}
}

func TestMCP_UnconfiguredPluginNoOps(t *testing.T) {
	resetMCPPool()
	for _, cfg := range []string{``, `{"transport":"http"}`} {
		tp := toolProvider(t, json.RawMessage(cfg))
		if got := tp.Tools(); got != nil {
			t.Errorf("cfg %q: Tools() = %v, want nil", cfg, got)
		}
		_, err := tp.ExecuteTool(context.Background(), "x", nil)
		if err == nil || !strings.Contains(err.Error(), "not fully configured") {
			t.Errorf("cfg %q: ExecuteTool err = %v", cfg, err)
		}
	}
	if n := poolSize(); n != 0 {
		t.Errorf("unconfigured plugins must not create pool entries, got %d", n)
	}
	if (&mcpPlugin{cfg: mcpConfig{Transport: "bogus"}}).configValid() {
		t.Error("unknown transport must not be valid")
	}
}

func TestTestMCPConnection(t *testing.T) {
	resetMCPPool()
	s := newScriptedMCP(t, nil)

	// The prefix is a display concern; the connection test reports raw names.
	names, err := TestMCPConnection(context.Background(), s.config(t, "pre"))
	if err != nil {
		t.Fatalf("TestMCPConnection: %v", err)
	}
	if !reflect.DeepEqual(names, []string{"ping"}) {
		t.Errorf("names = %v, want [ping]", names)
	}

	if _, err := TestMCPConnection(context.Background(), json.RawMessage(`{bad`)); err == nil {
		t.Error("malformed config must error")
	}
	_, err = TestMCPConnection(context.Background(), json.RawMessage(`{"transport":"http"}`))
	if err == nil || !strings.Contains(err.Error(), "configuration incomplete") {
		t.Errorf("incomplete config: got %v", err)
	}
	_, err = TestMCPConnection(context.Background(), json.RawMessage(`{"transport":"http","url":"http://127.0.0.1:1/"}`))
	if err == nil || !strings.Contains(err.Error(), "mcp handshake") {
		t.Errorf("unreachable server must surface the handshake failure, got %v", err)
	}
}

func TestMCP_HandshakeAndToolsListFailuresDropPoolEntry(t *testing.T) {
	for _, tc := range []struct {
		failMethod string
		wantErr    string
	}{
		{"initialize", "mcp handshake: rpc error -1: nope"},
		{"tools/list", "mcp tools/list: rpc error -1: nope"},
	} {
		t.Run(tc.failMethod, func(t *testing.T) {
			resetMCPPool()
			s := newScriptedMCP(t, func(method string, id int64, w http.ResponseWriter) bool {
				if method != tc.failMethod {
					return false
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-1,"message":"nope"}}`, id)
				return true
			})
			tp := toolProvider(t, s.config(t, ""))
			_, err := tp.ExecuteTool(context.Background(), "ping", nil)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if n := poolSize(); n != 0 {
				t.Errorf("failed server must be dropped from the pool, %d left", n)
			}
			if got := tp.Tools(); got != nil {
				t.Errorf("Tools() on a failing server = %v, want nil", got)
			}
		})
	}
}

func TestMCP_HandshakeSendsInitializeThenInitializedNotification(t *testing.T) {
	resetMCPPool()
	s := newScriptedMCP(t, nil)
	if _, err := TestMCPConnection(context.Background(), s.config(t, "")); err != nil {
		t.Fatal(err)
	}
	calls := s.recorded()
	if len(calls) != 3 {
		t.Fatalf("got %d requests, want 3: %+v", len(calls), calls)
	}
	if calls[0].Method != "initialize" || !calls[0].HasID {
		t.Errorf("first request = %+v", calls[0])
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		ClientInfo      struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}
	if err := json.Unmarshal(calls[0].Params, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != mcpProtocolVersion || init.ClientInfo.Name != "psmith" {
		t.Errorf("initialize params = %s", calls[0].Params)
	}
	if calls[1].Method != "notifications/initialized" || calls[1].HasID {
		t.Errorf("second request must be an id-less notification, got %+v", calls[1])
	}
	if calls[2].Method != "tools/list" || calls[2].ID == calls[0].ID {
		t.Errorf("third request = %+v", calls[2])
	}
}

func TestCallTool_ContentParts(t *testing.T) {
	// "aGVsbG8=" is "hello".
	for _, tc := range []struct {
		name        string
		result      string
		want        map[string]any
		attachments []pluginapi.ToolAttachment
	}{
		{
			name:   "text parts concatenate",
			result: `{"content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`,
			want:   map[string]any{"text": "ab"},
		},
		{
			name:   "is_error is forwarded",
			result: `{"content":[{"type":"text","text":"boom"}],"isError":true}`,
			want:   map[string]any{"text": "boom", "is_error": true},
		},
		{
			name:        "image with mime",
			result:      `{"content":[{"type":"image","data":"aGVsbG8=","mimeType":"image/jpeg"}]}`,
			want:        map[string]any{"text": "", "attachment_count": float64(1)},
			attachments: []pluginapi.ToolAttachment{{Kind: "image", MimeType: "image/jpeg", Data: []byte("hello")}},
		},
		{
			name:        "image without mime defaults to png",
			result:      `{"content":[{"type":"image","data":"aGVsbG8="}]}`,
			want:        map[string]any{"text": "", "attachment_count": float64(1)},
			attachments: []pluginapi.ToolAttachment{{Kind: "image", MimeType: "image/png", Data: []byte("hello")}},
		},
		{
			name:   "undecodable and empty images are dropped",
			result: `{"content":[{"type":"image","data":"!!!"},{"type":"image","data":""}]}`,
			want:   map[string]any{"text": "", "dropped_non_text_parts": float64(2)},
		},
		{
			name:        "resource blob becomes an attachment named after the uri",
			result:      `{"content":[{"type":"resource","resource":{"uri":"file:///tmp/clip.mp3","mimeType":"audio/mpeg","blob":"aGVsbG8="}}]}`,
			want:        map[string]any{"text": "", "attachment_count": float64(1)},
			attachments: []pluginapi.ToolAttachment{{Kind: "audio", MimeType: "audio/mpeg", Data: []byte("hello"), Filename: "clip.mp3"}},
		},
		{
			name:   "resource text is inlined",
			result: `{"content":[{"type":"text","text":"see: "},{"type":"resource","resource":{"uri":"x","text":"body"}}]}`,
			want:   map[string]any{"text": "see: body"},
		},
		{
			name: "unusable resources and unknown types are counted",
			result: `{"content":[
				{"type":"resource"},
				{"type":"resource","resource":{"uri":"file:///only-a-reference"}},
				{"type":"resource","resource":{"uri":"x","blob":"!!!"}},
				{"type":"hologram"},
				{"type":"text","text":"kept"}]}`,
			want: map[string]any{"text": "kept", "dropped_non_text_parts": float64(4)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetMCPPool()
			s := newScriptedMCP(t, func(method string, id int64, w http.ResponseWriter) bool {
				if method != "tools/call" {
					return false
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, id, tc.result)
				return true
			})
			tp := toolProvider(t, s.config(t, ""))
			res, err := tp.ExecuteTool(context.Background(), "ping", nil)
			if err != nil {
				t.Fatalf("ExecuteTool: %v", err)
			}
			var got map[string]any
			if err := json.Unmarshal(res.Output, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("output = %v, want %v", got, tc.want)
			}
			if !reflect.DeepEqual(res.Attachments, tc.attachments) {
				t.Errorf("attachments = %+v, want %+v", res.Attachments, tc.attachments)
			}
		})
	}
}

func TestCallTool_RequestShape(t *testing.T) {
	resetMCPPool()
	s := newScriptedMCP(t, func(method string, id int64, w http.ResponseWriter) bool {
		if method != "tools/call" {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[]}}`, id)
		return true
	})
	tp := toolProvider(t, s.config(t, "fs"))

	if _, err := tp.ExecuteTool(context.Background(), "fs_read", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tp.ExecuteTool(context.Background(), "fs_read", json.RawMessage(`{"path":"/a"}`)); err != nil {
		t.Fatal(err)
	}
	var params []string
	for _, c := range s.recorded() {
		if c.Method == "tools/call" {
			params = append(params, string(c.Params))
		}
	}
	want := []string{
		`{"arguments":{},"name":"read"}`,
		`{"arguments":{"path":"/a"},"name":"read"}`,
	}
	if !reflect.DeepEqual(params, want) {
		t.Errorf("tools/call params = %v, want %v", params, want)
	}
}

func TestCallTool_TransportErrorPropagates(t *testing.T) {
	resetMCPPool()
	s := newScriptedMCP(t, nil) // default reply to tools/call is method-not-found
	tp := toolProvider(t, s.config(t, ""))
	_, err := tp.ExecuteTool(context.Background(), "ping", nil)
	var rpcErr *rpcError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
		t.Fatalf("err = %v, want rpc error -32601", err)
	}
}

func TestKindForMimeAndFilenameFromURI(t *testing.T) {
	for mime, want := range map[string]string{
		"image/png":       "image",
		"audio/wav":       "audio",
		"video/mp4":       "video",
		"application/pdf": "document",
		"":                "document",
	} {
		if got := kindForMime(mime); got != want {
			t.Errorf("kindForMime(%q) = %q, want %q", mime, got, want)
		}
	}
	for uri, want := range map[string]string{
		"":                    "",
		"file:///a/b/c.txt":   "c.txt",
		"plain-name":          "plain-name",
		"https://x.test/dir/": "",
	} {
		if got := filenameFromURI(uri); got != want {
			t.Errorf("filenameFromURI(%q) = %q, want %q", uri, got, want)
		}
	}
}

func TestRPCError_Error(t *testing.T) {
	if got := (&rpcError{Code: -5, Message: "bad"}).Error(); got != "rpc error -5: bad" {
		t.Errorf("got %q", got)
	}
	if got := (&rpcError{Code: -5, Message: "bad", Data: json.RawMessage(`{"k":1}`)}).Error(); got != `rpc error -5: bad (data: {"k":1})` {
		t.Errorf("got %q", got)
	}
}

func TestNewTransport_UnknownTransport(t *testing.T) {
	_, err := newTransport(context.Background(), mcpServerSpec{Transport: "smoke"})
	if err == nil || !strings.Contains(err.Error(), `unknown transport "smoke"`) {
		t.Errorf("got %v", err)
	}
}

// --- inproc ---------------------------------------------------------------

func TestInproc_EndToEnd(t *testing.T) {
	resetMCPPool()
	type ctxKey struct{}
	var mu sync.Mutex
	var methods []string
	var sawCtxValue bool
	RegisterInprocMCPDispatcher(func(ctx context.Context, body []byte) ([]byte, error) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		methods = append(methods, req.Method)
		mu.Unlock()
		switch req.Method {
		case "initialize":
			return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, req.ID)), nil
		case "notifications/initialized":
			return nil, nil
		case "tools/list":
			return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"whoami"}]}}`, req.ID)), nil
		case "tools/call":
			if ctx.Value(ctxKey{}) == "caller" {
				sawCtxValue = true
			}
			return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"me"}]}}`, req.ID)), nil
		}
		return nil, errors.New("unexpected method " + req.Method)
	})
	t.Cleanup(func() { RegisterInprocMCPDispatcher(nil) })

	tp := toolProvider(t, json.RawMessage(`{"transport":"inproc"}`))
	tools := tp.Tools()
	if len(tools) != 1 || tools[0].Name != "whoami" {
		t.Fatalf("tools = %+v", tools)
	}
	ctx := context.WithValue(context.Background(), ctxKey{}, "caller")
	res, err := tp.ExecuteTool(ctx, "whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"text":"me"}` {
		t.Errorf("output = %s", res.Output)
	}
	if !sawCtxValue {
		t.Error("the caller's context must reach the dispatcher")
	}
	want := []string{"initialize", "notifications/initialized", "tools/list", "tools/call"}
	if !reflect.DeepEqual(methods, want) {
		t.Errorf("dispatched %v, want %v", methods, want)
	}
}

func TestInproc_NoDispatcher(t *testing.T) {
	resetMCPPool()
	RegisterInprocMCPDispatcher(nil)
	_, err := TestMCPConnection(context.Background(), json.RawMessage(`{"transport":"inproc"}`))
	if err == nil || !strings.Contains(err.Error(), "no dispatcher registered") {
		t.Fatalf("got %v", err)
	}
	tr := newInprocTransport()
	if err := tr.notify("notifications/x", nil); err != nil {
		t.Errorf("notify without a dispatcher is a silent no-op, got %v", err)
	}
	tr.close()
}

func TestInprocTransport_CallOutcomes(t *testing.T) {
	t.Cleanup(func() { RegisterInprocMCPDispatcher(nil) })
	tr := newInprocTransport()
	ctx := context.Background()
	respond := func(body string, err error) {
		RegisterInprocMCPDispatcher(func(context.Context, []byte) ([]byte, error) {
			return []byte(body), err
		})
	}

	respond("", errors.New("dispatch down"))
	if err := tr.call(ctx, "m", nil, nil); err == nil || err.Error() != "dispatch down" {
		t.Errorf("dispatcher error: got %v", err)
	}

	var into struct{ V int }
	respond("", nil)
	if err := tr.call(ctx, "m", nil, &into); err != nil || into.V != 0 {
		t.Errorf("empty response: err %v into %+v", err, into)
	}

	respond("{nope", nil)
	if err := tr.call(ctx, "m", nil, &into); err == nil || !strings.Contains(err.Error(), "mcp inproc decode") {
		t.Errorf("malformed response: got %v", err)
	}

	respond(`{"error":{"code":7,"message":"denied"}}`, nil)
	var rpcErr *rpcError
	if err := tr.call(ctx, "m", nil, &into); !errors.As(err, &rpcErr) || rpcErr.Code != 7 {
		t.Errorf("rpc error: got %v", err)
	}

	respond(`{"result":{"V":42}}`, nil)
	if err := tr.call(ctx, "m", nil, &into); err != nil || into.V != 42 {
		t.Errorf("result: err %v into %+v", err, into)
	}
	if err := tr.call(ctx, "m", nil, nil); err != nil {
		t.Errorf("nil into: %v", err)
	}

	if err := tr.call(ctx, "m", make(chan int), nil); err == nil {
		t.Error("unmarshalable params must error")
	}
	if err := tr.notify("m", make(chan int)); err == nil {
		t.Error("unmarshalable notify params must error")
	}

	var ids []int64
	RegisterInprocMCPDispatcher(func(_ context.Context, body []byte) ([]byte, error) {
		var req struct {
			ID int64 `json:"id"`
		}
		_ = json.Unmarshal(body, &req)
		ids = append(ids, req.ID)
		return nil, nil
	})
	fresh := newInprocTransport()
	_ = fresh.call(ctx, "a", nil, nil)
	_ = fresh.call(ctx, "b", nil, nil)
	if !reflect.DeepEqual(ids, []int64{1, 2}) {
		t.Errorf("request ids = %v, want [1 2]", ids)
	}
}

// --- stdio ----------------------------------------------------------------

// pipedStdio wires a stdioTransport to in-memory pipes. Each request line
// the transport writes is passed to respond, whose return value is written
// back verbatim as the server's stdout.
func pipedStdio(t *testing.T, respond func(req rpcRequest) string) (*stdioTransport, *[]string) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var mu sync.Mutex
	var lines []string
	go func() {
		defer outW.Close()
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			mu.Lock()
			lines = append(lines, sc.Text())
			mu.Unlock()
			var req rpcRequest
			_ = json.Unmarshal(sc.Bytes(), &req)
			if out := respond(req); out != "" {
				if _, err := io.WriteString(outW, out); err != nil {
					return
				}
			}
		}
	}()
	tr := &stdioTransport{stdin: inW, stdout: bufio.NewReader(outR)}
	t.Cleanup(func() {
		tr.close()
		_ = outR.Close()
	})
	return tr, &lines
}

func TestStdioTransport_SkipsNoiseUntilMatchingResponse(t *testing.T) {
	tr, _ := pipedStdio(t, func(req rpcRequest) string {
		return "progress: 50%\n" +
			`{"jsonrpc":"2.0","method":"notifications/log"}` + "\n" +
			fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"V":"stale"}}`, req.ID+100) + "\n" +
			fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"V":"mine"}}`, req.ID) + "\n"
	})
	var into struct{ V string }
	if err := tr.call(context.Background(), "tools/list", nil, &into); err != nil {
		t.Fatal(err)
	}
	if into.V != "mine" {
		t.Errorf("decoded %q, want the response whose id matches", into.V)
	}
}

func TestStdioTransport_CallOutcomes(t *testing.T) {
	tr, lines := pipedStdio(t, func(req rpcRequest) string {
		switch req.Method {
		case "fail":
			return fmt.Sprintf(`{"id":%d,"error":{"code":3,"message":"no"}}`, req.ID) + "\n"
		case "ok":
			return fmt.Sprintf(`{"id":%d,"result":{}}`, req.ID) + "\n"
		}
		return ""
	})
	ctx := context.Background()

	var rpcErr *rpcError
	if err := tr.call(ctx, "fail", nil, nil); !errors.As(err, &rpcErr) || rpcErr.Code != 3 {
		t.Errorf("rpc error: got %v", err)
	}
	if err := tr.call(ctx, "ok", map[string]any{"k": "v"}, nil); err != nil {
		t.Errorf("nil into: %v", err)
	}
	if err := tr.notify("notifications/initialized", nil); err != nil {
		t.Errorf("notify: %v", err)
	}
	if err := tr.call(ctx, "ok", nil, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"jsonrpc":"2.0","id":1,"method":"fail"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ok","params":{"k":"v"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ok"}`,
	}
	if !reflect.DeepEqual(*lines, want) {
		t.Errorf("wire lines = %q, want %q", *lines, want)
	}

	if err := tr.call(ctx, "m", make(chan int), nil); err == nil {
		t.Error("unmarshalable params must error")
	}
	if err := tr.notify("m", make(chan int)); err == nil {
		t.Error("unmarshalable notify params must error")
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := tr.call(cancelled, "ok", nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: got %v", err)
	}
}

func TestStdioTransport_ServerGone(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, inR) }()
	tr := &stdioTransport{stdin: inW, stdout: bufio.NewReader(outR)}

	_ = outW.Close()
	err := tr.call(context.Background(), "m", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "read rpc") {
		t.Errorf("closed stdout: got %v", err)
	}

	_ = inR.Close()
	err = tr.call(context.Background(), "m", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "write rpc") {
		t.Errorf("closed stdin: got %v", err)
	}
	if err := tr.notify("m", nil); err == nil {
		t.Error("notify to a closed stdin must error")
	}
	tr.close()
}

func TestMCP_StdioSpawnFailureSurfaces(t *testing.T) {
	resetMCPPool()
	_, err := TestMCPConnection(context.Background(), json.RawMessage(`{"command":"/nonexistent/psmith-mcp-missing"}`))
	if err == nil || !strings.Contains(err.Error(), `mcp stdio spawn "/nonexistent/psmith-mcp-missing"`) {
		t.Fatalf("got %v", err)
	}
}

// --- http -----------------------------------------------------------------

func httpTransportFor(t *testing.T, h http.HandlerFunc, headers ...string) *httpTransport {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tr, err := newHTTPTransport(context.Background(), mcpServerSpec{URL: srv.URL, Headers: headers})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestNewHTTPTransport(t *testing.T) {
	if _, err := newHTTPTransport(context.Background(), mcpServerSpec{}); err == nil || !strings.Contains(err.Error(), "url is required") {
		t.Errorf("empty url: got %v", err)
	}
	var got http.Header
	tr := httpTransportFor(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
	}, "Authorization: Bearer a:b", "no-colon-line", " X-Pad :  v  ")
	if err := tr.call(context.Background(), "m", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer a:b" {
		t.Errorf("Authorization = %q (only the first colon splits)", got.Get("Authorization"))
	}
	if got.Get("X-Pad") != "v" {
		t.Errorf("X-Pad = %q", got.Get("X-Pad"))
	}
	if got.Get("Content-Type") != "application/json" || got.Get("Accept") != "application/json, text/event-stream" {
		t.Errorf("content negotiation headers = %v", got)
	}
	if _, ok := got["No-Colon-Line"]; ok {
		t.Error("a header line without a colon must be skipped")
	}
	tr.close()
}

func TestHTTPTransport_CallOutcomes(t *testing.T) {
	ctx := context.Background()
	var into struct{ V int }

	tr := httpTransportFor(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "token expired", http.StatusUnauthorized)
	})
	err := tr.call(ctx, "m", nil, &into)
	if err == nil || !strings.Contains(err.Error(), "mcp http 401: token expired") {
		t.Errorf("4xx: got %v", err)
	}
	if err := tr.notify("n", nil); err == nil || !strings.Contains(err.Error(), "mcp http 401") {
		t.Errorf("notify 4xx: got %v", err)
	}

	tr = httpTransportFor(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	if err := tr.call(ctx, "m", nil, nil); err != nil {
		t.Errorf("empty body with nil into: %v", err)
	}

	tr = httpTransportFor(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html>gateway</html>")
	})
	err = tr.call(ctx, "m", nil, &into)
	if err == nil || !strings.Contains(err.Error(), "mcp http decode") || !strings.Contains(err.Error(), "<html>gateway</html>") {
		t.Errorf("non-JSON body: got %v", err)
	}

	tr = httpTransportFor(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":1,"error":{"code":9,"message":"quota","data":{"left":0}}}`)
	})
	err = tr.call(ctx, "m", nil, &into)
	if err == nil || err.Error() != `rpc error 9: quota (data: {"left":0})` {
		t.Errorf("rpc error: got %v", err)
	}

	tr = httpTransportFor(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":1,"result":{"V":5}}`)
	})
	if err := tr.call(ctx, "m", nil, &into); err != nil || into.V != 5 {
		t.Errorf("result: err %v into %+v", err, into)
	}
	if err := tr.call(ctx, "m", make(chan int), nil); err == nil {
		t.Error("unmarshalable params must error")
	}
	if err := tr.notify("m", make(chan int)); err == nil {
		t.Error("unmarshalable notify params must error")
	}

	bad := &httpTransport{url: "http://bad host/", hdrs: http.Header{}, client: http.DefaultClient}
	if err := bad.call(ctx, "m", nil, nil); err == nil {
		t.Error("an unparseable URL must error")
	}
	unreachable := &httpTransport{url: "http://127.0.0.1:1/", hdrs: http.Header{}, client: http.DefaultClient}
	if err := unreachable.notify("n", nil); err == nil || !strings.Contains(err.Error(), "mcp http POST") {
		t.Errorf("unreachable notify: got %v", err)
	}
}

func TestHTTPTransport_SessionIDIsStickyToFirstValue(t *testing.T) {
	var seen []string
	n := 0
	tr := httpTransportFor(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Mcp-Session-Id"))
		n++
		w.Header().Set("Mcp-Session-Id", fmt.Sprintf("s%d", n))
	})
	for i := 0; i < 3; i++ {
		if err := tr.call(context.Background(), "m", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"", "s1", "s1"}; !reflect.DeepEqual(seen, want) {
		t.Errorf("session ids sent = %q, want %q", seen, want)
	}
}

func TestReadSSEResponse(t *testing.T) {
	stream := strings.Join([]string{
		": keepalive comment",
		"",
		"event: message",
		"data: not json",
		"",
		`data: {"jsonrpc":"2.0","method":"notifications/progress"}`,
		"",
		`data: {"jsonrpc":"2.0","id":99,"result":{"V":"other"}}`,
		"",
		"id: 4",
		`data: {"jsonrpc":"2.0","id":7,`,
		`data:"result":{"V":"split"}}`,
		"",
		`data: {"jsonrpc":"2.0","id":7,"result":{"V":"late"}}`,
		"",
	}, "\n")
	rr, err := readSSEResponse(strings.NewReader(stream), 7)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ V string }
	if err := json.Unmarshal(rr.Result, &got); err != nil {
		t.Fatal(err)
	}
	if got.V != "split" {
		t.Errorf("result = %q, want the first matching event, joined across data lines", got.V)
	}

	_, err = readSSEResponse(strings.NewReader("data: {\"id\":1,\"result\":{}}\n\n"), 2)
	if err == nil || !strings.Contains(err.Error(), "stream ended without response for id 2") {
		t.Errorf("no match: got %v", err)
	}

	_, err = readSSEResponse(io.MultiReader(strings.NewReader("data: x\n"), failingReader{}), 1)
	if err == nil || !strings.Contains(err.Error(), "mcp sse read") {
		t.Errorf("read failure: got %v", err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestReadRPCResponse_BodyReadFailure(t *testing.T) {
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(failingReader{})}
	if _, err := readRPCResponse(resp, 1); err == nil || !strings.Contains(err.Error(), "mcp http read") {
		t.Errorf("got %v", err)
	}
}
