package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
)

// fakePsmithd answers the RPCs the tool makes. Zero values describe a
// server where the whole loop works; tests change one thing each.
type fakePsmithd struct {
	mu sync.Mutex

	fail          map[string]error // by method name
	profiles      []*psmithv1.Profile
	plugins       []string
	providers     []*psmithv1.UserModelProvider
	chunks        []*psmithv1.Chunk
	noTerminal    bool
	resultMessage *string
	message       *psmithv1.Message

	logins     []*psmithv1.LoginRequest
	bearers    map[string]string // method name -> Authorization header
	sends      []*psmithv1.SendMessageRequest
	created    []*psmithv1.CreateConversationRequest
	subscribed []*psmithv1.SubscribeStreamRequest
	gotMessage []string
}

func newFake() *fakePsmithd {
	msgID := "msg-1"
	oops := "brave: 401"
	return &fakePsmithd{
		fail:     map[string]error{},
		bearers:  map[string]string{},
		profiles: []*psmithv1.Profile{{Id: "prof-other", Name: "Other"}, {Id: "prof-pa", Name: "Personal Assistant"}},
		plugins:  []string{"lettered_choices", "brave_search"},
		providers: []*psmithv1.UserModelProvider{
			{Id: "prov-oa", Label: "OpenAI"}, {Id: "prov-an", Label: "Anthropic"},
		},
		chunks: []*psmithv1.Chunk{
			{Sequence: 1, Type: psmithv1.ChunkType_CHUNK_TYPE_TEXT_DELTA, Payload: []byte("thinking about it")},
			{Sequence: 2, Type: psmithv1.ChunkType_CHUNK_TYPE_TOOL_USE_START, Payload: []byte(`{"name":"web_search"}`)},
			{Sequence: 3, Type: psmithv1.ChunkType_CHUNK_TYPE_TOOL_USE_END},
			{Sequence: 4, Type: psmithv1.ChunkType_CHUNK_TYPE_TOOL_RESULT, Payload: []byte(`{"error":"401"}`)},
			{Sequence: 5, Type: psmithv1.ChunkType_CHUNK_TYPE_TEXT_DELTA, Payload: []byte("done")},
		},
		resultMessage: &msgID,
		message: &psmithv1.Message{
			Role: psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT, Content: strings.Repeat("x", 250),
			ToolCalls: []*psmithv1.ToolCall{
				{Id: "call-1", Name: "web_search", Input: []byte(`{"q":"derby"}`), Output: []byte(`{"hits":3}`), ElapsedMs: 12},
				{Id: "call-2", Name: "web_search", Input: []byte(`{"q":"again"}`), Error: &oops, ElapsedMs: 7},
			},
		},
	}
}

func (f *fakePsmithd) enter(method string, h http.Header) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bearers[method] = h.Get("Authorization")
	return f.fail[method]
}

type fakeAuth struct {
	psmithv1connect.UnimplementedAuthServiceHandler
	f *fakePsmithd
}

func (a fakeAuth) Login(_ context.Context, req *connect.Request[psmithv1.LoginRequest]) (*connect.Response[psmithv1.LoginResponse], error) {
	if err := a.f.enter("Login", req.Header()); err != nil {
		return nil, err
	}
	a.f.logins = append(a.f.logins, req.Msg)
	return connect.NewResponse(&psmithv1.LoginResponse{SessionToken: "tok-123"}), nil
}

type fakeProfiles struct {
	psmithv1connect.UnimplementedProfilesServiceHandler
	f *fakePsmithd
}

func (p fakeProfiles) ListProfiles(_ context.Context, req *connect.Request[psmithv1.ListProfilesRequest]) (*connect.Response[psmithv1.ListProfilesResponse], error) {
	if err := p.f.enter("ListProfiles", req.Header()); err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.ListProfilesResponse{Profiles: p.f.profiles}), nil
}

func (p fakeProfiles) GetProfilePlugins(_ context.Context, req *connect.Request[psmithv1.GetProfilePluginsRequest]) (*connect.Response[psmithv1.GetProfilePluginsResponse], error) {
	if err := p.f.enter("GetProfilePlugins", req.Header()); err != nil {
		return nil, err
	}
	if req.Msg.ProfileId != "prof-pa" {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("wrong profile id"))
	}
	resp := &psmithv1.GetProfilePluginsResponse{}
	for _, name := range p.f.plugins {
		resp.Plugins = append(resp.Plugins, &psmithv1.ProfilePlugin{PluginName: name})
	}
	return connect.NewResponse(resp), nil
}

type fakeConversations struct {
	psmithv1connect.UnimplementedConversationsServiceHandler
	f *fakePsmithd
}

