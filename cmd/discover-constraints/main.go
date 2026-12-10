// discover-constraints fires a battery of probe requests through a
// running psmithd instance to map out which CallSettings fields each
// enabled model accepts, silently drops, or actively rejects.
//
// Output is a JSON results file (default
// server/modelmeta/constraint_probes/<timestamp>.json) that
// downstream tooling distils into the per-model constraint table the
// UI uses for guardrails.
//
// The tool is a thin Connect client — it does not touch the database
// directly, decrypt API keys, or call upstream provider APIs. Every
// probe goes through psmithd's existing TestUserModel RPC, which
// already handles auth, decryption, driver construction, and per-call
// settings dispatch. What the report measures is "what happens when
// you set this field on a real chat through Psmith" — exactly what UI
// guardrails need to know.
//
// Usage:
//
//	go run ./cmd/discover-constraints \
//	    -addr http://localhost:8080 \
//	    -u john -p password \
//	    -out auto
//
// Cost discipline: each probe is a 4-token "OK" reply at most. ~480
// calls per full run (12 models × ~17 probes × 2-ish providers
// configured) ≈ <$0.05.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
)

// probe is one (name, mutator) pair. mutate sets the field(s) under
// test on a fresh CallSettings before the per-probe send. skip lets a
// probe opt out of models that obviously can't run it (e.g. thinking
// probes on a non-thinking model). Each probe is one TestUserModel RPC.
type probe struct {
	Name   string
	Mutate func(*psmithv1.CallSettings)
	Skip   func(model *psmithv1.UserModel) bool
}

func ptrFloat(v float64) *float64 { return &v }
func ptrInt(v int32) *int32       { return &v }
func ptrBool(v bool) *bool        { return &v }

func hasThinking(m *psmithv1.UserModel) bool {
	return m.Capabilities != nil && m.Capabilities.Thinking
}

var probes = []probe{
	{Name: "baseline"},
	{Name: "temperature_zero", Mutate: func(s *psmithv1.CallSettings) { s.Temperature = ptrFloat(0.0) }},
	{Name: "temperature_one", Mutate: func(s *psmithv1.CallSettings) { s.Temperature = ptrFloat(1.0) }},
	{Name: "temperature_one_five", Mutate: func(s *psmithv1.CallSettings) { s.Temperature = ptrFloat(1.5) }},
	{Name: "temperature_two", Mutate: func(s *psmithv1.CallSettings) { s.Temperature = ptrFloat(2.0) }},
	{Name: "top_p_half", Mutate: func(s *psmithv1.CallSettings) { s.TopP = ptrFloat(0.5) }},
	{Name: "top_k_forty", Mutate: func(s *psmithv1.CallSettings) { s.TopK = ptrInt(40) }},
	{Name: "max_output_tokens_4", Mutate: func(s *psmithv1.CallSettings) { s.MaxOutputTokens = ptrInt(4) }},
	{Name: "stop_sequences", Mutate: func(s *psmithv1.CallSettings) { s.StopSequences = []string{"END"} }},
	// Thinking-capable probes: low effort on its own; low effort
	// alongside a non-1.0 temperature (Anthropic should reject this
	// pair); and the top level, which only the newest families accept
	// and the rest reject with an error naming the level.
	{
		Name: "thinking_low",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Thinking = &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_LOW}
			s.MaxOutputTokens = ptrInt(2048)
		},
		Skip: func(m *psmithv1.UserModel) bool { return !hasThinking(m) },
	},
	{
		Name: "thinking_with_temperature_half",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Thinking = &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_LOW}
			s.Temperature = ptrFloat(0.5)
			s.MaxOutputTokens = ptrInt(2048)
		},
		Skip: func(m *psmithv1.UserModel) bool { return !hasThinking(m) },
	},
	{
		Name: "thinking_xhigh",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Thinking = &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_XHIGH}
			s.MaxOutputTokens = ptrInt(2048)
		},
		Skip: func(m *psmithv1.UserModel) bool { return !hasThinking(m) },
	},
	// OpenAI-only extras. Drivers for non-OpenAI providers either
	// silently drop these (probe records "ok") or pass them through
	// to a provider that rejects them — the report surfaces both.
	{
		Name: "frequency_penalty_half",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Openai = &psmithv1.OpenAIExtras{FrequencyPenalty: ptrFloat(0.5)}
		},
	},
	{
		Name: "presence_penalty_half",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Openai = &psmithv1.OpenAIExtras{PresencePenalty: ptrFloat(0.5)}
		},
	},
	{
		Name: "openai_seed",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Openai = &psmithv1.OpenAIExtras{Seed: ptrInt(42)}
		},
	},
	{
		Name: "openai_top_logprobs",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Openai = &psmithv1.OpenAIExtras{TopLogprobs: ptrInt(3)}
		},
	},
	{
		Name: "response_format_json_object",
		Mutate: func(s *psmithv1.CallSettings) {
			s.Openai = &psmithv1.OpenAIExtras{ResponseFormat: &psmithv1.ResponseFormat{
				Kind: &psmithv1.ResponseFormat_JsonObject{JsonObject: true},
			}}
		},
	},
}

