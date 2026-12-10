package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
)

type probeCall struct {
	bearer string
	req    *psmithv1.TestUserModelRequest
}

// fakePsmithd serves two providers. "Zeta" has a thinking model and a plain
// one; "Alpha" has one plain model. Listed Zeta-first so the report's
// sorting is visible.
type fakePsmithd struct {
	psmithv1connect.UnimplementedAuthServiceHandler
	psmithv1connect.UnimplementedModelProvidersServiceHandler

	mu    sync.Mutex
	calls []probeCall
	login *psmithv1.LoginRequest

	loginErr, listProvidersErr error
	// listModelsErr fails ListUserModels for one provider id.
	listModelsErr string
	// answer decides one probe's outcome; nil means ok.
	answer func(ctx context.Context, req *psmithv1.TestUserModelRequest) (*psmithv1.TestUserModelResponse, error)
}

func (f *fakePsmithd) Login(_ context.Context, req *connect.Request[psmithv1.LoginRequest]) (*connect.Response[psmithv1.LoginResponse], error) {
	if f.loginErr != nil {
		return nil, f.loginErr
	}
	f.login = req.Msg
	return connect.NewResponse(&psmithv1.LoginResponse{SessionToken: "tok-9"}), nil
}

func (f *fakePsmithd) ListUserModelProviders(context.Context, *connect.Request[psmithv1.ListUserModelProvidersRequest]) (*connect.Response[psmithv1.ListUserModelProvidersResponse], error) {
	if f.listProvidersErr != nil {
		return nil, f.listProvidersErr
	}
	return connect.NewResponse(&psmithv1.ListUserModelProvidersResponse{Providers: []*psmithv1.UserModelProvider{
		{Id: "pz", Type: "anthropic", Label: "Zeta"},
		{Id: "pa", Type: "openai", Label: "Alpha"},
	}}), nil
}

func (f *fakePsmithd) ListUserModels(_ context.Context, req *connect.Request[psmithv1.ListUserModelsRequest]) (*connect.Response[psmithv1.ListUserModelsResponse], error) {
	if req.Msg.UserModelProviderId == f.listModelsErr {
		return nil, connect.NewError(connect.CodeInternal, errors.New("models unavailable"))
	}
	switch req.Msg.UserModelProviderId {
	case "pz":
		return connect.NewResponse(&psmithv1.ListUserModelsResponse{Models: []*psmithv1.UserModel{
			{ModelId: "thinker", DisplayName: "Thinker", Capabilities: &psmithv1.ModelCapabilities{Thinking: true, ToolUse: true, Vision: true, PromptCaching: true, GeneratesImages: true}},
			{ModelId: "plain", DisplayName: "Plain"},
		}}), nil
	case "pa":
		return connect.NewResponse(&psmithv1.ListUserModelsResponse{Models: []*psmithv1.UserModel{
			{ModelId: "mini", DisplayName: "Mini", Capabilities: &psmithv1.ModelCapabilities{ToolUse: true}},
		}}), nil
	}
	return nil, connect.NewError(connect.CodeNotFound, errors.New("no such provider"))
}

func (f *fakePsmithd) TestUserModel(ctx context.Context, req *connect.Request[psmithv1.TestUserModelRequest]) (*connect.Response[psmithv1.TestUserModelResponse], error) {
	f.mu.Lock()
	f.calls = append(f.calls, probeCall{bearer: req.Header().Get("Authorization"), req: req.Msg})
	f.mu.Unlock()
	if f.answer != nil {
		resp, err := f.answer(ctx, req.Msg)
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(resp), nil
	}
	return connect.NewResponse(&psmithv1.TestUserModelResponse{Ok: true, LatencyMs: 42}), nil
}

