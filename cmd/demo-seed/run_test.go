package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
)

// logCapture collects the log package's output and lets a test wait for a
// line instead of sleeping.
type logCapture struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	waits map[string]chan struct{}
}

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Write(p)
	for substr, ch := range l.waits {
		if strings.Contains(l.buf.String(), substr) {
			close(ch)
			delete(l.waits, substr)
		}
	}
	return len(p), nil
}

func (l *logCapture) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// seen returns a channel closed once the log contains substr.
func (l *logCapture) seen(substr string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	ch := make(chan struct{})
	if strings.Contains(l.buf.String(), substr) {
		close(ch)
		return ch
	}
	l.waits[substr] = ch
	return ch
}

func captureLog(t *testing.T) *logCapture {
	t.Helper()
	l := &logCapture{waits: map[string]chan struct{}{}}
	flags := log.Flags()
	log.SetOutput(l)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	return l
}

// fakePsmithd records what the seeder asks of the server. Zero values
// describe a fresh server where everything succeeds.
type fakePsmithd struct {
	mu   sync.Mutex
	fail map[string]error // by method name
	// existing* are what the list RPCs return, for repeat-run tests.
	existingProviders []*psmithv1.UserModelProvider
	existingProfiles  []*psmithv1.Profile
	// runningPolls is how many times each run reports RUNNING before it
	// completes.
	runningPolls int

	bearers      map[string]string
	login        *psmithv1.LoginRequest
	providers    []*psmithv1.CreateUserModelProviderRequest
	models       []*psmithv1.AddManualModelRequest
	profiles     []*psmithv1.CreateProfileRequest
	defaults     []string
	convs        []*psmithv1.CreateConversationRequest
	sends        []*psmithv1.SendMessageRequest
	polls        map[string]int
	llmModelsSee []string
}

func newFake() *fakePsmithd {
	return &fakePsmithd{fail: map[string]error{}, bearers: map[string]string{}, polls: map[string]int{}}
}

var errBoom = connect.NewError(connect.CodeInternal, errors.New("boom"))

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
	a.f.login = req.Msg
	return connect.NewResponse(&psmithv1.LoginResponse{SessionToken: "seed-token"}), nil
}

type fakeProviders struct {
	psmithv1connect.UnimplementedModelProvidersServiceHandler
	f *fakePsmithd
}

func (p fakeProviders) CreateUserModelProvider(_ context.Context, req *connect.Request[psmithv1.CreateUserModelProviderRequest]) (*connect.Response[psmithv1.CreateUserModelProviderResponse], error) {
	if err := p.f.enter("CreateUserModelProvider", req.Header()); err != nil {
		return nil, err
	}
	p.f.providers = append(p.f.providers, req.Msg)

	// The base_url handed to the server has to be the fake LLM that is
	// already listening, or the seeded conversations could never stream.
	var cfg struct {
		BaseURL string `json:"base_url"`
	}
	if err := json.Unmarshal(req.Msg.Config, &cfg); err == nil {
		if resp, err := http.Get(cfg.BaseURL + "/models"); err == nil {
			var body struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			for _, m := range body.Data {
				p.f.llmModelsSee = append(p.f.llmModelsSee, m.ID)
			}
		}
	}
	return connect.NewResponse(&psmithv1.CreateUserModelProviderResponse{Provider: &psmithv1.UserModelProvider{Id: "prov-new", Label: req.Msg.Label}}), nil
}

func (p fakeProviders) ListUserModelProviders(_ context.Context, req *connect.Request[psmithv1.ListUserModelProvidersRequest]) (*connect.Response[psmithv1.ListUserModelProvidersResponse], error) {
	if err := p.f.enter("ListUserModelProviders", req.Header()); err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.ListUserModelProvidersResponse{Providers: p.f.existingProviders}), nil
}

func (p fakeProviders) AddManualModel(_ context.Context, req *connect.Request[psmithv1.AddManualModelRequest]) (*connect.Response[psmithv1.AddManualModelResponse], error) {
	if err := p.f.enter("AddManualModel", req.Header()); err != nil {
		return nil, err
	}
	p.f.models = append(p.f.models, req.Msg)
	return connect.NewResponse(&psmithv1.AddManualModelResponse{}), nil
}

type fakeProfiles struct {
	psmithv1connect.UnimplementedProfilesServiceHandler
	f *fakePsmithd
}

