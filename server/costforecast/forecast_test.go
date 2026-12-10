package costforecast

import (
	"math"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/modelmeta"
)

func f(v float64) *float64 { return &v }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

var t0 = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// $5 input, $0.50 read, $6.25 write.
var opusish = Pricing{InputPerMillion: f(5), CacheReadPerMillion: f(0.5), CacheWritePerMillion: f(6.25)}

func TestResolveThreshold(t *testing.T) {
	cases := []struct {
		name   string
		s      ThresholdSettings
		input  *float64
		want   Threshold
		wantOK bool
	}{
		{"share of $5", ThresholdSettings{Mode: ModeShare, SharePercent: 10, FixedUSD: 0.5}, f(5),
			Threshold{USD: 0.5, Source: SourceGlobalShare, SharePercent: 10}, true},
		{"share of $1", ThresholdSettings{Mode: ModeShare, SharePercent: 10, FixedUSD: 0.5}, f(1),
			Threshold{USD: 0.1, Source: SourceGlobalShare, SharePercent: 10}, true},
		{"fractional share", ThresholdSettings{Mode: ModeShare, SharePercent: 2.5}, f(4),
			Threshold{USD: 0.1, Source: SourceGlobalShare, SharePercent: 2.5}, true},
		{"fixed ignores price", ThresholdSettings{Mode: ModeFixed, SharePercent: 10, FixedUSD: 0.75}, f(5),
			Threshold{USD: 0.75, Source: SourceGlobalFixed}, true},
		{"fixed without price", ThresholdSettings{Mode: ModeFixed, FixedUSD: 0.75}, nil,
			Threshold{USD: 0.75, Source: SourceGlobalFixed}, true},
		{"model override beats share", ThresholdSettings{Mode: ModeShare, SharePercent: 10, ModelOverrideUSD: f(2)}, f(5),
			Threshold{USD: 2, Source: SourceModel}, true},
		{"model override beats fixed", ThresholdSettings{Mode: ModeFixed, FixedUSD: 0.75, ModelOverrideUSD: f(2)}, f(5),
			Threshold{USD: 2, Source: SourceModel}, true},
		{"model override without price", ThresholdSettings{Mode: ModeShare, SharePercent: 10, ModelOverrideUSD: f(2)}, nil,
			Threshold{USD: 2, Source: SourceModel}, true},
		{"share without price", ThresholdSettings{Mode: ModeShare, SharePercent: 10}, nil, Threshold{}, false},
		{"share of free model", ThresholdSettings{Mode: ModeShare, SharePercent: 10}, f(0), Threshold{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ResolveThreshold(c.s, c.input)
			if ok != c.wantOK || got.Source != c.want.Source || !near(got.USD, c.want.USD) || !near(got.SharePercent, c.want.SharePercent) {
				t.Errorf("got %+v ok=%v, want %+v ok=%v", got, ok, c.want, c.wantOK)
			}
		})
	}
}

func TestDefaultThresholdSettings(t *testing.T) {
	got, ok := ResolveThreshold(DefaultThresholdSettings(), f(5))
	if !ok || got.Source != SourceGlobalShare || !near(got.USD, 0.5) {
		t.Errorf("default on a $5/M model = %+v ok=%v, want $0.50 share", got, ok)
	}
}