func (f *fakePsmithd) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(psmithv1connect.NewAuthServiceHandler(f))
	mux.Handle(psmithv1connect.NewModelProvidersServiceHandler(f))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func runReportFor(t *testing.T, f *fakePsmithd, extra ...string) (runReport, string, string) {
	t.Helper()
	addr := f.serve(t)
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), append([]string{"-addr", addr}, extra...), &stdout, &stderr); err != nil {
		t.Fatalf("run: %v", err)
	}
	var r runReport
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
		t.Fatalf("stdout is not a report: %v\n%s", err, stdout.String())
	}
	return r, addr, stderr.String()
}

func resultsByProbe(tr targetResult) map[string]probeResult {
	m := map[string]probeResult{}
	for _, r := range tr.Results {
		m[r.Probe] = r
	}
	return m
}

func TestRun_FullBattery(t *testing.T) {
	t.Parallel()
	f := &fakePsmithd{}
	report, addr, stderr := runReportFor(t, f, "-u", "ada", "-p", "pw")

	if f.login.Username != "ada" || f.login.Password != "pw" {
		t.Errorf("login = %v", f.login)
	}
	if report.ToolVersion != toolVersion || report.PsmithdAddr != addr {
		t.Errorf("header = %q / %q", report.ToolVersion, report.PsmithdAddr)
	}
	if report.StartedAt.IsZero() || report.CompletedAt.Before(report.StartedAt) {
		t.Errorf("timestamps: started %v completed %v", report.StartedAt, report.CompletedAt)
	}

	var order []string
	for _, tr := range report.Targets {
		order = append(order, tr.ProviderLabel+":"+tr.ModelID)
	}
	if got := strings.Join(order, " "); got != "Alpha:mini Zeta:plain Zeta:thinker" {
		t.Fatalf("targets = %q, want them sorted by label then model", got)
	}

	thinker := report.Targets[2]
	if thinker.UserModelProviderID != "pz" || thinker.ProviderType != "anthropic" || thinker.DisplayName != "Thinker" {
		t.Errorf("thinker target = %+v", thinker)
	}
	if thinker.Capabilities != (capabilities{Thinking: true, ToolUse: true, Vision: true, PromptCaching: true, GeneratesImages: true}) {
		t.Errorf("thinker capabilities = %+v", thinker.Capabilities)
	}
	if report.Targets[1].Capabilities != (capabilities{}) {
		t.Errorf("a model with no capabilities message should report all false, got %+v", report.Targets[1].Capabilities)
	}

	thinkingProbes := map[string]bool{"thinking_low": true, "thinking_with_temperature_half": true, "thinking_xhigh": true}
	for _, tr := range report.Targets {
		if len(tr.Results) != len(probes) {
			t.Errorf("%s: %d results, want one per probe (%d)", tr.ModelID, len(tr.Results), len(probes))
		}
		for i, r := range tr.Results {
			if r.Probe != probes[i].Name {
				t.Errorf("%s result %d is %q, want %q", tr.ModelID, i, r.Probe, probes[i].Name)
			}
			want := probeResult{Probe: r.Probe, Status: "ok", LatencyMs: 42}
			if thinkingProbes[r.Probe] && tr.ModelID != "thinker" {
				want = probeResult{Probe: r.Probe, Status: "skipped"}
			}
			if r != want {
				t.Errorf("%s/%s = %+v, want %+v", tr.ModelID, r.Probe, r, want)
			}
		}
	}

	// Skipped probes are never sent.
	if want := 3*len(probes) - 2*3; len(f.calls) != want {
		t.Errorf("%d probes sent, want %d", len(f.calls), want)
	}
	for _, c := range f.calls {
		if c.bearer != "Bearer tok-9" {
			t.Fatalf("probe carried Authorization %q", c.bearer)
		}
	}
	if !strings.Contains(stderr, "[Zeta/thinker] thinking_xhigh → ok\n") || strings.Contains(stderr, "[Alpha/mini] thinking_low") {
		t.Errorf("progress lines wrong:\n%s", stderr)
	}
}