func (p fakeProfiles) ListProfiles(_ context.Context, req *connect.Request[psmithv1.ListProfilesRequest]) (*connect.Response[psmithv1.ListProfilesResponse], error) {
	if err := p.f.enter("ListProfiles", req.Header()); err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.ListProfilesResponse{Profiles: p.f.existingProfiles}), nil
}

func (p fakeProfiles) CreateProfile(_ context.Context, req *connect.Request[psmithv1.CreateProfileRequest]) (*connect.Response[psmithv1.CreateProfileResponse], error) {
	if err := p.f.enter("CreateProfile", req.Header()); err != nil {
		return nil, err
	}
	p.f.profiles = append(p.f.profiles, req.Msg)
	return connect.NewResponse(&psmithv1.CreateProfileResponse{Profile: &psmithv1.Profile{Id: "prof-new", Name: req.Msg.Name}}), nil
}

func (p fakeProfiles) SetDefaultProfile(_ context.Context, req *connect.Request[psmithv1.SetDefaultProfileRequest]) (*connect.Response[psmithv1.SetDefaultProfileResponse], error) {
	if err := p.f.enter("SetDefaultProfile", req.Header()); err != nil {
		return nil, err
	}
	p.f.defaults = append(p.f.defaults, req.Msg.ProfileId)
	return connect.NewResponse(&psmithv1.SetDefaultProfileResponse{}), nil
}

type fakeConversations struct {
	psmithv1connect.UnimplementedConversationsServiceHandler
	f *fakePsmithd
}

func (c fakeConversations) CreateConversation(_ context.Context, req *connect.Request[psmithv1.CreateConversationRequest]) (*connect.Response[psmithv1.CreateConversationResponse], error) {
	if err := c.f.enter("CreateConversation", req.Header()); err != nil {
		return nil, err
	}
	// Per-title failures let a test break the heavy or xl conversation
	// while the standard ones succeed.
	if err := c.f.fail["CreateConversation:"+req.Msg.GetTitle()]; err != nil {
		return nil, err
	}
	c.f.convs = append(c.f.convs, req.Msg)
	return connect.NewResponse(&psmithv1.CreateConversationResponse{
		Conversation: &psmithv1.Conversation{Id: fmt.Sprintf("conv-%d", len(c.f.convs))},
	}), nil
}

func (c fakeConversations) SendMessage(_ context.Context, req *connect.Request[psmithv1.SendMessageRequest]) (*connect.Response[psmithv1.SendMessageResponse], error) {
	if err := c.f.enter("SendMessage", req.Header()); err != nil {
		return nil, err
	}
	c.f.sends = append(c.f.sends, req.Msg)
	return connect.NewResponse(&psmithv1.SendMessageResponse{
		StreamRun: &psmithv1.StreamRun{Id: fmt.Sprintf("run-%d", len(c.f.sends))},
	}), nil
}

type fakeStreams struct {
	psmithv1connect.UnimplementedStreamsServiceHandler
	f *fakePsmithd
}

func (s fakeStreams) GetStreamRun(_ context.Context, req *connect.Request[psmithv1.GetStreamRunRequest]) (*connect.Response[psmithv1.GetStreamRunResponse], error) {
	if err := s.f.enter("GetStreamRun", req.Header()); err != nil {
		return nil, err
	}
	s.f.mu.Lock()
	s.f.polls[req.Msg.StreamRunId]++
	n := s.f.polls[req.Msg.StreamRunId]
	s.f.mu.Unlock()
	status := psmithv1.StreamRunStatus_STREAM_RUN_STATUS_COMPLETED
	if n <= s.f.runningPolls {
		status = psmithv1.StreamRunStatus_STREAM_RUN_STATUS_RUNNING
	}
	return connect.NewResponse(&psmithv1.GetStreamRunResponse{StreamRun: &psmithv1.StreamRun{Id: req.Msg.StreamRunId, Status: status}}), nil
}