func (c fakeConversations) CreateConversation(_ context.Context, req *connect.Request[psmithv1.CreateConversationRequest]) (*connect.Response[psmithv1.CreateConversationResponse], error) {
	if err := c.f.enter("CreateConversation", req.Header()); err != nil {
		return nil, err
	}
	c.f.created = append(c.f.created, req.Msg)
	return connect.NewResponse(&psmithv1.CreateConversationResponse{Conversation: &psmithv1.Conversation{Id: "conv-1"}}), nil
}

func (c fakeConversations) SendMessage(_ context.Context, req *connect.Request[psmithv1.SendMessageRequest]) (*connect.Response[psmithv1.SendMessageResponse], error) {
	if err := c.f.enter("SendMessage", req.Header()); err != nil {
		return nil, err
	}
	c.f.sends = append(c.f.sends, req.Msg)
	return connect.NewResponse(&psmithv1.SendMessageResponse{StreamRun: &psmithv1.StreamRun{Id: "run-1"}}), nil
}

func (c fakeConversations) GetMessage(_ context.Context, req *connect.Request[psmithv1.GetMessageRequest]) (*connect.Response[psmithv1.GetMessageResponse], error) {
	if err := c.f.enter("GetMessage", req.Header()); err != nil {
		return nil, err
	}
	c.f.gotMessage = append(c.f.gotMessage, req.Msg.Id)
	return connect.NewResponse(&psmithv1.GetMessageResponse{Message: c.f.message}), nil
}

type fakeStreams struct {
	psmithv1connect.UnimplementedStreamsServiceHandler
	f *fakePsmithd
}

func (s fakeStreams) SubscribeStream(_ context.Context, req *connect.Request[psmithv1.SubscribeStreamRequest], stream *connect.ServerStream[psmithv1.SubscribeStreamResponse]) error {
	if err := s.f.enter("SubscribeStream", req.Header()); err != nil {
		return err
	}
	s.f.subscribed = append(s.f.subscribed, req.Msg)
	for _, ch := range s.f.chunks {
		if err := stream.Send(&psmithv1.SubscribeStreamResponse{Event: &psmithv1.SubscribeStreamResponse_Chunk{Chunk: ch}}); err != nil {
			return err
		}
	}
	if err := s.f.fail["SubscribeStream.mid"]; err != nil {
		return err
	}
	if s.f.noTerminal {
		return nil
	}
	return stream.Send(&psmithv1.SubscribeStreamResponse{Event: &psmithv1.SubscribeStreamResponse_Terminal{Terminal: &psmithv1.StreamRun{
		Id: "run-1", Status: psmithv1.StreamRunStatus_STREAM_RUN_STATUS_COMPLETED, ResultMessageId: s.f.resultMessage,
	}}})
}

type fakeModelProviders struct {
	psmithv1connect.UnimplementedModelProvidersServiceHandler
	f *fakePsmithd
}

func (m fakeModelProviders) ListUserModelProviders(_ context.Context, req *connect.Request[psmithv1.ListUserModelProvidersRequest]) (*connect.Response[psmithv1.ListUserModelProvidersResponse], error) {
	if err := m.f.enter("ListUserModelProviders", req.Header()); err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.ListUserModelProvidersResponse{Providers: m.f.providers}), nil
}