// Each probe must put exactly its own field on the wire, since the report
// attributes a rejection to that field.
func TestRun_ProbesSendTheirSettings(t *testing.T) {
	t.Parallel()
	f := &fakePsmithd{}
	runReportFor(t, f, "-models", "pz:thinker")

	f64 := func(v float64) *float64 { return &v }
	i32 := func(v int32) *int32 { return &v }
	low := &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_LOW}
	want := []*psmithv1.CallSettings{
		{},
		{Temperature: f64(0)},
		{Temperature: f64(1)},
		{Temperature: f64(1.5)},
		{Temperature: f64(2)},
		{TopP: f64(0.5)},
		{TopK: i32(40)},
		{MaxOutputTokens: i32(4)},
		{StopSequences: []string{"END"}},
		{Thinking: low, MaxOutputTokens: i32(2048)},
		{Thinking: low, Temperature: f64(0.5), MaxOutputTokens: i32(2048)},
		{Thinking: &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_XHIGH}, MaxOutputTokens: i32(2048)},
		{Openai: &psmithv1.OpenAIExtras{FrequencyPenalty: f64(0.5)}},
		{Openai: &psmithv1.OpenAIExtras{PresencePenalty: f64(0.5)}},
		{Openai: &psmithv1.OpenAIExtras{Seed: i32(42)}},
		{Openai: &psmithv1.OpenAIExtras{TopLogprobs: i32(3)}},
		{Openai: &psmithv1.OpenAIExtras{ResponseFormat: &psmithv1.ResponseFormat{Kind: &psmithv1.ResponseFormat_JsonObject{JsonObject: true}}}},
	}
	if len(f.calls) != len(want) || len(want) != len(probes) {
		t.Fatalf("%d calls, %d expectations, %d probes", len(f.calls), len(want), len(probes))
	}
	for i, c := range f.calls {
		if c.req.UserModelProviderId != "pz" || c.req.ModelId != "thinker" {
			t.Errorf("call %d targeted %s:%s", i, c.req.UserModelProviderId, c.req.ModelId)
		}
		if !proto.Equal(c.req.CallSettings, want[i]) {
			t.Errorf("probe %s sent %v, want %v", probes[i].Name, c.req.CallSettings, want[i])
		}
	}
}

func TestRun_Filters(t *testing.T) {
	t.Parallel()
	f := &fakePsmithd{}
	report, _, _ := runReportFor(t, f, "-only", "baseline, top_k_forty,not_a_probe", "-models", " pa:mini ,pz:plain")
	if len(report.Targets) != 2 || report.Targets[0].ModelID != "mini" || report.Targets[1].ModelID != "plain" {
		t.Fatalf("targets = %+v, want mini and plain only", report.Targets)
	}
	for _, tr := range report.Targets {
		if len(tr.Results) != 2 || tr.Results[0].Probe != "baseline" || tr.Results[1].Probe != "top_k_forty" {
			t.Errorf("%s results = %+v, want baseline and top_k_forty", tr.ModelID, tr.Results)
		}
	}
	if len(f.calls) != 4 {
		t.Errorf("%d probes sent, want 4", len(f.calls))
	}

	none := &fakePsmithd{}
	report, _, _ = runReportFor(t, none, "-models", "pz:missing")
	if len(report.Targets) != 0 || len(none.calls) != 0 {
		t.Errorf("a filter matching nothing produced %d targets and %d calls", len(report.Targets), len(none.calls))
	}
}