func (f *fakePsmithd) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(psmithv1connect.NewAuthServiceHandler(fakeAuth{f: f}))
	mux.Handle(psmithv1connect.NewModelProvidersServiceHandler(fakeProviders{f: f}))
	mux.Handle(psmithv1connect.NewProfilesServiceHandler(fakeProfiles{f: f}))
	mux.Handle(psmithv1connect.NewConversationsServiceHandler(fakeConversations{f: f}))
	mux.Handle(psmithv1connect.NewStreamsServiceHandler(fakeStreams{f: f}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func seed(t *testing.T, f *fakePsmithd, extra ...string) error {
	t.Helper()
	return run(t.Context(), append([]string{"-addr", f.serve(t), "-llm-port", "0"}, extra...), io.Discard)
}

func TestRun_SeedsAFreshServer(t *testing.T) {
	logged := captureLog(t)
	f := newFake()
	if err := seed(t, f, "-u", "ada", "-p", "pw"); err != nil {
		t.Fatalf("run: %v", err)
	}

	if f.login.Username != "ada" || f.login.Password != "pw" {
		t.Errorf("login = %v", f.login)
	}
	for _, m := range []string{"CreateUserModelProvider", "AddManualModel", "CreateProfile", "SetDefaultProfile", "CreateConversation", "SendMessage", "GetStreamRun"} {
		if f.bearers[m] != "Bearer seed-token" {
			t.Errorf("%s carried Authorization %q", m, f.bearers[m])
		}
	}

	if len(f.providers) != 1 || f.providers[0].Type != "openai-compatible" || f.providers[0].Label != "Demo LLM" {
		t.Fatalf("providers = %v", f.providers)
	}
	var cfg map[string]string
	if err := json.Unmarshal(f.providers[0].Config, &cfg); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^http://127\.0\.0\.1:\d+/v1$`).MatchString(cfg["base_url"]) || cfg["api_key"] != "demo-key" {
		t.Errorf("provider config = %v", cfg)
	}
	if strings.Join(f.llmModelsSee, ",") != "fake-alpha,fake-beta" {
		t.Errorf("the configured base_url listed models %v; the fake LLM should already be serving there", f.llmModelsSee)
	}
	if !strings.Contains(logged.String(), "fake LLM listening on "+strings.TrimSuffix(cfg["base_url"], "/v1")+"\n") {
		t.Errorf("log does not announce the address the provider was pointed at:\n%s", logged.String())
	}

	if len(f.models) != 1 {
		t.Fatalf("models = %v", f.models)
	}
	m := f.models[0]
	if m.UserModelProviderId != "prov-new" || m.ModelId != "demo-model-1" || m.DisplayName != "Demo Model" ||
		m.GetContextWindow() != 128_000 || m.GetMaxOutputTokens() != 8_192 || strings.Join(m.Modalities, ",") != "text" {
		t.Errorf("model = %v", m)
	}

	if len(f.profiles) != 1 {
		t.Fatalf("profiles = %v", f.profiles)
	}
	p := f.profiles[0]
	if p.Name != "Demo Assistant" || p.GetSystemMessage() == "" || !strings.HasPrefix(p.GetWelcomeMessage(), "Welcome!") ||
		p.DefaultSettings.GetDefaultProviderId() != "prov-new" || p.DefaultSettings.GetDefaultModelId() != "demo-model-1" {
		t.Errorf("profile = %v", p)
	}
	if len(f.defaults) != 1 || f.defaults[0] != "prof-new" {
		t.Errorf("defaults = %v", f.defaults)
	}
	if _, listed := f.bearers["ListProfiles"]; listed {
		t.Error("a fresh run has no reason to list profiles")
	}

	wantTitles := []string{"Architecture tour", "Branching demo", "Markdown showcase"}
	wantAsks := []string{"Give me a quick tour of how this app works.", "How do conversation forks work?", "Show me some formatted output."}
	if len(f.convs) != 3 || len(f.sends) != 3 {
		t.Fatalf("%d conversations, %d sends; want 3 and 3", len(f.convs), len(f.sends))
	}
	for i := range wantTitles {
		if f.convs[i].GetTitle() != wantTitles[i] || f.convs[i].ProfileId != "prof-new" {
			t.Errorf("conversation %d = %v", i, f.convs[i])
		}
		if f.sends[i].ConversationId != fmt.Sprintf("conv-%d", i+1) || f.sends[i].Content != wantAsks[i] {
			t.Errorf("send %d = %v", i, f.sends[i])
		}
		if f.polls[fmt.Sprintf("run-%d", i+1)] != 1 {
			t.Errorf("run-%d polled %d times, want once", i+1, f.polls[fmt.Sprintf("run-%d", i+1)])
		}
		if !strings.Contains(logged.String(), fmt.Sprintf("seeded conversation %q\n", wantTitles[i])) {
			t.Errorf("log missing the line for %q", wantTitles[i])
		}
	}
	if !strings.HasSuffix(logged.String(), "done — provider, model, default profile, and 3 conversations seeded\n") {
		t.Errorf("log does not end with the summary:\n%s", logged.String())
	}
}

// A second run against the same server extends it: the provider and profile
// are found, not duplicated, and the three standard conversations are left
// alone.
func TestRun_ReusesAnExistingSeed(t *testing.T) {
	logged := captureLog(t)
	f := newFake()
	f.fail["CreateUserModelProvider"] = connect.NewError(connect.CodeAlreadyExists, errors.New("duplicate label"))
	f.fail["AddManualModel"] = connect.NewError(connect.CodeAlreadyExists, errors.New("duplicate model"))
	f.existingProviders = []*psmithv1.UserModelProvider{{Id: "prov-x", Label: "Other"}, {Id: "prov-old", Label: "Demo LLM"}}
	f.existingProfiles = []*psmithv1.Profile{{Id: "prof-x", Name: "Other"}, {Id: "prof-old", Name: "Demo Assistant"}}
	f.runningPolls = 1

	if err := seed(t, f, "-heavy", "2", "-xl", "3"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.profiles) != 0 {
		t.Errorf("created %d profiles on a reuse run", len(f.profiles))
	}
	if len(f.defaults) != 1 || f.defaults[0] != "prof-old" {
		t.Errorf("defaults = %v, want the existing profile", f.defaults)
	}

	if len(f.convs) != 2 {
		t.Fatalf("conversations = %v, want only the heavy and xl ones", f.convs)
	}
	if f.convs[0].GetTitle() != "Scroll Heavy — 2 × 800w" || f.convs[1].GetTitle() != "Scroll XL — 3 turns" || f.convs[0].ProfileId != "prof-old" {
		t.Errorf("conversations = %v", f.convs)
	}
	var asks []string
	for _, s := range f.sends {
		asks = append(asks, s.ConversationId+"|"+s.Content)
	}
	want := []string{
		"conv-1|heavy filler 0 — ", "conv-1|heavy filler 1 — q",
		"conv-2|filler 0 — ", "conv-2|filler 1 — padding ", "conv-2|filler 2 — padding padding ",
	}
	if strings.Join(asks, "\n") != strings.Join(want, "\n") {
		t.Errorf("sends =\n%s\nwant\n%s", strings.Join(asks, "\n"), strings.Join(want, "\n"))
	}
	// Each run reported RUNNING once, so the seeder had to come back.
	for run, n := range f.polls {
		if n != 2 {
			t.Errorf("%s polled %d times, want 2 (wait for it to leave RUNNING)", run, n)
		}
	}
	for _, line := range []string{
		"reusing existing Demo LLM provider\n",
		"reusing existing Demo Assistant profile\n",
		"seeded \"Scroll Heavy — 2 × 800w\"\n",
		"seeded \"Scroll XL — 3 turns\"\n",
		"done — provider, model, default profile, and 0 conversations seeded\n",
	} {
		if !strings.Contains(logged.String(), line) {
			t.Errorf("log missing %q:\n%s", line, logged.String())
		}
	}
}

func TestRun_ReuseWithoutAProfileCreatesOne(t *testing.T) {
	captureLog(t)
	for name, mutate := range map[string]func(*fakePsmithd){
		"profile deleted since": func(f *fakePsmithd) { f.existingProfiles = []*psmithv1.Profile{{Id: "prof-x", Name: "Other"}} },
		"list fails":            func(f *fakePsmithd) { f.fail["ListProfiles"] = errBoom },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.fail["CreateUserModelProvider"] = errBoom
			f.existingProviders = []*psmithv1.UserModelProvider{{Id: "prov-old", Label: "Demo LLM"}}
			mutate(f)
			if err := seed(t, f); err != nil {
				t.Fatalf("run: %v", err)
			}
			if len(f.profiles) != 1 || f.profiles[0].DefaultSettings.GetDefaultProviderId() != "prov-old" {
				t.Errorf("profiles = %v, want one created against the reused provider", f.profiles)
			}
			if len(f.convs) != 0 {
				t.Errorf("a reuse run seeded %d standard conversations", len(f.convs))
			}
		})
	}
}

