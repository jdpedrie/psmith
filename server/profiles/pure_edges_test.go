package profiles

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

// --- call settings ---------------------------------------------------------

// fullCallSettings sets every field the merge knows about, so a clone or a
// merge that drops one shows up as an inequality.
func fullCallSettings() *psmithv1.CallSettings {
	return &psmithv1.CallSettings{
		Temperature:     f64(0.7),
		TopP:            f64(0.9),
		MaxOutputTokens: i32(2048),
		TopK:            i32(40),
		StopSequences:   []string{"END", "STOP"},
		ExplicitCache:   bp(true),
		Thinking:        &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_HIGH},
		Anthropic: &psmithv1.AnthropicExtras{
			CacheEnabled: bp(true),
			CacheTtl:     ttl(psmithv1.CacheTTL_CACHE_TTL_1H),
		},
		Openai: &psmithv1.OpenAIExtras{
			Seed:              i32(7),
			FrequencyPenalty:  f64(0.1),
			PresencePenalty:   f64(0.2),
			TopLogprobs:       i32(3),
			ParallelToolCalls: bp(false),
			ServiceTier:       tier(psmithv1.ServiceTier_SERVICE_TIER_PRIORITY),
			LogitBias:         map[int32]float64{50256: -100},
			ResponseFormat: &psmithv1.ResponseFormat{Kind: &psmithv1.ResponseFormat_JsonSchema{JsonSchema: &psmithv1.JsonSchema{
				Name:        "answer",
				Description: sp("the answer"),
				Strict:      bp(true),
				Schema:      []byte(`{"type":"object"}`),
			}}},
		},
		Google: &psmithv1.GoogleExtras{
			ResponseMimeType: sp("application/json"),
			CandidateCount:   i32(2),
			ResponseSchema:   []byte(`{"type":"string"}`),
			SafetySettings: &psmithv1.SafetySettings{
				Harassment:       harm(psmithv1.HarmThreshold_HARM_THRESHOLD_BLOCK_NONE),
				HateSpeech:       harm(psmithv1.HarmThreshold_HARM_THRESHOLD_BLOCK_ONLY_HIGH),
				SexuallyExplicit: harm(psmithv1.HarmThreshold_HARM_THRESHOLD_BLOCK_NONE),
				DangerousContent: harm(psmithv1.HarmThreshold_HARM_THRESHOLD_BLOCK_ONLY_HIGH),
			},
		},
	}
}

// scribble overwrites every value reachable from cs in place. Anything that
// shares memory with cs changes with it.
func scribble(cs *psmithv1.CallSettings) {
	*cs.Temperature, *cs.TopP = -1, -1
	*cs.MaxOutputTokens, *cs.TopK = -1, -1
	cs.StopSequences[0] = "scribbled"
	*cs.ExplicitCache = false
	cs.Thinking.Effort = psmithv1.ThinkingEffort_THINKING_EFFORT_UNSPECIFIED
	*cs.Anthropic.CacheEnabled = false
	*cs.Anthropic.CacheTtl = psmithv1.CacheTTL_CACHE_TTL_UNSPECIFIED
	o := cs.Openai
	*o.Seed, *o.TopLogprobs = -1, -1
	*o.FrequencyPenalty, *o.PresencePenalty = -1, -1
	*o.ParallelToolCalls = true
	*o.ServiceTier = psmithv1.ServiceTier_SERVICE_TIER_UNSPECIFIED
	o.LogitBias[50256] = 100
	schema := o.ResponseFormat.GetJsonSchema()
	schema.Name = "scribbled"
	*schema.Description = "scribbled"
	*schema.Strict = false
	schema.Schema[0] = 'X'
	g := cs.Google
	*g.ResponseMimeType = "scribbled"
	*g.CandidateCount = -1
	g.ResponseSchema[0] = 'X'
	s := g.SafetySettings
	*s.Harassment = psmithv1.HarmThreshold_HARM_THRESHOLD_UNSPECIFIED
	*s.HateSpeech = psmithv1.HarmThreshold_HARM_THRESHOLD_UNSPECIFIED
	*s.SexuallyExplicit = psmithv1.HarmThreshold_HARM_THRESHOLD_UNSPECIFIED
	*s.DangerousContent = psmithv1.HarmThreshold_HARM_THRESHOLD_UNSPECIFIED
}