func TestRun_ClassifiesRejections(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("e", 500)
	f := &fakePsmithd{answer: func(ctx context.Context, req *psmithv1.TestUserModelRequest) (*psmithv1.TestUserModelResponse, error) {
		s := req.CallSettings
		switch {
		case s.GetTopK() == 40:
			return &psmithv1.TestUserModelResponse{Ok: false, ErrorMessage: "  top_k unsupported: https://x/y?key=SECRET&alt=sse  ", LatencyMs: 9}, nil
		case s.GetTopP() == 0.5:
			return nil, connect.NewError(connect.CodeInternal, errors.New(long))
		case s.GetMaxOutputTokens() == 4:
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &psmithv1.TestUserModelResponse{Ok: true, LatencyMs: 3}, nil
	}}
	report, _, stderr := runReportFor(t, f, "-models", "pa:mini", "-only", "baseline,top_k_forty,top_p_half,max_output_tokens_4", "-timeout", "50ms")
	got := resultsByProbe(report.Targets[0])

	if got["baseline"] != (probeResult{Probe: "baseline", Status: "ok", LatencyMs: 3}) {
		t.Errorf("baseline = %+v", got["baseline"])
	}
	if want := (probeResult{Probe: "top_k_forty", Status: "rejected", ErrorMessage: "top_k unsupported: https://x/y?key=REDACTED&alt=sse", LatencyMs: 9}); got["top_k_forty"] != want {
		t.Errorf("top_k_forty = %+v, want %+v", got["top_k_forty"], want)
	}
	rpcErr := got["top_p_half"]
	if rpcErr.Status != "rejected" || !strings.HasPrefix(rpcErr.ErrorMessage, "internal: eee") ||
		!strings.HasSuffix(rpcErr.ErrorMessage, "…") || len(rpcErr.ErrorMessage) != 400+len("…") {
		t.Errorf("top_p_half = %+v, want a rejection capped at 400 bytes", rpcErr)
	}
	timedOut := got["max_output_tokens_4"]
	if timedOut.Status != "rejected" || !strings.Contains(timedOut.ErrorMessage, "deadline") {
		t.Errorf("max_output_tokens_4 = %+v, want the per-probe timeout to reject it", timedOut)
	}
	if !strings.Contains(stderr, "[Alpha/mini] top_k_forty → rejected\n") {
		t.Errorf("stderr missing the rejection line:\n%s", stderr)
	}
}

func TestRun_SkipsAProviderWhoseModelsFailToList(t *testing.T) {
	t.Parallel()
	f := &fakePsmithd{listModelsErr: "pz"}
	report, _, stderr := runReportFor(t, f, "-only", "baseline")
	if len(report.Targets) != 1 || report.Targets[0].ProviderLabel != "Alpha" {
		t.Errorf("targets = %+v, want only Alpha's", report.Targets)
	}
	if !strings.Contains(stderr, "ListUserModels(Zeta) failed: ") || !strings.Contains(stderr, "— skipping provider\n") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestRun_FatalErrors(t *testing.T) {
	t.Parallel()
	denied := connect.NewError(connect.CodeUnauthenticated, errors.New("bad password"))
	for _, c := range []struct {
		name string
		f    *fakePsmithd
		args []string
		want string
	}{
		{"login", &fakePsmithd{loginErr: denied}, nil, "login: unauthenticated: bad password"},
		{"list providers", &fakePsmithd{listProvidersErr: denied}, nil, "ListUserModelProviders: "},
		{"unwritable -out", &fakePsmithd{}, []string{"-only", "baseline", "-out", filepath.Join(t.TempDir(), "no", "such", "dir", "r.json")}, "write: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			err := run(t.Context(), append([]string{"-addr", c.f.serve(t)}, c.args...), &stdout, &stderr)
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("err = %v, want prefix %q", err, c.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
		})
	}
}

func TestRun_WritesToAFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "report.json")
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"-addr", (&fakePsmithd{}).serve(t), "-only", "baseline", "-out", path}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v", err)
	}
	if stdout.String() != "wrote "+path+"\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r runReport
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Targets) != 3 {
		t.Errorf("file holds %d targets (err %v), want 3", len(r.Targets), err)
	}
	if !bytes.Contains(raw, []byte("\n  \"tool_version\": \"discover-constraints/2\"")) {
		t.Errorf("report is not indented JSON:\n%s", raw)
	}
}