func TestRun_Progress(t *testing.T) {
	logged := captureLog(t)
	f := newFake()
	f.fail["CreateUserModelProvider"] = errBoom
	f.existingProviders = []*psmithv1.UserModelProvider{{Id: "prov-old", Label: "Demo LLM"}}
	if err := seed(t, f, "-heavy", "20", "-xl", "40"); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, line := range []string{"heavy: 20/20 turns\n", "xl: 20/40 turns\n", "xl: 40/40 turns\n"} {
		if !strings.Contains(logged.String(), line) {
			t.Errorf("log missing %q", line)
		}
	}
	if strings.Contains(logged.String(), "heavy: 40/") {
		t.Error("heavy logged progress past its own turn count")
	}
}

func TestRun_SetDefaultFailureIsNotFatal(t *testing.T) {
	logged := captureLog(t)
	f := newFake()
	f.fail["SetDefaultProfile"] = errBoom
	// One RUNNING answer per run also exercises the wait between polls.
	f.runningPolls = 1
	if err := seed(t, f); err != nil {
		t.Fatalf("run: %v", err)
	}
	for run, n := range f.polls {
		if n != 2 {
			t.Errorf("%s polled %d times, want 2", run, n)
		}
	}
	if !strings.Contains(logged.String(), "set default profile: internal: boom (continuing)\n") || len(f.convs) != 3 {
		t.Errorf("want a logged warning and the conversations still seeded; %d conversations, log:\n%s", len(f.convs), logged.String())
	}
}