func TestMergeCallSettings_ResultNeverAliasesItsInputs(t *testing.T) {
	t.Parallel()
	// A layer that is present but carries nothing in a nested block must let
	// the other layer's block through whole.
	hollow := func() *psmithv1.CallSettings {
		return &psmithv1.CallSettings{
			Thinking:  &psmithv1.ThinkingSettings{},
			Anthropic: &psmithv1.AnthropicExtras{},
			Openai:    &psmithv1.OpenAIExtras{},
			Google:    &psmithv1.GoogleExtras{},
		}
	}
	cases := map[string]struct {
		higher, lower func() *psmithv1.CallSettings
	}{
		"only higher":                    {fullCallSettings, func() *psmithv1.CallSettings { return nil }},
		"only lower":                     {func() *psmithv1.CallSettings { return nil }, fullCallSettings},
		"higher has no nested blocks":    {func() *psmithv1.CallSettings { return &psmithv1.CallSettings{} }, fullCallSettings},
		"lower has no nested blocks":     {fullCallSettings, func() *psmithv1.CallSettings { return &psmithv1.CallSettings{} }},
		"higher has empty nested blocks": {hollow, fullCallSettings},
		"lower has empty nested blocks":  {fullCallSettings, hollow},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			higher, lower := tc.higher(), tc.lower()
			got := MergeCallSettings(higher, lower)
			if !proto.Equal(got, fullCallSettings()) {
				t.Fatalf("merge lost or changed a field:\n got %v\nwant %v", got, fullCallSettings())
			}
			scribble(got)
			if higher != nil && !proto.Equal(higher, tc.higher()) {
				t.Errorf("writing through the result changed the higher layer: %v", higher)
			}
			if lower != nil && !proto.Equal(lower, tc.lower()) {
				t.Errorf("writing through the result changed the lower layer: %v", lower)
			}
		})
	}
}

func TestMergeCallSettings_SparseLayersStaySparse(t *testing.T) {
	t.Parallel()
	sparse := &psmithv1.CallSettings{
		Openai: &psmithv1.OpenAIExtras{ResponseFormat: &psmithv1.ResponseFormat{}},
		Google: &psmithv1.GoogleExtras{SafetySettings: &psmithv1.SafetySettings{}},
	}
	got := MergeCallSettings(sparse, nil)
	if !proto.Equal(got, sparse) {
		t.Errorf("clone of a sparse layer = %v want %v", got, sparse)
	}
	if got.Temperature != nil || got.Openai.Seed != nil || got.Openai.ServiceTier != nil ||
		got.Google.ResponseMimeType != nil || got.Google.SafetySettings.Harassment != nil {
		t.Errorf("unset fields must stay unset, got %v", got)
	}
	if got.Openai.LogitBias != nil || got.StopSequences != nil {
		t.Errorf("empty collections must stay nil, got %v", got)
	}

	bare := &psmithv1.CallSettings{Google: &psmithv1.GoogleExtras{CandidateCount: i32(1)}}
	if got := MergeCallSettings(nil, bare); got.Google.SafetySettings != nil || got.Google.GetCandidateCount() != 1 {
		t.Errorf("clone invented safety settings or lost a field: %v", got)
	}
}

func TestCloneResponseFormat_Kinds(t *testing.T) {
	t.Parallel()
	if cloneResponseFormat(nil) != nil {
		t.Error("nil should clone to nil")
	}
	for name, rf := range map[string]*psmithv1.ResponseFormat{
		"text":            {Kind: &psmithv1.ResponseFormat_Text{Text: true}},
		"json object":     {Kind: &psmithv1.ResponseFormat_JsonObject{JsonObject: true}},
		"schema unset":    {Kind: &psmithv1.ResponseFormat_JsonSchema{}},
		"schema no bytes": {Kind: &psmithv1.ResponseFormat_JsonSchema{JsonSchema: &psmithv1.JsonSchema{Name: "n"}}},
		"no kind":         {},
	} {
		got := cloneResponseFormat(rf)
		if got == rf {
			t.Errorf("%s: clone returned its input", name)
		}
		if !proto.Equal(got, rf) {
			t.Errorf("%s: clone = %v want %v", name, got, rf)
		}
	}
}

func TestUnmarshalCallSettings_RejectsWrongTypes(t *testing.T) {
	t.Parallel()
	got, err := UnmarshalCallSettings([]byte(`{"temperature":"hot"}`))
	if err == nil {
		t.Fatalf("want an error, got %v", got)
	}
	if got != nil {
		t.Errorf("a failed decode should return nil settings, got %v", got)
	}
}

