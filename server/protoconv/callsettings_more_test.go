package protoconv

import (
	"testing"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providers"
)

func TestCallSettings_OpenAIResponseFormatIsCarried(t *testing.T) {
	t.Parallel()
	strict := true
	out := CallSettings(&psmithv1.CallSettings{
		Openai: &psmithv1.OpenAIExtras{
			ResponseFormat: &psmithv1.ResponseFormat{Kind: &psmithv1.ResponseFormat_JsonSchema{
				JsonSchema: &psmithv1.JsonSchema{Name: "answer", Strict: &strict, Schema: []byte(`{"type":"object"}`)},
			}},
		},
	})
	if out.OpenAI == nil || out.OpenAI.ResponseFormat == nil || out.OpenAI.ResponseFormat.JSONSchema == nil {
		t.Fatalf("response format dropped: %+v", out.OpenAI)
	}
	js := out.OpenAI.ResponseFormat.JSONSchema
	if js.Name != "answer" || js.Strict == nil || !*js.Strict || string(js.Schema) != `{"type":"object"}` {
		t.Errorf("json schema = %+v", js)
	}

	none := CallSettings(&psmithv1.CallSettings{Openai: &psmithv1.OpenAIExtras{}})
	if none.OpenAI == nil || none.OpenAI.ResponseFormat != nil {
		t.Errorf("response format invented from nothing: %+v", none.OpenAI)
	}
}

// Every effort a driver can report has a wire value, and converting it back
// gives the same effort. Unset and unknown efforts go out as UNSPECIFIED.
func TestThinkingEffortProto_InverseOfThinkingEffort(t *testing.T) {
	t.Parallel()
	for _, e := range []providers.ThinkingEffort{
		providers.ThinkingEffortOff, providers.ThinkingEffortLow, providers.ThinkingEffortMedium,
		providers.ThinkingEffortHigh, providers.ThinkingEffortXHigh,
	} {
		wire := ThinkingEffortProto(e)
		if wire == psmithv1.ThinkingEffort_THINKING_EFFORT_UNSPECIFIED {
			t.Errorf("%q has no wire value", e)
		}
		if back := ThinkingEffort(wire); back != e {
			t.Errorf("%q -> %v -> %q", e, wire, back)
		}
	}
	for _, e := range []providers.ThinkingEffort{providers.ThinkingEffortUnset, "ludicrous"} {
		if got := ThinkingEffortProto(e); got != psmithv1.ThinkingEffort_THINKING_EFFORT_UNSPECIFIED {
			t.Errorf("ThinkingEffortProto(%q) = %v, want UNSPECIFIED", e, got)
		}
	}
	if got := ThinkingEffort(psmithv1.ThinkingEffort(999)); got != providers.ThinkingEffortUnset {
		t.Errorf("unknown wire effort -> %q, want unset", got)
	}
}