func TestRun_Failures(t *testing.T) {
	captureLog(t)
	for _, c := range []struct {
		name    string
		args    []string
		mutate  func(*fakePsmithd)
		wantErr string
	}{
		{"login", nil, func(f *fakePsmithd) { f.fail["Login"] = errBoom }, "login: internal: boom"},
		{"provider create and list both fail", nil, func(f *fakePsmithd) {
			f.fail["CreateUserModelProvider"] = errBoom
			f.fail["ListUserModelProviders"] = connect.NewError(connect.CodeUnavailable, errors.New("down"))
		}, "create provider: internal: boom (list fallback failed: unavailable: down)"},
		{"provider create fails and none exists", nil, func(f *fakePsmithd) {
			f.fail["CreateUserModelProvider"] = errBoom
			f.existingProviders = []*psmithv1.UserModelProvider{{Id: "p", Label: "Other"}}
		}, "create provider: internal: boom"},
		{"add model", nil, func(f *fakePsmithd) { f.fail["AddManualModel"] = errBoom }, "add model: "},
		{"create profile", nil, func(f *fakePsmithd) { f.fail["CreateProfile"] = errBoom }, "create profile: "},
		{"create conversation", nil, func(f *fakePsmithd) { f.fail["CreateConversation"] = errBoom }, "create conversation: "},
		{"send", nil, func(f *fakePsmithd) { f.fail["SendMessage"] = errBoom }, "send: "},
		{"create heavy conversation", []string{"-heavy", "1"}, func(f *fakePsmithd) { f.fail["CreateConversation:Scroll Heavy — 1 × 800w"] = errBoom }, "create heavy conversation: "},
		{"create xl conversation", []string{"-xl", "1"}, func(f *fakePsmithd) { f.fail["CreateConversation:Scroll XL — 1 turns"] = errBoom }, "create xl conversation: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			c.mutate(f)
			err := seed(t, f, c.args...)
			if err == nil || !strings.HasPrefix(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want prefix %q", err, c.wantErr)
			}
		})
	}

	// Sends in the heavy and xl loops: reuse mode skips the standard
	// conversations, so the first send is the loop's own.
	for _, c := range []struct{ flag, wantErr string }{
		{"-heavy", "heavy send 0: "},
		{"-xl", "xl send 0: "},
	} {
		t.Run(c.flag+" send", func(t *testing.T) {
			f := newFake()
			f.fail["CreateUserModelProvider"] = errBoom
			f.existingProviders = []*psmithv1.UserModelProvider{{Id: "prov-old", Label: "Demo LLM"}}
			f.fail["SendMessage"] = errBoom
			err := seed(t, f, c.flag, "2")
			if err == nil || !strings.HasPrefix(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want prefix %q", err, c.wantErr)
			}
		})
	}
}

