// Package costforecast predicts what the next message's input will cost
// and resolves the threshold past which clients warn about it.
//
// Everything here is a pure function of its arguments. The conversations
// service gathers the inputs (stored usage, prices, preferences, call
// settings) and hands them over; nothing in this package reads a
// database or a clock.
package costforecast

import (
	"time"

	"github.com/jdpedrie/psmith/server/modelmeta"
)

// Defaults for a user who never changed the cost warning. Kept in step
// with the column defaults in migration 00059.
const (
	DefaultSharePercent = 10.0
	DefaultFixedUSD     = 0.50
	MaxSharePercent     = 1000.0
)

// CharsPerToken converts message text nobody has tokenized yet into a
// token estimate. Used only for messages newer than the last reply,
// which no provider has counted.
const CharsPerToken = 4

// Mode is how the global threshold is derived.
type Mode int

const (
	ModeShare Mode = iota
	ModeFixed
)

// ThresholdSettings is everything the threshold resolves from.
type ThresholdSettings struct {
	Mode         Mode
	SharePercent float64
	FixedUSD     float64
	// ModelOverrideUSD is the per-model override. Nil means the global
	// setting applies.
	ModelOverrideUSD *float64
}

// DefaultThresholdSettings is what a user with no stored preferences gets.
func DefaultThresholdSettings() ThresholdSettings {
	return ThresholdSettings{Mode: ModeShare, SharePercent: DefaultSharePercent, FixedUSD: DefaultFixedUSD}
}

// Source says which setting produced a threshold.
type Source int

const (
	SourceNone Source = iota
	SourceModel
	SourceGlobalFixed
	SourceGlobalShare
)

// Threshold is a resolved warning threshold.
type Threshold struct {
	USD    float64
	Source Source
	// SharePercent is set when Source is SourceGlobalShare.
	SharePercent float64
}

// ResolveThreshold picks the threshold for one model: the model's own
// override, else the fixed amount, else a share of the model's flat
// input price per million tokens read as dollars (10% of $5/M is
// $0.50). The share uses the flat price even when a pricing tier
// applies to the request, so the threshold does not move as a
// conversation grows.
//
// ok is false when SHARE mode has no input price to take a share of.
func ResolveThreshold(s ThresholdSettings, flatInputPerMillion *float64) (t Threshold, ok bool) {
	if s.ModelOverrideUSD != nil && *s.ModelOverrideUSD > 0 {
		return Threshold{USD: *s.ModelOverrideUSD, Source: SourceModel}, true
	}
	if s.Mode == ModeFixed {
		if s.FixedUSD <= 0 {
			return Threshold{}, false
		}
		return Threshold{USD: s.FixedUSD, Source: SourceGlobalFixed}, true
	}
	if flatInputPerMillion == nil || *flatInputPerMillion <= 0 || s.SharePercent <= 0 {
		return Threshold{}, false
	}
	return Threshold{
		USD:          s.SharePercent / 100 * *flatInputPerMillion,
		Source:       SourceGlobalShare,
		SharePercent: s.SharePercent,
	}, true
}

// Pricing is a model's input-side rate card, USD per million tokens.
type Pricing struct {
	InputPerMillion      *float64
	CacheReadPerMillion  *float64
	CacheWritePerMillion *float64
	Tiers                []modelmeta.PricingTier
}

// at returns the rate card that applies to a request of promptTokens.
// The whole request prices at the winning tier; a tier's unset
// subfields inherit the flat price.
func (p Pricing) at(promptTokens int) Pricing {
	tier := modelmeta.EffectiveTier(p.Tiers, promptTokens)
	if tier == nil {
		return p
	}
	out := p
	if tier.InputPerMillion != nil {
		out.InputPerMillion = tier.InputPerMillion
	}
	if tier.CacheReadPerMillion != nil {
		out.CacheReadPerMillion = tier.CacheReadPerMillion
	}
	if tier.CacheWritePerMillion != nil {
		out.CacheWritePerMillion = tier.CacheWritePerMillion
	}
	return out
}

// LastReply is the usage of the most recent reply on the current
// branch. Its prompt is what a live provider cache holds.
type LastReply struct {
	// InputTokens excludes cached tokens, as providers.Usage does.
	InputTokens      int
	CacheReadTokens  int
	CacheWriteTokens int
	OutputTokens     int
	// RequestedAt is when the request that produced the reply was
	// sent. Cache lifetimes run from the request, not the response.
	RequestedAt time.Time
	// SameModel is false when the model about to be sent to is not the
	// one that produced this reply.
	SameModel bool
}