func (f *fakePsmithd) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(psmithv1connect.NewAuthServiceHandler(fakeAuth{f: f}))
	mux.Handle(psmithv1connect.NewProfilesServiceHandler(fakeProfiles{f: f}))
	mux.Handle(psmithv1connect.NewConversationsServiceHandler(fakeConversations{f: f}))
	mux.Handle(psmithv1connect.NewStreamsServiceHandler(fakeStreams{f: f}))
	mux.Handle(psmithv1connect.NewModelProvidersServiceHandler(fakeModelProviders{f: f}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func runAgainst(t *testing.T, f *fakePsmithd, extra ...string) (stdout string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = run(t.Context(), append([]string{"-addr", f.serve(t)}, extra...), &out, &errOut)
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q, want empty", errOut.String())
	}
	return out.String(), err
}

func TestRun_VerifiesTheToolLoop(t *testing.T) {
	t.Parallel()
	f := newFake()
	out, err := runAgainst(t, f, "-u", "ada", "-p", "pw")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}

	if len(f.logins) != 1 || f.logins[0].Username != "ada" || f.logins[0].Password != "pw" {
		t.Errorf("logins = %v", f.logins)
	}
	if f.bearers["Login"] != "" {
		t.Errorf("login carried Authorization %q before a token existed", f.bearers["Login"])
	}
	for _, m := range []string{"ListProfiles", "GetProfilePlugins", "CreateConversation", "SendMessage", "SubscribeStream", "GetMessage"} {
		if f.bearers[m] != "Bearer tok-123" {
			t.Errorf("%s carried Authorization %q, want the session token", m, f.bearers[m])
		}
	}
	if len(f.created) != 1 || f.created[0].ProfileId != "prof-pa" {
		t.Errorf("created = %v, want one conversation under the Personal Assistant profile", f.created)
	}
	if len(f.sends) != 1 || f.sends[0].ConversationId != "conv-1" || f.sends[0].Content != probeText ||
		f.sends[0].ProviderId != nil || f.sends[0].ModelId != nil {
		t.Errorf("sends = %v, want the default probe with no override", f.sends)
	}
	if len(f.subscribed) != 1 || f.subscribed[0].StreamRunId != "run-1" || f.subscribed[0].FromSequence != 0 {
		t.Errorf("subscribed = %v", f.subscribed)
	}
	if len(f.gotMessage) != 1 || f.gotMessage[0] != "msg-1" {
		t.Errorf("read back %v, want the terminal's result message", f.gotMessage)
	}
	if _, listed := f.bearers["ListUserModelProviders"]; listed {
		t.Error("providers were listed although no override was asked for")
	}

	for _, want := range []string{
		"✓ logged in as ada\n",
		"✓ profile \"Personal Assistant\" id=prof-pa\n",
		"✓ brave_search plugin attached\n",
		"✓ conversation id=conv-1\n",
		"✓ stream run id=run-1; subscribing…\n",
		"  [2] CHUNK_TYPE_TOOL_USE_START payload={\"name\":\"web_search\"}\n",
		"  [4] CHUNK_TYPE_TOOL_RESULT payload={\"error\":\"401\"}\n",
		"✓ stream terminal status=STREAM_RUN_STATUS_COMPLETED\n",
		"  CHUNK_TYPE_TEXT_DELTA            2\n",
		"  role:          MESSAGE_ROLE_ASSISTANT\n",
		"  content[:200]: \"" + strings.Repeat("x", 200) + "…\"\n",
		"  tool_calls:    2 entries\n",
		"    [0] id=call-1 name=web_search elapsed=12ms\n        input:  {\"q\":\"derby\"}\n        output: {\"hits\":3}\n",
		"    [1] id=call-2 name=web_search elapsed=7ms\n        input:  {\"q\":\"again\"}\n        error:  brave: 401\n",
		"\n✓ end-to-end loop verified\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "] CHUNK_TYPE_TEXT_DELTA payload") {
		t.Error("text chunks are counted, not printed")
	}
	if strings.Contains(out, "error_text") {
		t.Error("error_text printed for a message without one")
	}
}

func TestRun_OverrideResolvesTheProviderLabel(t *testing.T) {
	t.Parallel()
	f := newFake()
	errText := "upstream said no"
	f.message.ErrorText = &errText
	out, err := runAgainst(t, f, "-provider", "Anthropic", "-model", "claude-x", "-prompt", "look it up")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	s := f.sends[0]
	if s.ProviderId == nil || *s.ProviderId != "prov-an" || s.ModelId == nil || *s.ModelId != "claude-x" || s.Content != "look it up" {
		t.Errorf("send = %v, want provider prov-an, model claude-x and the custom prompt", s)
	}
	if !strings.Contains(out, "✓ override: provider=Anthropic id=prov-an model=claude-x\n") {
		t.Errorf("stdout missing the override line:\n%s", out)
	}
	if !strings.Contains(out, "  error_text:    \"upstream said no\"\n") {
		t.Errorf("stdout missing the message's error_text:\n%s", out)
	}
}