func TestRun_FlagAndListenErrors(t *testing.T) {
	captureLog(t)
	var stderr bytes.Buffer
	if err := run(t.Context(), []string{"-llm-port", "many"}, &stderr); !errors.Is(err, errUsage) {
		t.Errorf("bad port: err = %v, want errUsage", err)
	}
	if !strings.Contains(stderr.String(), "invalid value \"many\" for flag -llm-port") {
		t.Errorf("stderr = %q", stderr.String())
	}
	if err := run(t.Context(), []string{"-h"}, &stderr); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: err = %v, want flag.ErrHelp", err)
	}

	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	f := newFake()
	port := fmt.Sprint(held.Addr().(*net.TCPAddr).Port)
	err = run(t.Context(), []string{"-addr", f.serve(t), "-llm-port", port}, &stderr)
	if err == nil || !strings.HasPrefix(err.Error(), "fake llm: listen tcp 127.0.0.1:"+port) {
		t.Errorf("port in use: err = %v", err)
	}
	if f.login != nil {
		t.Error("seeding started although the fake LLM could not listen")
	}
}

var listeningRE = regexp.MustCompile(`fake LLM listening on (http://127\.0\.0\.1:\d+)\n`)

// With -llm-only nothing is seeded; the process serves the fake LLM until
// it is stopped.
func TestRun_LLMOnlyServesUntilCancelled(t *testing.T) {
	logged := captureLog(t)
	f := newFake()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	announced := logged.seen("fake LLM listening on ")
	mode := logged.seen("llm-only mode")
	go func() { done <- run(ctx, []string{"-addr", f.serve(t), "-llm-port", "0", "-llm-only"}, io.Discard) }()
	<-announced
	<-mode

	url := listeningRE.FindStringSubmatch(logged.String())[1]
	resp, err := http.Post(url+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"messages":[{"role":"user","content":"filler 1"}]}`))
	if err != nil {
		t.Fatalf("fake LLM not serving: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.HasSuffix(string(body), "data: [DONE]\n\n") {
		t.Errorf("stream did not finish:\n%s", body)
	}
	select {
	case err := <-done:
		t.Fatalf("run returned %v while it should still be serving", err)
	default:
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("run after cancel: %v", err)
	}
	if f.login != nil {
		t.Error("-llm-only logged in")
	}
	if conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://")); err == nil {
		conn.Close()
		t.Error("the fake LLM is still listening after run returned")
	}
}

func TestRun_KeepStaysAliveAfterSeeding(t *testing.T) {
	logged := captureLog(t)
	f := newFake()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	staying := logged.seen("staying alive to serve the fake LLM")
	go func() { done <- run(ctx, []string{"-addr", f.serve(t), "-llm-port", "0", "-keep"}, io.Discard) }()
	<-staying

	url := listeningRE.FindStringSubmatch(logged.String())[1]
	resp, err := http.Get(url + "/v1/models")
	if err != nil {
		t.Fatalf("fake LLM not serving after seeding: %v", err)
	}
	resp.Body.Close()
	if len(f.sends) != 3 {
		t.Errorf("%d sends before staying alive, want the seed finished", len(f.sends))
	}
	select {
	case err := <-done:
		t.Fatalf("run returned %v with -keep", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("run after cancel: %v", err)
	}
}

func TestExitCode(t *testing.T) {
	logged := captureLog(t)
	for _, c := range []struct {
		err  error
		want int
	}{{nil, 0}, {flag.ErrHelp, 0}, {errUsage, 2}} {
		if got := exitCode(c.err); got != c.want {
			t.Errorf("exitCode(%v) = %d, want %d", c.err, got, c.want)
		}
	}
	if logged.String() != "" {
		t.Errorf("logged %q for outcomes that are already reported", logged.String())
	}
	if got := exitCode(errors.New("login: unauthenticated")); got != 1 || logged.String() != "login: unauthenticated\n" {
		t.Errorf("failure: exit %d, logged %q", got, logged.String())
	}
}

type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content *string `json:"content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// complete posts one user prompt to the fake LLM and returns the content
// deltas, the final chunk, and whether [DONE] closed the stream.
func complete(t *testing.T, h http.Handler, prompt string) (deltas []string, last sseChunk, done bool) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"messages": []map[string]string{{"role": "user", "content": prompt}}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body)))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d, content type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	sc := bufio.NewScanner(rec.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			t.Fatalf("not an SSE data line: %q", line)
		}
		if data == "[DONE]" {
			done = true
			continue
		}
		if done {
			t.Fatalf("data after [DONE]: %q", line)
		}
		var c sseChunk
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			t.Fatalf("chunk %q: %v", data, err)
		}
		last = c
		if len(c.Choices) == 1 && c.Choices[0].Delta.Content != nil {
			deltas = append(deltas, *c.Choices[0].Delta.Content)
		}
	}
	return deltas, last, done
}