// PromptTokens is everything the last request carried.
func (l LastReply) PromptTokens() int {
	return l.InputTokens + l.CacheReadTokens + l.CacheWriteTokens
}

// ColdReason says why the cold cost applies, or will.
type ColdReason int

const (
	// ColdReasonNone: there is no cache to lose. Nothing caches,
	// caching is off, or the history changed since the last reply.
	ColdReasonNone ColdReason = iota
	// ColdReasonExpired: the cache lifetime ran out, or will.
	ColdReasonExpired
	// ColdReasonModelChanged: the model differs from the last reply's.
	ColdReasonModelChanged
)

// Input is one forecast's worth of facts.
type Input struct {
	Now       time.Time
	Pricing   Pricing
	Threshold ThresholdSettings
	// Last is nil when no reply with usage sits on the current branch.
	Last *LastReply
	// NewerTokens estimates what follows the last reply on the branch,
	// or the whole context when Last is nil.
	NewerTokens int
	// HistoryChanged is true when a message was edited or deleted
	// after the last reply, so the cached prefix no longer matches.
	HistoryChanged bool
	Cache          CachePolicy
}

// Forecast is the prediction. The zero value is "not available".
type Forecast struct {
	Available bool
	Threshold Threshold

	// WarmCostUSD applies while the cache lives, ColdCostUSD after.
	// They are equal when there is no live cache.
	WarmCostUSD float64
	ColdCostUSD float64
	// CacheExpiresAt is nil when there is no live cache at Input.Now.
	CacheExpiresAt *time.Time
	ColdReason     ColdReason

	// InputTokens is the whole predicted prompt. CachedTokens is the
	// part a live cache serves; 0 without one.
	InputTokens  int
	CachedTokens int
	// Applied rates, USD per million tokens, after tier selection.
	// CacheReadPerMillion is nil when the model has no cache-read
	// price. CacheWritePerMillion is nil when uncached tokens price at
	// the input rate.
	InputPerMillion      float64
	CacheReadPerMillion  *float64
	CacheWritePerMillion *float64
	// CacheMarkerOnly and CacheFreeTailTokens carry the cache policy's
	// fields of the same names, for the expiring-block strip rule.
	CacheMarkerOnly     bool
	CacheFreeTailTokens int
}

// Compute predicts the next request's input cost.
//
// The next prompt is the last request's prompt, plus the reply it
// produced, plus anything newer. With a live cache the last prompt
// prices at the cache-read rate and the rest at the uncached rate.
// Without one, everything prices at the uncached rate. The uncached
// rate is the cache-write rate where the provider bills writes and
// caching is on, else the input rate.
func Compute(in Input) Forecast {
	total := in.NewerTokens
	lastPrompt := 0
	if in.Last != nil {
		lastPrompt = in.Last.PromptTokens()
		total += lastPrompt + in.Last.OutputTokens
	}
	if total <= 0 {
		return Forecast{}
	}
	rates := in.Pricing.at(total)
	if rates.InputPerMillion == nil {
		return Forecast{}
	}
	threshold, ok := ResolveThreshold(in.Threshold, in.Pricing.InputPerMillion)
	if !ok {
		return Forecast{}
	}

	out := Forecast{
		Available:       true,
		Threshold:       threshold,
		InputTokens:     total,
		InputPerMillion: *rates.InputPerMillion,

		CacheMarkerOnly:     in.Cache.MarkerOnly,
		CacheFreeTailTokens: in.Cache.FreeTailTokens,
	}

	uncached := *rates.InputPerMillion
	if w := in.Cache.writeRate(rates); w != nil {
		uncached = *w
		out.CacheWritePerMillion = w
	}
	read := *rates.InputPerMillion
	if rates.CacheReadPerMillion != nil {
		read = *rates.CacheReadPerMillion
		out.CacheReadPerMillion = rates.CacheReadPerMillion
	}

	out.ColdCostUSD = usd(total, uncached)
	out.WarmCostUSD = out.ColdCostUSD

	switch {
	case in.Last == nil:
	case !in.Last.SameModel:
		out.ColdReason = ColdReasonModelChanged
	case !in.Cache.Caches() || in.HistoryChanged:
	default:
		out.ColdReason = ColdReasonExpired
		expires := in.Cache.expiry(in.Last.RequestedAt)
		if expires.After(in.Now) {
			out.CacheExpiresAt = &expires
			out.CachedTokens = lastPrompt
			out.WarmCostUSD = usd(lastPrompt, read) + usd(total-lastPrompt, uncached)
		}
	}
	return out
}

func usd(tokens int, perMillion float64) float64 {
	return float64(tokens) * perMillion / 1_000_000
}