// --- resolver --------------------------------------------------------------

func TestResolve_ErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	badBlob := []byte(`{"call_settings":{"temperature":"hot"}}`)

	t.Run("start has undecodable defaults", func(t *testing.T) {
		p := makeProfile("solo", nil)
		p.DefaultSettings = []byte(`[1]`)
		_, err := Resolve(ctx, newLoader(p), p)
		if err == nil || !strings.Contains(err.Error(), p.ID.String()) {
			t.Errorf("err = %v, want it to name profile %s", err, p.ID)
		}
	})
	t.Run("parent row is gone", func(t *testing.T) {
		missing := uuid.New()
		child := makeProfile("child", &missing)
		_, err := Resolve(ctx, newLoader(child), child)
		if err == nil || !strings.Contains(err.Error(), "load parent "+missing.String()) {
			t.Errorf("err = %v, want a load parent error", err)
		}
	})
	t.Run("parent has undecodable call settings", func(t *testing.T) {
		parent := makeProfile("parent", nil)
		parent.DefaultSettings = badBlob
		child := makeProfile("child", &parent.ID)
		if _, err := Resolve(ctx, newLoader(parent, child), child); err == nil {
			t.Error("want an error from the parent's call_settings")
		}
	})
}

// A JSON null in default_settings decodes to no fields; the inherited call
// settings still have to land in the resolved blob.
func TestResolve_NullDefaultsStillInheritCallSettings(t *testing.T) {
	t.Parallel()
	parent := withCallSettingsBlob(t, makeProfile("parent", nil), &psmithv1.CallSettings{Temperature: f64(0.3)})
	child := makeProfile("child", &parent.ID)
	child.DefaultSettings = []byte(`null`)

	got, err := Resolve(context.Background(), newLoader(parent, child), child)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	cs := callSettingsFromResolved(t, got)
	if cs.GetTemperature() != 0.3 {
		t.Errorf("temperature = %v want the parent's 0.3", cs.GetTemperature())
	}
}