func TestFakeLLM_StreamsTheRoutedResponse(t *testing.T) {
	t.Parallel()
	h := fakeLLM(0, 0)

	deltas, last, done := complete(t, h, "anything at all")
	if strings.Join(deltas, "") != canned {
		t.Errorf("default prompt did not reassemble to the canned text")
	}
	if !done || last.Choices[0].FinishReason != "stop" || last.Usage == nil || last.Usage.PromptTokens != 420 || last.Usage.CompletionTokens != 128 {
		t.Errorf("stream end: done %v, last %+v", done, last)
	}
	for i, d := range deltas[:len(deltas)-1] {
		if len(d) != 24 {
			t.Errorf("delta %d is %d bytes, want 24", i, len(d))
		}
	}

	// Word-per-chunk: every delta is one token, and they add back up.
	want, _, _ := pickResponse("echo Periwinkle")
	deltas, _, done = complete(t, h, "echo Periwinkle")
	if !done || strings.Join(deltas, "") != want {
		t.Fatalf("echo did not reassemble: %q", strings.Join(deltas, ""))
	}
	if len(deltas) != len(strings.Fields(want)) {
		t.Errorf("%d deltas for %d words", len(deltas), len(strings.Fields(want)))
	}
	for i, d := range deltas {
		if len(strings.Fields(d)) != 1 {
			t.Errorf("delta %d = %q, want exactly one word", i, d)
		}
	}

	// A chunk size larger than the text sends it whole.
	want, _, _ = pickResponse("filler 12")
	deltas, _, _ = complete(t, h, "filler 12")
	if len(deltas) != 1 || deltas[0] != want {
		t.Errorf("filler came back in %d deltas", len(deltas))
	}
}

// The filler reply quotes its prompt, so a prompt of two-byte runes at an odd
// offset puts the 512-byte cut in the middle of one.
func TestFakeLLM_NeverSplitsARune(t *testing.T) {
	t.Parallel()
	prompt := "filler x" + strings.Repeat("é", 300)
	want, chunk, _ := pickResponse(prompt)
	if utf8.RuneStart(want[chunk]) {
		t.Fatalf("byte %d of the reply starts a rune; the prompt no longer forces a mid-rune cut", chunk)
	}
	deltas, _, done := complete(t, fakeLLM(0, 0), prompt)
	if !done || strings.Join(deltas, "") != want {
		t.Fatalf("reply did not reassemble; %d deltas", len(deltas))
	}
	if len(deltas) != 2 || len(deltas[0]) != chunk+1 {
		t.Fatalf("%d deltas, first is %d bytes; want the cut moved one byte to the rune boundary", len(deltas), len(deltas[0]))
	}
	for i, d := range deltas {
		if !utf8.ValidString(d) {
			t.Errorf("delta %d is not valid UTF-8", i)
		}
	}
}