func TestCompute(t *testing.T) {
	fiveMin := CachePolicy{Lifetime: 5 * time.Minute}
	share := DefaultThresholdSettings()
	// A reply whose request carried 150,000 tokens and produced 1,000.
	last := func(at time.Time, same bool) *LastReply {
		return &LastReply{InputTokens: 2_000, CacheReadTokens: 140_000, CacheWriteTokens: 8_000, OutputTokens: 1_000, RequestedAt: at, SameModel: same}
	}
	fixedExpiry := t0.Add(20 * time.Minute)

	type want struct {
		available     bool
		warm, cold    float64
		expires       *time.Time
		reason        ColdReason
		input, cached int
		inRate        float64
		read, write   *float64
	}
	cases := []struct {
		name string
		in   Input
		want want
	}{
		{
			name: "150k cold, nothing before it",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, NewerTokens: 150_000, Cache: fiveMin},
			want: want{available: true, warm: 0.9375, cold: 0.9375, input: 150_000, inRate: 5, read: f(0.5), write: f(6.25)},
		},
		{
			name: "warm: last prompt at the read rate, the rest written",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-time.Minute), true), Cache: fiveMin},
			// 150,000 x 0.50 = 0.075, plus 1,000 new x 6.25 = 0.00625.
			// Cold: 151,000 x 6.25.
			want: want{available: true, warm: 0.075 + 0.00625, cold: 0.94375, expires: tp(t0.Add(4 * time.Minute)),
				reason: ColdReasonExpired, input: 151_000, cached: 150_000, inRate: 5, read: f(0.5), write: f(6.25)},
		},
		{
			name: "newer messages price as uncached",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-time.Minute), true), NewerTokens: 3_000, Cache: fiveMin},
			want: want{available: true, warm: 0.075 + 4_000*6.25/1e6, cold: 154_000 * 6.25 / 1e6, expires: tp(t0.Add(4 * time.Minute)),
				reason: ColdReasonExpired, input: 154_000, cached: 150_000, inRate: 5, read: f(0.5), write: f(6.25)},
		},
		{
			name: "expired: cold both ways, no expiry",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-6*time.Minute), true), Cache: fiveMin},
			want: want{available: true, warm: 0.94375, cold: 0.94375, reason: ColdReasonExpired, input: 151_000, inRate: 5, read: f(0.5), write: f(6.25)},
		},
		{
			name: "expiry is exclusive: dead at the instant it lands",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-5*time.Minute), true), Cache: fiveMin},
			want: want{available: true, warm: 0.94375, cold: 0.94375, reason: ColdReasonExpired, input: 151_000, inRate: 5, read: f(0.5), write: f(6.25)},
		},
		{
			name: "model changed: cold, whatever the clock says",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-time.Minute), false), Cache: fiveMin},
			want: want{available: true, warm: 0.94375, cold: 0.94375, reason: ColdReasonModelChanged, input: 151_000, inRate: 5, read: f(0.5), write: f(6.25)},
		},
		{
			name: "history changed: cold with no reason",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-time.Minute), true), HistoryChanged: true, Cache: fiveMin},
			want: want{available: true, warm: 0.94375, cold: 0.94375, reason: ColdReasonNone, input: 151_000, inRate: 5, read: f(0.5), write: f(6.25)},
		},
		{
			name: "cache off: everything at the input rate, no write rate",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-time.Minute), true), Cache: CachePolicy{}},
			want: want{available: true, warm: 0.755, cold: 0.755, reason: ColdReasonNone, input: 151_000, inRate: 5, read: f(0.5)},
		},
		{
			name: "no write price: uncached tokens at the input rate",
			in: Input{Now: t0, Pricing: Pricing{InputPerMillion: f(2), CacheReadPerMillion: f(0.5)}, Threshold: share,
				Last: last(t0.Add(-time.Minute), true), Cache: fiveMin},
			want: want{available: true, warm: 150_000*0.5/1e6 + 1_000*2.0/1e6, cold: 0.302, expires: tp(t0.Add(4 * time.Minute)),
				reason: ColdReasonExpired, input: 151_000, cached: 150_000, inRate: 2, read: f(0.5)},
		},
		{
			name: "no read price: no discount",
			in: Input{Now: t0, Pricing: Pricing{InputPerMillion: f(2)}, Threshold: share,
				Last: last(t0.Add(-time.Minute), true), Cache: fiveMin},
			want: want{available: true, warm: 0.302, cold: 0.302, expires: tp(t0.Add(4 * time.Minute)),
				reason: ColdReasonExpired, input: 151_000, cached: 150_000, inRate: 2},
		},
		{
			name: "one-hour tier: writes at twice the input rate",
			in: Input{Now: t0, Pricing: opusish, Threshold: share, Last: last(t0.Add(-30*time.Minute), true),
				Cache: CachePolicy{Lifetime: time.Hour, WriteInputMultiple: 2, MarkerOnly: true}},
			want: want{available: true, warm: 0.075 + 1_000*10.0/1e6, cold: 1.51, expires: tp(t0.Add(30 * time.Minute)),
				reason: ColdReasonExpired, input: 151_000, cached: 150_000, inRate: 5, read: f(0.5), write: f(10)},
		},
		{
			name: "fixed expiry ignores the last request time",
			in: Input{Now: t0, Pricing: Pricing{InputPerMillion: f(2), CacheReadPerMillion: f(0.5)}, Threshold: share,
				Last: last(t0.Add(-40*time.Minute), true), Cache: CachePolicy{FixedExpiry: &fixedExpiry}},
			want: want{available: true, warm: 150_000*0.5/1e6 + 1_000*2.0/1e6, cold: 0.302, expires: &fixedExpiry,
				reason: ColdReasonExpired, input: 151_000, cached: 150_000, inRate: 2, read: f(0.5)},
		},
		{
			name: "tier: the whole request prices at the tier the total reaches",
			in: Input{Now: t0, Threshold: share, Last: last(t0.Add(-time.Minute), true), NewerTokens: 60_000, Cache: fiveMin,
				Pricing: Pricing{InputPerMillion: f(3), CacheReadPerMillion: f(0.3), CacheWritePerMillion: f(3.75), Tiers: []modelmeta.PricingTier{
					{ThresholdTokens: 200_000, InputPerMillion: f(6), CacheReadPerMillion: f(0.6)},
				}}},
			// 211,000 total crosses 200,000. Read 0.60; the tier sets no
			// write price, so writes stay at the flat 3.75.
			want: want{available: true, warm: 150_000*0.6/1e6 + 61_000*3.75/1e6, cold: 211_000 * 3.75 / 1e6, expires: tp(t0.Add(4 * time.Minute)),
				reason: ColdReasonExpired, input: 211_000, cached: 150_000, inRate: 6, read: f(0.6), write: f(3.75)},
		},
		{
			name: "tier: not reached at exactly the threshold",
			in: Input{Now: t0, Threshold: share, NewerTokens: 200_000, Cache: CachePolicy{},
				Pricing: Pricing{InputPerMillion: f(3), Tiers: []modelmeta.PricingTier{{ThresholdTokens: 200_000, InputPerMillion: f(6)}}}},
			want: want{available: true, warm: 0.6, cold: 0.6, input: 200_000, inRate: 3},
		},
		{
			name: "tier: highest matching threshold wins",
			in: Input{Now: t0, Threshold: share, NewerTokens: 500_001, Cache: CachePolicy{},
				Pricing: Pricing{InputPerMillion: f(3), Tiers: []modelmeta.PricingTier{
					{ThresholdTokens: 500_000, InputPerMillion: f(12)},
					{ThresholdTokens: 200_000, InputPerMillion: f(6)},
				}}},
			want: want{available: true, warm: 500_001 * 12.0 / 1e6, cold: 500_001 * 12.0 / 1e6, input: 500_001, inRate: 12},
		},
		{
			name: "no input price",
			in:   Input{Now: t0, Pricing: Pricing{CacheReadPerMillion: f(0.5)}, Threshold: ThresholdSettings{Mode: ModeFixed, FixedUSD: 1}, NewerTokens: 1_000},
			want: want{},
		},
		{
			name: "nothing to price",
			in:   Input{Now: t0, Pricing: opusish, Threshold: share},
			want: want{},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Compute(c.in)
			if got.Available != c.want.available {
				t.Fatalf("available = %v, want %v", got.Available, c.want.available)
			}
			if !near(got.WarmCostUSD, c.want.warm) {
				t.Errorf("warm = %v, want %v", got.WarmCostUSD, c.want.warm)
			}
			if !near(got.ColdCostUSD, c.want.cold) {
				t.Errorf("cold = %v, want %v", got.ColdCostUSD, c.want.cold)
			}
			if !sameTime(got.CacheExpiresAt, c.want.expires) {
				t.Errorf("expires = %v, want %v", got.CacheExpiresAt, c.want.expires)
			}
			if got.ColdReason != c.want.reason {
				t.Errorf("reason = %v, want %v", got.ColdReason, c.want.reason)
			}
			if got.InputTokens != c.want.input || got.CachedTokens != c.want.cached {
				t.Errorf("tokens = %d input / %d cached, want %d / %d", got.InputTokens, got.CachedTokens, c.want.input, c.want.cached)
			}
			if !near(got.InputPerMillion, c.want.inRate) {
				t.Errorf("input rate = %v, want %v", got.InputPerMillion, c.want.inRate)
			}
			if !sameRate(got.CacheReadPerMillion, c.want.read) {
				t.Errorf("read rate = %v, want %v", deref(got.CacheReadPerMillion), deref(c.want.read))
			}
			if !sameRate(got.CacheWritePerMillion, c.want.write) {
				t.Errorf("write rate = %v, want %v", deref(got.CacheWritePerMillion), deref(c.want.write))
			}
		})
	}
}

