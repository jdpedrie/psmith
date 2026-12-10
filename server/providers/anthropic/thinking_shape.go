package anthropic

import (
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go"

	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/providers"
)

// Anthropic split its extended-thinking API: older models take
// `thinking: {type: "enabled", budget_tokens: N}`, while newer ones
// (the Fable 5 / Opus 4.8 / Sonnet 4.6 era onward) reject that with a
// 400 — "thinking_type.enabled is not supported for this model. use
// thinking_type.adaptive and output_config.effort to control thinking
// behavior" — and vice versa for older models given the new shape.
//
// The prefix table below picks the first attempt per model. It is an
// optimization, not a source of truth: a wrong guess costs one doomed
// request, because Send retries once with the flipped shape when the
// 400 names a thinking-shape mismatch (and only before any output has
// streamed). New models Anthropic ships after this table was written
// therefore still work without a code change.
var adaptiveThinkingPrefixes = []string{
	"claude-fable-",
	"claude-opus-4-7",
	"claude-opus-4-8",
	"claude-opus-4-9",
	"claude-opus-5",
	"claude-sonnet-4-6",
	"claude-sonnet-4-7",
	"claude-sonnet-5",
	"claude-haiku-5",
}

// requiresAdaptiveThinking reports whether the model is expected to take
// the adaptive thinking shape. Mismatches self-heal via the Send retry.
func requiresAdaptiveThinking(modelID string) bool {
	for _, p := range adaptiveThinkingPrefixes {
		if strings.HasPrefix(modelID, p) {
			return true
		}
	}
	return false
}

// isThinkingShapeError reports whether an API error is the 400 telling
// us we sent the wrong thinking shape for this model — in either
// direction. New models name "thinking_type."; old models rejecting the
// new shape complain about the "adaptive" tag or the unknown
// "output_config" field. Matched loosely: the retry this gates fires at
// most once and only before any output has streamed.
func isThinkingShapeError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "thinking_type.") {
		return true
	}
	if strings.Contains(msg, "output_config") {
		return true
	}
	return strings.Contains(msg, "thinking") && strings.Contains(msg, "adaptive")
}

// temperatureLocked reports whether the constraints table locks this
// model's temperature (the adaptive-thinking generation 400s on any
// value but 1.0). Same single-source-of-truth pattern as the openai
// driver's locksSampling — the table also drives the clients' locked
// slider rendering, so driver and UI can't drift apart.
func temperatureLocked(modelID string) bool {
	c := modelmeta.ConstraintsFor("anthropic", modelID)
	return c.Temperature != nil && c.Temperature.LockedAt != nil
}

// isSamplingConstraintError reports whether an API error is a rejection
// of an explicit sampling parameter (temperature / top_p / top_k) — the
// adaptive-generation models 400 on temperature ≠ 1. Gates a one-shot
// retry with the sampling knobs stripped, for models the constraints
// table doesn't know yet.
func isSamplingConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	names := strings.Contains(msg, "temperature") ||
		strings.Contains(msg, "top_p") ||
		strings.Contains(msg, "top_k")
	if !names {
		return false
	}
	rejection := strings.Contains(msg, "not supported") ||
		strings.Contains(msg, "unsupported") ||
		strings.Contains(msg, "may only be set") ||
		strings.Contains(msg, "must be") ||
		strings.Contains(msg, "invalid")
	return rejection
}

// isThinkingDisplayError reports whether an API error is a rejection of
// the `display` field on the thinking config. Anthropic's own API takes the
// field in both shapes on every model that thinks, so this is for the
// Anthropic-compatible gateways a base_url can point at, which may validate
// against an older schema. Send checks it before isThinkingShapeError: a
// complaint about "thinking.adaptive.display" also reads as a shape error,
// and flipping the shape would not fix it.
func isThinkingDisplayError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "display") {
		return false
	}
	for _, rejection := range []string{"not permitted", "not supported", "unsupported", "unknown", "unexpected", "unrecognized", "invalid", "not allowed"} {
		if strings.Contains(msg, rejection) {
			return true
		}
	}
	return false
}

// thinkingRequestConfig applies the chosen thinking shape to the outgoing
// request. Both shapes are typed since sdk v1.56. The adaptive shape takes
// the effort level verbatim: the API's vocabulary (low through xhigh) is
// ours. The legacy shape wants a token budget, derived from the level, and
// the API charges that budget against max_tokens, so it goes on top of the
// caller's output allowance rather than being carved out of it: a user who
// asked for 4096 tokens of answer at high effort still gets 4096 tokens of
// answer. Nobody sizes max_tokens for the budget by hand any more, because
// the budget is no longer something a user can see.
//
// summarize asks for `display: "summarized"`. Opus 4.7 and everything
// after it default to "omitted": thinking blocks arrive with empty text,
// and a user who turned thinking on sees nothing. Older models default to
// "summarized" and accept the field, so asking everywhere is safe.
//
// modelMax is the model's output ceiling, 0 when unknown. The API refuses a
// max_tokens above it, so when the allowance plus the budget would pass it
// the request asks for the ceiling and the budget comes out of the allowance.
func thinkingRequestConfig(params *sdk.MessageNewParams, adaptive bool, effort providers.ThinkingEffort, summarize bool, modelMax int) {
	if adaptive {
		cfg := &sdk.ThinkingConfigAdaptiveParam{}
		if summarize {
			cfg.Display = sdk.ThinkingConfigAdaptiveDisplaySummarized
		}
		params.Thinking = sdk.ThinkingConfigParamUnion{OfAdaptive: cfg}
		params.OutputConfig = sdk.OutputConfigParam{Effort: sdk.OutputConfigEffort(effort)}
		return
	}
	budget := providers.BudgetTokensForEffort(effort)
	params.Thinking = sdk.ThinkingConfigParamOfEnabled(int64(budget))
	if summarize {
		params.Thinking.OfEnabled.Display = sdk.ThinkingConfigEnabledDisplaySummarized
	}
	params.MaxTokens += int64(budget)
	if ceiling := int64(modelMax); ceiling > int64(budget) && params.MaxTokens > ceiling {
		params.MaxTokens = ceiling
	}
}