func TestPickResponse_FillerAndHeavyVaryByPromptLength(t *testing.T) {
	t.Parallel()
	// The variant is chosen by len(prompt): "filler" is 6 bytes.
	pad := func(base string, n int) string { return base + strings.Repeat(".", n-len(base)) }
	for _, c := range []struct {
		prompt           string
		want, wantAbsent string
		paragraphs       int
	}{
		{pad("filler", 6), "```sh\necho seeded\n```", "| k | v |", 1},
		{pad("filler", 10), "| k | v |", "echo seeded", 2},
		{pad("filler", 7), "> A blockquote", "| k | v |", 2},
		{pad("filler", 8), "", "blockquote", 3},
		{pad("heavy", 12), "func measure(rows []Row) int", "", 8},
		{pad("heavy", 12), "- **A bulleted point**", "", 8},
		{pad("heavy", 7), "## Reply 7", "func measure", 8},
	} {
		text, _, _ := pickResponse(c.prompt)
		if c.want != "" && !strings.Contains(text, c.want) {
			t.Errorf("pickResponse(%q) missing %q", c.prompt, c.want)
		}
		if c.wantAbsent != "" && strings.Contains(text, c.wantAbsent) {
			t.Errorf("pickResponse(%q) should not contain %q", c.prompt, c.wantAbsent)
		}
		got := strings.Count(text, "A short paragraph of settled history")
		if strings.HasPrefix(c.prompt, "heavy") {
			got = strings.Count(text, "Paragraph ")
		}
		if got != c.paragraphs {
			t.Errorf("pickResponse(%q) has %d paragraphs, want %d", c.prompt, got, c.paragraphs)
		}
	}
}

func TestLastUserContent_SkipsTrailingNonUserMessages(t *testing.T) {
	t.Parallel()
	body := []byte(`{"messages":[{"role":"user","content":"the ask"},{"role":"assistant","content":"partial"},{"role":"tool","content":"result"}]}`)
	if got := lastUserContent(body); got != "the ask" {
		t.Errorf("lastUserContent = %q, want the newest user message", got)
	}
	if got := lastUserContent([]byte(`{"messages":[{"role":"system","content":"only"}]}`)); got != "" {
		t.Errorf("no user message: got %q, want empty", got)
	}
}

func TestFakeLLM_FailAndSlowStart(t *testing.T) {
	t.Parallel()
	h := fakeLLM(40*time.Millisecond, 0)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"messages":[{"role":"user","content":"please failnow"}]}`)))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "the fake model was asked to fail") {
		t.Errorf("failnow: status %d body %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "data: ") {
		t.Error("failnow streamed chunks before failing")
	}

	// time.Sleep never returns early, so a lower bound is exact under load.
	start := time.Now()
	deltas, _, done := complete(t, h, "slowstart filler 1")
	if elapsed := time.Since(start); elapsed < 40*time.Millisecond {
		t.Errorf("slowstart answered in %v, want the first chunk held back 40ms", elapsed)
	}
	if !done || len(deltas) == 0 {
		t.Error("slowstart should still stream once it starts")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"fake-alpha"`) {
		t.Errorf("GET /v1/models: status %d body %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET on the completions route: status %d, want 405", rec.Code)
	}
}

// "expiring N" answers with a shown status block and a hidden plan, both
// after="1", then an answer, each carrying N so a test can tell turns apart.
func TestFakeLLM_ExpiringReplyCarriesItsTurnNumber(t *testing.T) {
	h := fakeLLM(0, 0)
	deltas, _, done := complete(t, h, "expiring 3 please")
	text := strings.Join(deltas, "")
	if !done {
		t.Fatal("no [DONE]")
	}
	for _, want := range []string{
		"<expires after=\"1\">\nStatus 3: marker STATUS3 here.\n</expires>",
		"<expires after=\"1\" hidden>\nSECRET3 plan for the model only.\n</expires>",
		"Answer 3 is DONE3.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("reply lacks %q:\n%s", want, text)
		}
	}
	if len(deltas) < 10 {
		t.Errorf("the reply came in %d chunks; tags have to arrive in pieces", len(deltas))
	}
}

// The fake keeps what it was sent, so an end-to-end test can read back the
// prompt a client's send produced.
func TestFakeLLM_RequestsAreReadBack(t *testing.T) {
	h := fakeLLM(0, 0)
	complete(t, h, "echo apple")
	complete(t, h, "echo banana")

	get := func(query string) []string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/requests"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /requests%s: %d", query, rec.Code)
		}
		var out struct {
			Requests []string `json:"requests"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out.Requests
	}
	if all := get(""); len(all) != 2 || !strings.Contains(all[0], "apple") || !strings.Contains(all[1], "banana") {
		t.Errorf("all requests = %v, want both in order", all)
	}
	if some := get("?contains=banana"); len(some) != 1 || !strings.Contains(some[0], "echo banana") {
		t.Errorf("filtered = %v", some)
	}
	if none := get("?contains=cherry"); len(none) != 0 {
		t.Errorf("filter matched nothing but returned %v", none)
	}
}