func TestRun_AutoNamesTheFileByStartTime(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"-addr", (&fakePsmithd{}).serve(t), "-only", "baseline", "-out", "auto"}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v", err)
	}
	m := regexp.MustCompile(`^wrote (server/modelmeta/constraint_probes/(\d{8}-\d{6})\.json)\n$`).FindStringSubmatch(stdout.String())
	if m == nil {
		t.Fatalf("stdout = %q", stdout.String())
	}
	raw, err := os.ReadFile(filepath.Join(dir, m[1]))
	if err != nil {
		t.Fatal(err)
	}
	var r runReport
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	if got := r.StartedAt.Format("20060102-150405"); got != m[2] {
		t.Errorf("file is named %s but the run started at %s", m[2], got)
	}

	// With a file where the directory should go, the run reports mkdir.
	blocked := t.TempDir()
	t.Chdir(blocked)
	if err := os.WriteFile("server", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err = run(t.Context(), []string{"-addr", (&fakePsmithd{}).serve(t), "-only", "baseline", "-out", "auto"}, &stdout, &stderr)
	if err == nil || !strings.HasPrefix(err.Error(), "mkdir: ") {
		t.Errorf("err = %v, want a mkdir error", err)
	}

	// The directory exists but cannot take the file.
	readonly := t.TempDir()
	t.Chdir(readonly)
	leaf := filepath.Join(readonly, "server/modelmeta/constraint_probes")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(leaf, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(leaf, 0o755) })
	err = run(t.Context(), []string{"-addr", (&fakePsmithd{}).serve(t), "-only", "baseline", "-out", "auto"}, &stdout, &stderr)
	if err == nil || !strings.HasPrefix(err.Error(), "write: ") {
		t.Errorf("err = %v, want a write error", err)
	}
}

func TestRun_Flags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"-timeout", "soon"}, &stdout, &stderr); !errors.Is(err, errUsage) {
		t.Errorf("bad duration: err = %v, want errUsage", err)
	}
	if !strings.Contains(stderr.String(), "invalid value \"soon\" for flag -timeout") {
		t.Errorf("stderr = %q", stderr.String())
	}
	if err := run(t.Context(), []string{"-h"}, &stdout, &stderr); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: err = %v, want flag.ErrHelp", err)
	}
}

func TestExitCode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err        error
		want       int
		wantStderr string
	}{
		{nil, 0, ""},
		{flag.ErrHelp, 0, ""},
		{errUsage, 2, ""},
		{errors.New("login: nope"), 1, "discover-constraints: login: nope\n"},
	} {
		var stderr bytes.Buffer
		if got := exitCode(c.err, &stderr); got != c.want || stderr.String() != c.wantStderr {
			t.Errorf("exitCode(%v) = %d, stderr %q; want %d, %q", c.err, got, stderr.String(), c.want, c.wantStderr)
		}
	}
}

type recordingTransport struct{ auth string }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.auth = req.Header.Get("Authorization")
	return nil, errors.New("recorded")
}

func TestBearerTransport_UsesItsBaseWhenSet(t *testing.T) {
	t.Parallel()
	base := &recordingTransport{}
	req := httptest.NewRequest(http.MethodGet, "http://psmithd.invalid/x", nil)
	if _, err := (&bearerTransport{token: "abc", base: base}).RoundTrip(req); err == nil || err.Error() != "recorded" {
		t.Fatalf("err = %v, want the base transport's", err)
	}
	if base.auth != "Bearer abc" {
		t.Errorf("base saw Authorization %q", base.auth)
	}
}

func TestShorten(t *testing.T) {
	t.Parallel()
	if got := shorten("  padded  "); got != "padded" {
		t.Errorf("shorten trims: got %q", got)
	}
	exact := strings.Repeat("a", 400)
	if got := shorten(exact); got != exact {
		t.Error("a 400-byte message should pass unchanged")
	}
	if got := shorten(exact + "b"); got != exact+"…" {
		t.Errorf("a 401-byte message should be cut at 400 with an ellipsis, got len %d", len(got))
	}
	// Redaction runs before the cut, so a secret straddling the limit cannot
	// leave a readable prefix behind.
	leaky := strings.Repeat("a", 390) + " token=SUPERSECRETVALUE"
	if got := shorten(leaky); strings.Contains(got, "SUPER") {
		t.Errorf("secret prefix survived truncation: %q", got[380:])
	}
}