// The threshold comes from the flat price even when a tier prices the
// request, so it holds still as a conversation grows.
func TestCompute_ThresholdUsesFlatPrice(t *testing.T) {
	got := Compute(Input{Now: t0, Threshold: DefaultThresholdSettings(), NewerTokens: 300_000,
		Pricing: Pricing{InputPerMillion: f(3), Tiers: []modelmeta.PricingTier{{ThresholdTokens: 200_000, InputPerMillion: f(6)}}}})
	if !got.Available || !near(got.Threshold.USD, 0.3) || got.Threshold.Source != SourceGlobalShare {
		t.Errorf("threshold = %+v, want $0.30 share of the flat $3", got.Threshold)
	}
	if !near(got.InputPerMillion, 6) {
		t.Errorf("input rate = %v, want the tier's 6", got.InputPerMillion)
	}
}

// SHARE mode with no flat input price has no threshold, so no forecast,
// even when a tier would price the request.
func TestCompute_ShareWithoutFlatPriceIsUnavailable(t *testing.T) {
	p := Pricing{Tiers: []modelmeta.PricingTier{{ThresholdTokens: 10, InputPerMillion: f(6)}}}
	if got := Compute(Input{Now: t0, Threshold: DefaultThresholdSettings(), NewerTokens: 1_000, Pricing: p}); got.Available {
		t.Errorf("available with no flat price in share mode: %+v", got)
	}
	override := DefaultThresholdSettings()
	override.ModelOverrideUSD = f(0.25)
	got := Compute(Input{Now: t0, Threshold: override, NewerTokens: 1_000, Pricing: p})
	if !got.Available || got.Threshold.Source != SourceModel || !near(got.Threshold.USD, 0.25) {
		t.Errorf("model override should carry the forecast: %+v", got)
	}
}