func TestRun_Failures(t *testing.T) {
	t.Parallel()
	boom := connect.NewError(connect.CodeInternal, errors.New("boom"))
	for _, c := range []struct {
		name    string
		args    []string
		mutate  func(*fakePsmithd)
		wantErr string
		// lastCall is the RPC that must not have been reached.
		notReached string
	}{
		{"login", nil, func(f *fakePsmithd) { f.fail["Login"] = boom }, "login failed: ", "ListProfiles"},
		{"list profiles", nil, func(f *fakePsmithd) { f.fail["ListProfiles"] = boom }, "list profiles: ", "GetProfilePlugins"},
		{"profile missing", []string{"-profile", "Nobody"}, nil, `profile "Nobody" not found`, "GetProfilePlugins"},
		{"get plugins", nil, func(f *fakePsmithd) { f.fail["GetProfilePlugins"] = boom }, "get plugins: ", "CreateConversation"},
		{"no brave_search", nil, func(f *fakePsmithd) { f.plugins = []string{"lettered_choices"} },
			`profile "Personal Assistant" does not have brave_search attached`, "CreateConversation"},
		{"create conversation", nil, func(f *fakePsmithd) { f.fail["CreateConversation"] = boom }, "create conversation: ", "SendMessage"},
		{"list providers", []string{"-model", "m"}, func(f *fakePsmithd) { f.fail["ListUserModelProviders"] = boom }, "list providers: ", "SendMessage"},
		{"provider label unknown", []string{"-provider", "Cohere"}, nil, `provider label "Cohere" not found`, "SendMessage"},
		{"send", nil, func(f *fakePsmithd) { f.fail["SendMessage"] = boom }, "send message: ", "SubscribeStream"},
		{"stream breaks", nil, func(f *fakePsmithd) { f.fail["SubscribeStream.mid"] = boom }, "subscribe stream error: ", "GetMessage"},
		{"read back", nil, func(f *fakePsmithd) { f.fail["GetMessage"] = boom }, "get materialised message: ", ""},
		{"no tool calls recorded", nil, func(f *fakePsmithd) { f.message.ToolCalls = nil }, "FAIL: tool_calls empty", ""},
		{"no tool_use_start on the wire", nil, func(f *fakePsmithd) { f.chunks = f.chunks[3:] }, "FAIL: no ChunkToolUseStart chunks", ""},
		{"no tool_result on the wire", nil, func(f *fakePsmithd) { f.chunks = f.chunks[:3] }, "FAIL: no ChunkToolResult chunks", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			if c.mutate != nil {
				c.mutate(f)
			}
			out, err := runAgainst(t, f, c.args...)
			if err == nil || !strings.HasPrefix(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want prefix %q", err, c.wantErr)
			}
			if strings.Contains(out, "end-to-end loop verified") {
				t.Error("printed the success line on a failed run")
			}
			if _, reached := f.bearers[c.notReached]; c.notReached != "" && reached {
				t.Errorf("%s was called after the failure", c.notReached)
			}
		})
	}
}

// A run that ends without a result message, or a stream that closes with no
// terminal event, has nothing to read back. The tool reports no error for
// either; it just never prints the verified line.
func TestRun_NothingToVerify(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*fakePsmithd){
		"terminal without a result message": func(f *fakePsmithd) { f.resultMessage = nil },
		"stream closes with no terminal":    func(f *fakePsmithd) { f.noTerminal = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			mutate(f)
			out, err := runAgainst(t, f)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if len(f.gotMessage) != 0 || strings.Contains(out, "end-to-end loop verified") {
				t.Errorf("read back %v and printed:\n%s", f.gotMessage, out)
			}
		})
	}
}

func TestRun_Flags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"-nope"}, &stdout, &stderr); !errors.Is(err, errUsage) {
		t.Errorf("unknown flag: err = %v, want errUsage", err)
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined: -nope") || !strings.Contains(stderr.String(), "-profile string") {
		t.Errorf("stderr = %q, want the complaint and the flag list", stderr.String())
	}
	if err := run(t.Context(), []string{"-h"}, &stdout, &stderr); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: err = %v, want flag.ErrHelp", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q", stdout.String())
	}
}

type recordingTransport struct{ got *http.Request }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.got = req
	return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

func TestBearerTransport_UsesItsBaseWhenSet(t *testing.T) {
	t.Parallel()
	base := &recordingTransport{}
	req := httptest.NewRequest(http.MethodGet, "http://psmithd.invalid/x", nil)
	resp, err := (&bearerTransport{token: "abc", base: base}).RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp %v err %v", resp, err)
	}
	if base.got == nil || base.got.Header.Get("Authorization") != "Bearer abc" {
		t.Errorf("base transport saw %v", base.got)
	}
}

func TestTrim(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"short", 10, "short"},
		{"exact", 5, "exact"},
		{"too long", 3, "too…"},
		{"", 0, ""},
	} {
		if got := trim(c.in, c.n); got != c.want {
			t.Errorf("trim(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestExitCode(t *testing.T) {
	var logged bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })

	for _, c := range []struct {
		err  error
		want int
	}{{nil, 0}, {flag.ErrHelp, 0}, {errUsage, 2}} {
		if got := exitCode(c.err); got != c.want {
			t.Errorf("exitCode(%v) = %d, want %d", c.err, got, c.want)
		}
	}
	if logged.Len() != 0 {
		t.Errorf("logged %q for outcomes that are already reported", logged.String())
	}
	if got := exitCode(errors.New("login failed: unauthenticated")); got != 1 {
		t.Errorf("failure exits %d, want 1", got)
	}
	if logged.String() != "login failed: unauthenticated\n" {
		t.Errorf("logged %q", logged.String())
	}
}