// probeResult captures one (target, probe) outcome.
type probeResult struct {
	Probe        string `json:"probe"`
	Status       string `json:"status"` // "ok" | "rejected" | "skipped"
	ErrorMessage string `json:"error_message,omitempty"`
	LatencyMs    int64  `json:"latency_ms,omitempty"`
}

// targetResult is the per-model report.
type targetResult struct {
	UserModelProviderID string        `json:"user_model_provider_id"`
	ProviderType        string        `json:"provider_type"`
	ProviderLabel       string        `json:"provider_label"`
	ModelID             string        `json:"model_id"`
	DisplayName         string        `json:"display_name"`
	Capabilities        capabilities  `json:"capabilities"`
	Results             []probeResult `json:"results"`
}

// capabilities is a small JSON-friendly mirror of ModelCapabilities so
// readers don't need to chase the proto schema to interpret the report.
type capabilities struct {
	Thinking        bool `json:"thinking"`
	ToolUse         bool `json:"tool_use"`
	Vision          bool `json:"vision"`
	PromptCaching   bool `json:"prompt_caching"`
	GeneratesImages bool `json:"generates_images"`
}

// runReport is the full output of one discovery run.
type runReport struct {
	StartedAt   time.Time      `json:"started_at"`
	CompletedAt time.Time      `json:"completed_at"`
	ToolVersion string         `json:"tool_version"`
	PsmithdAddr string         `json:"psmithd_addr"`
	Targets     []targetResult `json:"targets"`
}

const toolVersion = "discover-constraints/2"

// bearerTransport stamps every outbound request with the session
// token returned by Auth.Login. Mirrors the helper in cmd/tool-e2e.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+b.token)
	if b.base == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return b.base.RoundTrip(req)
}

func main() {
	os.Exit(exitCode(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr), os.Stderr))
}

// errUsage marks a flag error the FlagSet has already reported.
var errUsage = errors.New("usage")

// exitCode reports err the way the flag package's ExitOnError does: 0 for
// -h, 2 for a bad flag, and 1 with the error printed for anything else.
func exitCode(err error, stderr io.Writer) int {
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	}
	fmt.Fprintf(stderr, "discover-constraints: %v\n", err)
	return 1
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("discover-constraints", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "http://localhost:8080", "psmithd base URL")
	user := fs.String("u", "john", "username")
	pass := fs.String("p", "password", "password")
	out := fs.String("out", "", "output JSON path; empty = stdout, 'auto' = server/modelmeta/constraint_probes/<timestamp>.json")
	only := fs.String("only", "", "comma-separated probe names to run (default: all)")
	models := fs.String("models", "", "comma-separated provider_id:model_id pairs to limit the run")
	timeout := fs.Duration("timeout", 30*time.Second, "per-probe RPC timeout")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	// Login.
	rawClient := http.DefaultClient
	authClient := psmithv1connect.NewAuthServiceClient(rawClient, *addr)
	loginResp, err := authClient.Login(ctx, connect.NewRequest(&psmithv1.LoginRequest{
		Username: *user,
		Password: *pass,
	}))
	if err != nil {
		return fmt.Errorf("login: %v", err)
	}
	token := loginResp.Msg.SessionToken
	authedHTTP := &http.Client{Transport: &bearerTransport{token: token}}

	mpClient := psmithv1connect.NewModelProvidersServiceClient(authedHTTP, *addr)

	// Filter probes by -only.
	activeProbes := probes
	if *only != "" {
		want := map[string]struct{}{}
		for _, n := range strings.Split(*only, ",") {
			want[strings.TrimSpace(n)] = struct{}{}
		}
		filtered := make([]probe, 0, len(probes))
		for _, p := range probes {
			if _, ok := want[p.Name]; ok {
				filtered = append(filtered, p)
			}
		}
		activeProbes = filtered
	}

	// Filter targets by -models.
	var modelFilter map[string]struct{}
	if *models != "" {
		modelFilter = map[string]struct{}{}
		for _, m := range strings.Split(*models, ",") {
			modelFilter[strings.TrimSpace(m)] = struct{}{}
		}
	}

	// Enumerate enabled (provider, model) pairs via the API.
	provResp, err := mpClient.ListUserModelProviders(ctx, connect.NewRequest(&psmithv1.ListUserModelProvidersRequest{}))
	if err != nil {
		return fmt.Errorf("ListUserModelProviders: %v", err)
	}

	report := runReport{
		StartedAt:   time.Now().UTC(),
		ToolVersion: toolVersion,
		PsmithdAddr: *addr,
	}

	for _, prov := range provResp.Msg.Providers {
		modelsResp, err := mpClient.ListUserModels(ctx, connect.NewRequest(&psmithv1.ListUserModelsRequest{
			UserModelProviderId: prov.Id,
		}))
		if err != nil {
			fmt.Fprintf(stderr, "ListUserModels(%s) failed: %v — skipping provider\n", prov.Label, err)
			continue
		}
		for _, m := range modelsResp.Msg.Models {
			key := prov.Id + ":" + m.ModelId
			if modelFilter != nil {
				if _, ok := modelFilter[key]; !ok {
					continue
				}
			}
			tr := targetResult{
				UserModelProviderID: prov.Id,
				ProviderType:        prov.Type,
				ProviderLabel:       prov.Label,
				ModelID:             m.ModelId,
				DisplayName:         m.DisplayName,
				Capabilities:        capsFromProto(m.Capabilities),
			}
			for _, p := range activeProbes {
				if p.Skip != nil && p.Skip(m) {
					tr.Results = append(tr.Results, probeResult{Probe: p.Name, Status: "skipped"})
					continue
				}
				res := runProbe(ctx, mpClient, prov.Id, m.ModelId, p, *timeout)
				tr.Results = append(tr.Results, res)
				fmt.Fprintf(stderr, "[%s/%s] %s → %s\n", prov.Label, m.ModelId, p.Name, res.Status)
			}
			report.Targets = append(report.Targets, tr)
		}
	}

	report.CompletedAt = time.Now().UTC()

	// Stable ordering across runs.
	sort.Slice(report.Targets, func(i, j int) bool {
		a := report.Targets[i].ProviderLabel + ":" + report.Targets[i].ModelID
		b := report.Targets[j].ProviderLabel + ":" + report.Targets[j].ModelID
		return a < b
	})

	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal report: %v", err)
	}

	switch *out {
	case "":
		stdout.Write(encoded)
		io.WriteString(stdout, "\n")
	case "auto":
		ts := report.StartedAt.Format("20060102-150405")
		path := filepath.Join("server/modelmeta/constraint_probes", ts+".json")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			return fmt.Errorf("write: %v", err)
		}
		fmt.Fprintf(stdout, "wrote %s\n", path)
	default:
		if err := os.WriteFile(*out, encoded, 0o644); err != nil {
			return fmt.Errorf("write: %v", err)
		}
		fmt.Fprintf(stdout, "wrote %s\n", *out)
	}
	return nil
}