func TestPolicyFor(t *testing.T) {
	exp := t0.Add(time.Hour)
	cases := []struct {
		name string
		f    CacheFacts
		want CachePolicy
	}{
		{"anthropic default", CacheFacts{ProviderType: "anthropic"}, CachePolicy{Lifetime: 5 * time.Minute, MarkerOnly: true}},
		{"anthropic one hour", CacheFacts{ProviderType: "anthropic", AnthropicOneHour: true}, CachePolicy{Lifetime: time.Hour, WriteInputMultiple: 2, MarkerOnly: true}},
		{"anthropic off", CacheFacts{ProviderType: "anthropic", AnthropicCacheDisabled: true, AnthropicOneHour: true, LastCacheTokens: 500}, CachePolicy{}},
		{"openai, cacheable prompt", CacheFacts{ProviderType: "openai-compatible", OfficialOpenAI: true, LastPromptTokens: 1024}, CachePolicy{Lifetime: 5 * time.Minute}},
		{"openai, short prompt", CacheFacts{ProviderType: "openai-compatible", OfficialOpenAI: true, LastPromptTokens: 1023}, CachePolicy{}},
		{"compatible endpoint, no cache activity", CacheFacts{ProviderType: "openai-compatible", LastPromptTokens: 50_000}, CachePolicy{}},
		{"compatible endpoint, cache activity", CacheFacts{ProviderType: "openai-compatible", LastPromptTokens: 50_000, LastCacheTokens: 40_000}, CachePolicy{Lifetime: 5 * time.Minute}},
		{"google explicit cache", CacheFacts{ProviderType: "google", ExplicitCacheExpiresAt: &exp, LastCacheTokens: 10}, CachePolicy{FixedExpiry: &exp, MarkerOnly: true}},
		{"google implicit, cache activity", CacheFacts{ProviderType: "google", LastCacheTokens: 10}, CachePolicy{Lifetime: 5 * time.Minute, FreeTailTokens: 2000}},
		{"google, no cache activity", CacheFacts{ProviderType: "google"}, CachePolicy{}},
		{"unknown driver, cache activity", CacheFacts{ProviderType: "codex-app-server", LastCacheTokens: 1}, CachePolicy{Lifetime: 5 * time.Minute}},
		{"unknown driver, none", CacheFacts{ProviderType: "codex-app-server"}, CachePolicy{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := PolicyFor(c.f)
			if got.Lifetime != c.want.Lifetime || got.WriteInputMultiple != c.want.WriteInputMultiple ||
				got.MarkerOnly != c.want.MarkerOnly || got.FreeTailTokens != c.want.FreeTailTokens || !sameTime(got.FixedExpiry, c.want.FixedExpiry) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
			if got.Caches() != (c.want.Lifetime > 0 || c.want.FixedExpiry != nil) {
				t.Errorf("Caches() = %v for %+v", got.Caches(), got)
			}
		})
	}
}

func tp(t time.Time) *time.Time { return &t }

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func sameRate(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return near(*a, *b)
}

func deref(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}
