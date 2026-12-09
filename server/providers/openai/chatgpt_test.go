package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/server/providers"
)

const responsesDone = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"

func planDriver(t *testing.T, baseURL string) providers.StatelessProvider {
	t.Helper()
	raw, _ := json.Marshal(Config{APIKey: "access-token", BaseURL: baseURL, PresetID: PresetChatGPT})
	p, err := New(providers.Deps{}, raw)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p.(providers.StatelessProvider)
}

func sentBody(t *testing.T, body string) map[string]json.RawMessage {
	t.Helper()
	out := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, body)
	}
	return out
}

// Plan usage rejects sampling and length settings outright. A user who set
// them on the conversation would otherwise get a failed send.
func TestPlanUsage_DropsWhatTheEndpointRejectsAndNeverStores(t *testing.T) {
	srv, captured := captureRequest(t, "/responses", responsesDone)
	maxOut := 512
	ch, err := planDriver(t, srv.URL).Send(context.Background(), providers.SendRequest{
		ModelID:        "gpt-4o",
		ConversationID: "cv-1",
		Messages: []providers.WireMessage{
			{Role: "system", Content: "Be brief."},
			{Role: "user", Content: "hi"},
		},
		Settings: providers.CallSettings{Temperature: f64Ptr(0.4), TopP: f64Ptr(0.9), MaxOutputTokens: &maxOut},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	for range ch {
	}
	body := sentBody(t, *captured)
	for _, banned := range []string{"temperature", "top_p", "max_output_tokens", "truncation", "metadata", "user", "previous_response_id"} {
		if _, ok := body[banned]; ok {
			t.Errorf("request carries %s, which plan usage rejects: %s", banned, *captured)
		}
	}
	if string(body["store"]) != "false" {
		t.Errorf("store = %s, want false", body["store"])
	}
	if string(body["stream"]) != "true" {
		t.Errorf("stream = %s, want true", body["stream"])
	}
	if !strings.Contains(string(body["instructions"]), "Be brief.") {
		t.Errorf("the system message must travel as instructions: %s", *captured)
	}
	if strings.Contains(string(body["input"]), `"role":"system"`) {
		t.Errorf("a system-role input item is rejected by plan usage: %s", body["input"])
	}
}

// The same settings on a key provider still go out: the rules are the
// plan's, not the driver's.
func TestPlanUsage_RulesDoNotApplyToAKeyProvider(t *testing.T) {
	srv, captured := captureRequest(t, "/responses", responsesDone)
	raw, _ := json.Marshal(Config{APIKey: "sk", BaseURL: srv.URL, UseChatCompletions: boolPtr(false)})
	p, _ := New(providers.Deps{}, raw)
	ForceResponsesAPIForTest(p)
	ch, err := p.(providers.StatelessProvider).Send(context.Background(), providers.SendRequest{
		ModelID:  "gpt-4o",
		Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
		Settings: providers.CallSettings{Temperature: f64Ptr(0.4)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	body := sentBody(t, *captured)
	if _, ok := body["temperature"]; !ok {
		t.Errorf("a key provider lost its temperature: %s", *captured)
	}
	if string(body["store"]) == "false" {
		t.Errorf("a key provider was forced to store:false: %s", *captured)
	}
}

// The preset's base URL is api.openai.com in production. A test server's
// URL isn't, which would normally route to chat completions; plan usage has
// only the Responses API.
func TestPlanUsage_AlwaysUsesTheResponsesAPI(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(responsesDone))
	}))
	t.Cleanup(srv.Close)
	ch, err := planDriver(t, srv.URL).Send(context.Background(), providers.SendRequest{
		ModelID: "gpt-4o", Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if len(paths) != 1 || paths[0] != "/responses" {
		t.Errorf("requested %v, want /responses", paths)
	}
}

func TestPlanUsage_DiscoveryKeepsOnlyListedModels(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Write([]byte(`{"models":[
			{"slug":"gpt-plan","display_name":"GPT Plan","visibility":"list"},
			{"slug":"gpt-hidden","display_name":"Hidden","visibility":"hide"},
			{"slug":"gpt-unmarked"}
		]}`))
	}))
	t.Cleanup(srv.Close)
	models, err := planDriver(t, srv.URL).DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	var got []string
	for _, m := range models {
		got = append(got, m.ID+"="+m.DisplayName)
	}
	if strings.Join(got, ",") != "gpt-plan=GPT Plan,gpt-unmarked=gpt-unmarked" {
		t.Errorf("models = %v, want the listed and the unmarked, named by display_name or else slug", got)
	}
	if auth != "Bearer access-token" {
		t.Errorf("Authorization = %q", auth)
	}
}

func planError(t *testing.T, event string) string {
	t.Helper()
	srv, _ := captureRequest(t, "/responses", event)
	ch, err := planDriver(t, srv.URL).Send(context.Background(), providers.SendRequest{
		ModelID: "gpt-4o", Messages: []providers.WireMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for c := range ch {
		if c.Type == providers.ChunkError {
			var p struct {
				Message string `json:"message"`
			}
			json.Unmarshal(c.Payload, &p)
			return p.Message
		}
	}
	t.Fatal("no error chunk")
	return ""
}

func TestPlanUsage_ErrorsAUserCanActOnAreReworded(t *testing.T) {
	msg := planError(t, "data: {\"type\":\"error\",\"code\":\"subscription_sharing_usage_limit_exceeded\",\"message\":\"limit\"}\n\n")
	if !strings.Contains(msg, "usage limit is reached") || !strings.Contains(msg, "chatgpt.com/settings/usage") {
		t.Errorf("usage limit: %q", msg)
	}
	msg = planError(t, "data: {\"type\":\"error\",\"code\":\"subscription_sharing_invalid_user\",\"message\":\"nope\"}\n\n")
	if !strings.Contains(msg, "Sign in again") {
		t.Errorf("invalid user: %q", msg)
	}
	// Anything else is passed through as the provider worded it.
	msg = planError(t, "data: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"The server had an error\"}\n\n")
	if msg != "The server had an error" {
		t.Errorf("other error: %q", msg)
	}
}

func TestPreset_ChatGPTIsSignInOnlyAndOpenRouterOffersIt(t *testing.T) {
	if p := PresetByID(PresetChatGPT); p.SignIn != "chatgpt" || !p.SignInOnly || p.BaseURL != "https://api.openai.com/v1" || !p.Quirks.PlanUsage {
		t.Errorf("chatgpt preset = %+v", p)
	}
	if p := PresetByID(PresetOpenRouter); p.SignIn != "openrouter" || p.SignInOnly {
		t.Errorf("openrouter preset = %+v", p)
	}
	if p := PresetByID(PresetOpenAI); p.SignIn != "" || p.Quirks.PlanUsage {
		t.Errorf("openai preset = %+v", p)
	}
}
