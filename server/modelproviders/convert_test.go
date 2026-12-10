package modelproviders

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/proto"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

func TestMergeJSONConfig(t *testing.T) {
	t.Parallel()
	current := func(s string) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(s), nil }
	}
	cases := []struct {
		name    string
		patch   string
		current func() ([]byte, error)
		want    string
		wantErr bool
	}{
		{"patch keys win and others survive", `{"b":2,"c":3}`, current(`{"a":1,"b":1}`), `{"a":1,"b":2,"c":3}`, false},
		{"nested objects are replaced whole", `{"a":{"y":2}}`, current(`{"a":{"x":1}}`), `{"a":{"y":2}}`, false},
		{"empty current", `{"a":1}`, current(``), `{"a":1}`, false},
		{"current that is not an object is discarded", `{"a":1}`, current(`[1,2]`), `{"a":1}`, false},
		{"patch that is not an object", `[1,2]`, current(`{"a":1}`), ``, true},
		{"current cannot be loaded", `{"a":1}`, func() ([]byte, error) { return nil, errors.New("no key") }, ``, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := mergeJSONConfig([]byte(tc.patch), tc.current)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("got %s, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("mergeJSONConfig: %v", err)
			}
			var g, w any
			if err := json.Unmarshal(got, &g); err != nil {
				t.Fatalf("result is not JSON: %s", got)
			}
			_ = json.Unmarshal([]byte(tc.want), &w)
			if !reflect.DeepEqual(g, w) {
				t.Errorf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestStoreUserModelToProto_TiersWithoutFlatPricing(t *testing.T) {
	t.Parallel()
	tiers := pricingTiersToJSON([]*psmithv1.PricingTier{
		{ThresholdTokens: 200_000, InputPerMillionTokens: ptr(6.0), CacheWritePerMillionTokens: ptr(7.5)},
	})
	got := storeUserModelToProto(store.UserModel{ModelID: "m", PricingTiers: tiers}, "")
	if got.Pricing == nil || len(got.Pricing.Tiers) != 1 {
		t.Fatalf("pricing = %+v, want one tier and no flat prices", got.Pricing)
	}
	if got.Pricing.InputPerMillionTokens != nil || got.Pricing.OutputPerMillionTokens != nil {
		t.Errorf("flat prices appeared from nowhere: %+v", got.Pricing)
	}
	tier := got.Pricing.Tiers[0]
	if tier.ThresholdTokens != 200_000 || tier.GetInputPerMillionTokens() != 6.0 || tier.GetCacheWritePerMillionTokens() != 7.5 || tier.OutputPerMillionTokens != nil {
		t.Errorf("tier = %+v", tier)
	}

	unreadable := storeUserModelToProto(store.UserModel{ModelID: "m", PricingTiers: []byte(`{"not":"a list"}`)}, "")
	if unreadable.Pricing != nil {
		t.Errorf("unreadable tiers should read as no pricing, got %+v", unreadable.Pricing)
	}
}

func TestPricingTiersToJSON_EmptyIsNull(t *testing.T) {
	t.Parallel()
	if got := pricingTiersToJSON(nil); got != nil {
		t.Errorf("got %s, want nil so the column stays NULL", got)
	}
	if got := pricingTiersFromJSON(nil); got != nil {
		t.Errorf("got %+v, want nil", got)
	}
}

func TestStoreUserModelToProto_Constraints(t *testing.T) {
	t.Parallel()
	locked := storeUserModelToProto(store.UserModel{ModelID: "gpt-5-mini"}, "openai-compatible").Constraints
	if locked == nil || locked.Temperature == nil || locked.Temperature.GetLockedAt() != 1.0 || locked.Temperature.Min != nil {
		t.Errorf("gpt-5 family should lock temperature at 1.0, got %+v", locked)
	}
	ranged := storeUserModelToProto(store.UserModel{ModelID: "gemini-3.1-pro-preview"}, "google").Constraints
	if ranged == nil || ranged.Temperature.GetMax() != 1.5 || ranged.Temperature.Min == nil || ranged.Temperature.GetMin() != 0 || ranged.Temperature.LockedAt != nil {
		t.Errorf("gemini-3.1-pro-preview should cap temperature at 1.5, got %+v", ranged)
	}
	if c := storeUserModelToProto(store.UserModel{ModelID: "gpt-5-mini"}, "").Constraints; c != nil {
		t.Errorf("an unknown provider type must not guess constraints, got %+v", c)
	}
	if c := storeUserModelToProto(store.UserModel{ModelID: "llama-3"}, "openai-compatible").Constraints; c != nil {
		t.Errorf("a model with no known constraints should carry none, got %+v", c)
	}
}

func TestConstraintsToProto_UnsupportedIsCopied(t *testing.T) {
	t.Parallel()
	src := modelmeta.Constraints{Unsupported: []string{"top_k", "stop_sequences"}}
	got := constraintsToProto(src)
	if got == nil || got.Temperature != nil || !reflect.DeepEqual(got.Unsupported, []string{"top_k", "stop_sequences"}) {
		t.Fatalf("got %+v", got)
	}
	src.Unsupported[0] = "mutated"
	if got.Unsupported[0] != "top_k" {
		t.Error("the proto shares its slice with the package-level constraints table")
	}
	if rangeToProto(nil) != nil {
		t.Error("a nil range should stay nil")
	}
}

func TestCallSettingsToProto(t *testing.T) {
	t.Parallel()
	if got := callSettingsToProto(providers.CallSettings{}); got != nil {
		t.Errorf("empty settings should be nil, got %+v", got)
	}
	unsetThinking := providers.CallSettings{Thinking: &providers.ThinkingSettings{}}
	if got := callSettingsToProto(unsetThinking); got != nil {
		t.Errorf("thinking with no effort is not a setting, got %+v", got)
	}

	stops := []string{"END", "STOP"}
	full := providers.CallSettings{
		Temperature:     ptr(0.4),
		TopP:            ptr(0.9),
		TopK:            ptr(40),
		MaxOutputTokens: ptr(2048),
		StopSequences:   stops,
		Thinking:        &providers.ThinkingSettings{Effort: providers.ThinkingEffortLow},
	}
	got := callSettingsToProto(full)
	want := &psmithv1.CallSettings{
		Temperature:     ptr(0.4),
		TopP:            ptr(0.9),
		TopK:            ptr(int32(40)),
		MaxOutputTokens: ptr(int32(2048)),
		StopSequences:   []string{"END", "STOP"},
		Thinking:        &psmithv1.ThinkingSettings{Effort: psmithv1.ThinkingEffort_THINKING_EFFORT_LOW},
	}
	if !proto.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	stops[0] = "mutated"
	if got.StopSequences[0] != "END" {
		t.Error("the proto shares its stop sequences with the driver's settings")
	}
}

func TestEncodeCallSettings_RoundTripsAndSkipsEmpty(t *testing.T) {
	t.Parallel()
	blob, err := encodeCallSettings(providers.CallSettings{})
	if err != nil || blob != nil {
		t.Errorf("empty settings should encode to nothing, got %s, %v", blob, err)
	}
	blob, err = encodeCallSettings(providers.CallSettings{TopK: ptr(12), StopSequences: []string{"x"}})
	if err != nil {
		t.Fatalf("encodeCallSettings: %v", err)
	}
	back := callSettingsFromJSON(blob)
	if back.GetTopK() != 12 || !reflect.DeepEqual(back.GetStopSequences(), []string{"x"}) || back.Temperature != nil {
		t.Errorf("round trip = %v", back)
	}
	if callSettingsFromJSON(nil) != nil {
		t.Error("no blob should decode to no settings")
	}
	if !isCallSettingsEmpty(nil) || !isCallSettingsEmpty(&psmithv1.CallSettings{}) {
		t.Error("nil and zero settings are both empty")
	}
	if isCallSettingsEmpty(&psmithv1.CallSettings{Anthropic: &psmithv1.AnthropicExtras{}}) {
		t.Error("a provider-extras block counts as content")
	}
}

func TestMetadataSourceEnums(t *testing.T) {
	t.Parallel()
	stored := map[string]psmithv1.MetadataSource{
		"catalog":  psmithv1.MetadataSource_METADATA_SOURCE_CATALOG,
		"driver":   psmithv1.MetadataSource_METADATA_SOURCE_DRIVER,
		"manual":   psmithv1.MetadataSource_METADATA_SOURCE_MANUAL,
		"":         psmithv1.MetadataSource_METADATA_SOURCE_UNSPECIFIED,
		"imported": psmithv1.MetadataSource_METADATA_SOURCE_UNSPECIFIED,
	}
	for in, want := range stored {
		if got := stringToMetadataSourceEnum(in); got != want {
			t.Errorf("stringToMetadataSourceEnum(%q) = %v, want %v", in, got, want)
		}
	}
	// A discovered model always came from somewhere, so an unlabelled one
	// is the driver's.
	discovered := map[modelmeta.Source]psmithv1.MetadataSource{
		modelmeta.SourceCatalog: psmithv1.MetadataSource_METADATA_SOURCE_CATALOG,
		modelmeta.SourceDriver:  psmithv1.MetadataSource_METADATA_SOURCE_DRIVER,
		modelmeta.SourceManual:  psmithv1.MetadataSource_METADATA_SOURCE_MANUAL,
		"":                      psmithv1.MetadataSource_METADATA_SOURCE_DRIVER,
	}
	for in, want := range discovered {
		if got := sourceToEnum(in); got != want {
			t.Errorf("sourceToEnum(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestPricingToProto_ZeroMeansUnknown(t *testing.T) {
	t.Parallel()
	if got := pricingToProto(0, 0, 0, 0); got != nil {
		t.Errorf("all-zero pricing should be absent, got %+v", got)
	}
	got := pricingToProto(0, 0, 0.3, 3.75)
	if got == nil || got.InputPerMillionTokens != nil || got.OutputPerMillionTokens != nil ||
		got.GetCacheReadPerMillionTokens() != 0.3 || got.GetCacheWritePerMillionTokens() != 3.75 {
		t.Errorf("got %+v, want only the cache prices", got)
	}
}

func TestCatalogModelToDiscovered(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2025, 3, 31, 0, 0, 0, 0, time.UTC)
	got := catalogModelToDiscovered(&modelmeta.Model{
		ID:              "m1",
		DisplayName:     "Model One",
		ContextWindow:   128_000,
		MaxOutputTokens: 16_384,
		KnowledgeCutoff: &cutoff,
		Modalities:      []string{"text", "image"},
		Capabilities:    modelmeta.Capabilities{Vision: true, GeneratesImages: true},
		Pricing:         &modelmeta.Pricing{InputPerMillion: 2, CacheReadPerMillion: 0.2},
	}, true)
	if got.ModelId != "m1" || got.DisplayName != "Model One" || !got.AlreadyEnabled ||
		got.MetadataSource != psmithv1.MetadataSource_METADATA_SOURCE_CATALOG {
		t.Errorf("identity fields = %+v", got)
	}
	if got.GetContextWindow() != 128_000 || got.GetMaxOutputTokens() != 16_384 || got.GetKnowledgeCutoff() != "2025-03-31" {
		t.Errorf("limits = %d / %d, cutoff = %q", got.GetContextWindow(), got.GetMaxOutputTokens(), got.GetKnowledgeCutoff())
	}
	if !got.Capabilities.Vision || !got.Capabilities.GeneratesImages || got.Capabilities.ToolUse {
		t.Errorf("capabilities = %+v", got.Capabilities)
	}
	if got.Pricing.GetInputPerMillionTokens() != 2 || got.Pricing.GetCacheReadPerMillionTokens() != 0.2 || got.Pricing.OutputPerMillionTokens != nil {
		t.Errorf("pricing = %+v", got.Pricing)
	}

	bare := catalogModelToDiscovered(&modelmeta.Model{ID: "m2"}, false)
	if bare.ContextWindow != nil || bare.MaxOutputTokens != nil || bare.KnowledgeCutoff != nil || bare.Pricing != nil || bare.AlreadyEnabled {
		t.Errorf("unknown metadata should stay unset, got %+v", bare)
	}
}

func TestDateFromString(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"2024-10-15": "2024-10-15",
		"2024-10":    "2024-10-01",
		"2024":       "2024-01-01",
	}
	for in, want := range cases {
		got := dateFromString(in)
		if !got.Valid || got.Time.Format("2006-01-02") != want {
			t.Errorf("dateFromString(%q) = %+v, want %s", in, got, want)
		}
	}
	for _, in := range []string{"", "October 2024", "2024-13-01", "10/15/2024"} {
		if got := dateFromString(in); got.Valid {
			t.Errorf("dateFromString(%q) = %+v, want NULL", in, got)
		}
	}
	if dateOrNullPtr(nil).Valid {
		t.Error("no cutoff should be NULL")
	}
}

func TestZeroValuesBecomeNil(t *testing.T) {
	t.Parallel()
	if strPtr("") != nil || floatPtrOrNil(0) != nil || intPtrOrNil(0) != nil {
		t.Error("zero values should map to nil")
	}
	if got := strPtr("x"); got == nil || *got != "x" {
		t.Errorf("strPtr = %v", got)
	}
	if got := floatPtrOrNil(1.5); got == nil || *got != 1.5 {
		t.Errorf("floatPtrOrNil = %v", got)
	}
	if got := intPtrOrNil(7); got == nil || *got != 7 {
		t.Errorf("intPtrOrNil = %v", got)
	}
}

func TestCostNumericToFloat(t *testing.T) {
	t.Parallel()
	if got := costNumericToFloat(makeNumeric(t, 12.5)); got != 12.5 {
		t.Errorf("got %v want 12.5", got)
	}
	if got := costNumericToFloat(pgtype.Numeric{}); got != 0 {
		t.Errorf("NULL should read as 0, got %v", got)
	}
	// Too large for a float64: reported as nothing rather than as +Inf.
	huge := pgtype.Numeric{Int: big.NewInt(1), Exp: 100_000, Valid: true}
	if got := costNumericToFloat(huge); got != 0 {
		t.Errorf("an unrepresentable total should read as 0, got %v", got)
	}
}

func TestProbeOutcomeToProto(t *testing.T) {
	t.Parallel()
	cases := map[probeOutcome]psmithv1.ProbeOutcome{
		outcomeInconclusive: psmithv1.ProbeOutcome_PROBE_OUTCOME_INCONCLUSIVE,
		outcomeSupported:    psmithv1.ProbeOutcome_PROBE_OUTCOME_SUPPORTED,
		outcomeUnsupported:  psmithv1.ProbeOutcome_PROBE_OUTCOME_UNSUPPORTED,
		outcomeSkipped:      psmithv1.ProbeOutcome_PROBE_OUTCOME_SKIPPED,
		probeOutcome(99):    psmithv1.ProbeOutcome_PROBE_OUTCOME_INCONCLUSIVE,
	}
	for in, want := range cases {
		if got := probeOutcomeToProto(in); got != want {
			t.Errorf("probeOutcomeToProto(%d) = %v, want %v", in, got, want)
		}
	}
}

func TestChunkErrorText(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`{"message":"overloaded","error":"ignored"}`: "overloaded",
		`{"error":"bad gateway"}`:                    "bad gateway",
		`{"code":502}`:                               `{"code":502}`,
		`plain text`:                                 "plain text",
	}
	for payload, want := range cases {
		got := chunkErrorText(providers.Chunk{Type: providers.ChunkError, Payload: []byte(payload)})
		if got != want {
			t.Errorf("chunkErrorText(%s) = %q, want %q", payload, got, want)
		}
	}
}

// A stream that dies partway says nothing about the capability, with one
// exception: a vision refusal can arrive mid-stream and still names images.
func TestJudge_StreamErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		probe      string
		o          observed
		want       probeOutcome
		wantDetail string
	}{
		{"streaming", observed{streamErr: "upstream reset"}, outcomeInconclusive, "upstream reset"},
		{"streaming", observed{chunkCount: 1}, outcomeInconclusive, "stream produced no text"},
		{"tool_use", observed{streamErr: "upstream reset"}, outcomeInconclusive, "upstream reset"},
		{"tool_use", observed{streamErr: "upstream reset", toolUse: true}, outcomeSupported, "emitted a tool call"},
		{"vision", observed{streamErr: "this model cannot read image input"}, outcomeUnsupported, "this model cannot read image input"},
		{"vision", observed{streamErr: "upstream reset"}, outcomeInconclusive, "upstream reset"},
		{"vision", observed{chunkCount: 1}, outcomeInconclusive, "no reply to an image attachment"},
		{"thinking", observed{streamErr: "upstream reset"}, outcomeInconclusive, "upstream reset"},
		{"thinking", observed{streamErr: "upstream reset", thinking: true}, outcomeSupported, "emitted reasoning"},
	}
	for _, c := range cases {
		got, detail := judgeFor(t, c.probe, c.o)
		if got != c.want || detail != c.wantDetail {
			t.Errorf("%s %+v: got (%v, %q), want (%v, %q)", c.probe, c.o, got, detail, c.want, c.wantDetail)
		}
	}
}

func TestRunProbe_RecordsWhatTheStreamCarried(t *testing.T) {
	t.Parallel()
	d := &fakeStatelessDriver{chunks: []providers.Chunk{
		textChunkP("par"),
		textChunkP("tial"),
		{Type: providers.ChunkThinkingSignature, Payload: []byte(`{}`)},
		{Type: providers.ChunkToolUseDelta, Payload: []byte(`{}`)},
		{Type: providers.ChunkError, Payload: []byte(`{"message":"overloaded\nretry later"}`)},
	}}
	o := runProbe(context.Background(), d, providers.SendRequest{ModelID: "m"})
	if o.sendErr != nil || o.chunkCount != 5 || o.textChunks != 2 || o.text != "partial" {
		t.Errorf("observed = %+v", o)
	}
	if !o.thinking || !o.toolUse {
		t.Errorf("thinking = %v, toolUse = %v, want both seen", o.thinking, o.toolUse)
	}
	if o.streamErr != "overloaded" {
		t.Errorf("streamErr = %q, want the first line of the upstream message", o.streamErr)
	}

	refused := runProbe(context.Background(), &fakeStatelessDriver{sendErr: errStr("401 unauthorized")}, providers.SendRequest{})
	if refused.sendErr == nil || refused.chunkCount != 0 {
		t.Errorf("a refused send should carry the error and no chunks, got %+v", refused)
	}
}