func TestOverlayCallSettings(t *testing.T) {
	t.Parallel()
	cs := &psmithv1.CallSettings{TopK: i32(5)}

	t.Run("no blob yields only call_settings", func(t *testing.T) {
		out, err := overlayCallSettings(nil, cs)
		if err != nil {
			t.Fatalf("overlay: %v", err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(m) != 1 {
			t.Errorf("keys = %v, want only call_settings", m)
		}
		back, err := UnmarshalCallSettings(m["call_settings"])
		if err != nil || back.GetTopK() != 5 {
			t.Errorf("call_settings = %s (err %v)", m["call_settings"], err)
		}
	})
	t.Run("siblings and unknown keys survive", func(t *testing.T) {
		blob := []byte(`{"default_model_id":"m1","future_key":7,"call_settings":{"top_k":1}}`)
		out, err := overlayCallSettings(blob, cs)
		if err != nil {
			t.Fatalf("overlay: %v", err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if string(m["default_model_id"]) != `"m1"` || string(m["future_key"]) != "7" {
			t.Errorf("sibling keys changed: %s", out)
		}
		back, err := UnmarshalCallSettings(m["call_settings"])
		if err != nil || back.GetTopK() != 5 {
			t.Errorf("call_settings not replaced: %s", out)
		}
	})
	t.Run("nil settings remove the key", func(t *testing.T) {
		out, err := overlayCallSettings([]byte(`{"default_model_id":"m1","call_settings":{"top_k":1}}`), nil)
		if err != nil {
			t.Fatalf("overlay: %v", err)
		}
		if string(out) != `{"default_model_id":"m1"}` {
			t.Errorf("out = %s", out)
		}
	})
	t.Run("blob that is not an object", func(t *testing.T) {
		if _, err := overlayCallSettings([]byte(`[1]`), cs); err == nil {
			t.Error("want a decode error")
		}
	})
}

// --- effective plugin names ------------------------------------------------

func TestResolveEffectivePluginNames_Edges(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	ctx := context.Background()
	alice := mustCreateUser(t, q, "alice")

	t.Run("missing profile", func(t *testing.T) {
		caps, err := ResolveRequiredModelCapabilities(ctx, q, uuid.New())
		if err == nil || !strings.Contains(err.Error(), "get profile") {
			t.Errorf("err = %v, want a get profile error", err)
		}
		if !caps.Empty() {
			t.Errorf("caps on error = %+v, want none", caps)
		}
	})

	t.Run("parent cycle", func(t *testing.T) {
		a := mustProfile(t, q, alice.ID, "cyc-a", nil)
		b := mustProfile(t, q, alice.ID, "cyc-b", &a.ID)
		if err := q.UpdateProfileParentProfileID(ctx, store.UpdateProfileParentProfileIDParams{ID: a.ID, ParentProfileID: &b.ID}); err != nil {
			t.Fatalf("close the loop: %v", err)
		}
		_, err := resolveEffectivePluginNames(ctx, q, a.ID)
		if err == nil || !strings.Contains(err.Error(), "cycle") {
			t.Errorf("err = %v, want a cycle error", err)
		}
	})

	t.Run("plugin list query fails", func(t *testing.T) {
		p := mustProfile(t, q, alice.ID, "faulted", nil)
		_, err := resolveEffectivePluginNames(ctx, store.New(failOn(pool, "ListProfilePlugins", 0, errInjected)), p.ID)
		assertInjected(t, err)
	})

	t.Run("unregistered plugin rows are skipped", func(t *testing.T) {
		p := mustProfile(t, q, alice.ID, "stale", nil)
		mustAttachPlugin(t, q, p.ID, 0, "plugin_removed_from_this_build", `{}`)
		mustAttachPlugin(t, q, p.ID, 1, "mcp", `{"transport":"stdio","command":"true"}`)
		caps, err := ResolveRequiredModelCapabilities(ctx, q, p.ID)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if !caps.ToolUse {
			t.Errorf("mcp's tool_use requirement was lost: %+v", caps)
		}
	})

	t.Run("ordinal then name across the chain", func(t *testing.T) {
		parent := mustProfile(t, q, alice.ID, "order-parent", nil)
		child := mustProfile(t, q, alice.ID, "order-child", &parent.ID)
		mustAttachPlugin(t, q, parent.ID, 0, "text_injector", `{}`)
		mustAttachPlugin(t, q, child.ID, 0, "lettered_choices", `{}`)
		mustAttachPlugin(t, q, child.ID, 1, "brave_search", `{}`)
		got, err := resolveEffectivePluginNames(ctx, q, child.ID)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		want := "lettered_choices,text_injector,brave_search"
		if strings.Join(got, ",") != want {
			t.Errorf("names = %v want %s", got, want)
		}
	})
}

// --- seed files ------------------------------------------------------------

func TestParseSeed_HeaderEdges(t *testing.T) {
	t.Parallel()

	t.Run("comments and blank lines are skipped", func(t *testing.T) {
		doc, err := parseSeed("\n\n---\n# a note\n\nwelcome_message: hi\n---\nbody")
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if doc.WelcomeMessage != "hi" || doc.SystemMessage != "body" {
			t.Errorf("doc = %+v", doc)
		}
	})

	t.Run("line without a colon", func(t *testing.T) {
		_, err := parseSeed("---\nwelcome_message hi\n---\nbody")
		if err == nil || !strings.Contains(err.Error(), "welcome_message hi") {
			t.Errorf("err = %v, want it to quote the bad line", err)
		}
	})

	t.Run("block scalar ends at the next key, and a header system_message wins", func(t *testing.T) {
		doc, err := parseSeed("---\nwelcome_message: |\n  Line one\n  Line two\nsystem_message: from the header\n---\nbody text")
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if doc.WelcomeMessage != "Line one\nLine two" {
			t.Errorf("welcome_message = %q", doc.WelcomeMessage)
		}
		if doc.SystemMessage != "from the header" {
			t.Errorf("system_message = %q, the frontmatter value should override the body", doc.SystemMessage)
		}
	})
}

func TestMustParseSeed(t *testing.T) {
	t.Parallel()
	if doc := mustParseSeed("---\nwelcome_message: hi\n---\nbody"); doc.WelcomeMessage != "hi" || doc.SystemMessage != "body" {
		t.Errorf("doc = %+v", doc)
	}

	defer func() {
		r := recover()
		msg, _ := r.(string)
		if !strings.Contains(msg, "invalid seed file") {
			t.Errorf("recovered %v, want an invalid seed file panic", r)
		}
	}()
	mustParseSeed("---\nnever closed")
}