// runProbe issues one TestUserModel call with the probe's settings
// applied and classifies the response. ok=true → "ok"; ok=false →
// "rejected" with the upstream error string.
func runProbe(ctx context.Context, c psmithv1connect.ModelProvidersServiceClient, providerID, modelID string, p probe, timeout time.Duration) probeResult {
	settings := &psmithv1.CallSettings{}
	if p.Mutate != nil {
		p.Mutate(settings)
	}

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := c.TestUserModel(probeCtx, connect.NewRequest(&psmithv1.TestUserModelRequest{
		UserModelProviderId: providerID,
		ModelId:             modelID,
		CallSettings:        settings,
	}))
	if err != nil {
		return probeResult{Probe: p.Name, Status: "rejected", ErrorMessage: shorten(err.Error())}
	}
	r := resp.Msg
	if r.Ok {
		return probeResult{Probe: p.Name, Status: "ok", LatencyMs: r.LatencyMs}
	}
	return probeResult{Probe: p.Name, Status: "rejected", ErrorMessage: shorten(r.ErrorMessage), LatencyMs: r.LatencyMs}
}

func capsFromProto(c *psmithv1.ModelCapabilities) capabilities {
	if c == nil {
		return capabilities{}
	}
	return capabilities{
		Thinking:        c.Thinking,
		ToolUse:         c.ToolUse,
		Vision:          c.Vision,
		PromptCaching:   c.PromptCaching,
		GeneratesImages: c.GeneratesImages,
	}
}

// shorten caps an error string at a length friendly for JSON inspection
// AND scrubs any URL query-string secrets that may have leaked into the
// message. The Google Gemini driver used to auth via `?key=...`; a
// context-deadline failure embedded the full URL — key and all — into
// error_message which then landed in a committed probe JSON. Auth is
// now header-only, but third-party tools or future flows may still
// embed URLs in errors, so we redact every value of every known
// secret-bearing query param defensively.
func shorten(s string) string {
	const limit = 400
	s = redactURLSecrets(strings.TrimSpace(s))
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}

// redactURLSecrets replaces the value of any common secret-bearing
// query param (`key`, `api_key`, `access_token`, `token`) with
// "REDACTED" while leaving the rest of the string intact. Operates
// on the raw text — we don't try to parse out URLs because errors
// wrap them in various string shapes ("Post \"https://...?key=...\":
// context deadline exceeded"), and a regex is robust to that variety.
func redactURLSecrets(s string) string {
	return secretQueryParamRE.ReplaceAllString(s, "${1}=REDACTED")
}

// (?i) case-insensitive. Match `<param>=<value>` where the value runs
// up to the next `&`, whitespace, quote, or end-of-string. The
// alternation covers the param names; capture-group 1 preserves the
// original name so we can write it back.
var secretQueryParamRE = regexp.MustCompile(`(?i)\b(key|api_key|access_token|token)=[^&\s"']+`)
