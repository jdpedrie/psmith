package costforecast

import (
	"testing"
	"time"
)

// The cases and strings below are PsmithKit's (CostForecastTests.swift,
// "label decision" and "wording"): the web client and the apps must
// decide and say the same thing.

// warnable is the Swift tests' fixture: warm $0.08, cold $0.94,
// threshold $0.50, cache alive for another 240 seconds.
func warnable(threshold float64, expiresIn *time.Duration, reason ColdReason) Forecast {
	fc := Forecast{
		Available:   true,
		Threshold:   Threshold{USD: threshold, Source: SourceGlobalFixed},
		WarmCostUSD: 0.08,
		ColdCostUSD: 0.94,
		ColdReason:  reason,
	}
	if expiresIn != nil {
		at := t0.Add(*expiresIn)
		fc.CacheExpiresAt = &at
	}
	return fc
}

func dur(d time.Duration) *time.Duration { return &d }

func TestWarningAt(t *testing.T) {
	alive := dur(240 * time.Second)
	cases := []struct {
		name   string
		f      Forecast
		at     time.Time
		want   Warning
		wantOK bool
	}{
		{"warm and under", warnable(0.5, alive, ColdReasonExpired), t0, Warning{}, false},
		{"warm just before expiry", warnable(0.5, alive, ColdReasonExpired), t0.Add(239900 * time.Millisecond), Warning{}, false},
		{"cold at the expiry instant", warnable(0.5, alive, ColdReasonExpired), t0.Add(240 * time.Second),
			Warning{AmountUSD: 0.94, Reason: WarningReasonCacheExpired}, true},
		{"cold after expiry", warnable(0.5, alive, ColdReasonExpired), t0.Add(300 * time.Second),
			Warning{AmountUSD: 0.94, Reason: WarningReasonCacheExpired}, true},
		{"no live cache, expired", warnable(0.5, nil, ColdReasonExpired), t0,
			Warning{AmountUSD: 0.94, Reason: WarningReasonCacheExpired}, true},
		{"no live cache, model changed", warnable(0.5, nil, ColdReasonModelChanged), t0,
			Warning{AmountUSD: 0.94, Reason: WarningReasonModelChanged}, true},
		{"no live cache, nothing to blame", warnable(0.5, nil, ColdReasonNone), t0,
			Warning{AmountUSD: 0.94, Reason: WarningReasonNone}, true},
		{"cold equal to the threshold", warnable(0.94, nil, ColdReasonExpired), t0, Warning{}, false},
		{"cold a hair over the threshold", warnable(0.9399, nil, ColdReasonExpired), t0,
			Warning{AmountUSD: 0.94, Reason: WarningReasonCacheExpired}, true},
		{"warm equal to the threshold", warnable(0.08, alive, ColdReasonExpired), t0, Warning{}, false},
		{"warm over carries no reason", warnable(0.0799, alive, ColdReasonExpired), t0,
			Warning{AmountUSD: 0.08, Reason: WarningReasonNone}, true},
		{"warm over, then cold", warnable(0.05, alive, ColdReasonExpired), t0.Add(300 * time.Second),
			Warning{AmountUSD: 0.94, Reason: WarningReasonCacheExpired}, true},
		{"model changed but under", warnable(2, nil, ColdReasonModelChanged), t0, Warning{}, false},
		{"unavailable", Forecast{ColdCostUSD: 5}, t0, Warning{}, false},
	}
	for _, c := range cases {
		got, ok := c.f.WarningAt(c.at)
		if ok != c.wantOK || got != c.want {
			t.Errorf("%s: WarningAt = %+v, %v; want %+v, %v", c.name, got, ok, c.want, c.wantOK)
		}
	}
}

func TestWarmAndCostAt(t *testing.T) {
	fc := warnable(0.5, dur(240*time.Second), ColdReasonExpired)
	if !fc.IsWarm(t0.Add(239999 * time.Millisecond)) {
		t.Error("warm a millisecond before expiry")
	}
	if fc.IsWarm(t0.Add(240 * time.Second)) {
		t.Error("cold at the expiry instant")
	}
	if got := fc.CostAt(t0); got != 0.08 {
		t.Errorf("CostAt warm = %v", got)
	}
	if got := fc.CostAt(t0.Add(240 * time.Second)); got != 0.94 {
		t.Errorf("CostAt cold = %v", got)
	}
	if warnable(0.5, nil, ColdReasonExpired).IsWarm(t0) {
		t.Error("no expiry is never warm")
	}
}

func TestNextChange(t *testing.T) {
	fc := warnable(0.5, dur(240*time.Second), ColdReasonExpired)
	if at, ok := fc.NextChange(t0); !ok || !at.Equal(t0.Add(240*time.Second)) {
		t.Errorf("NextChange(t0) = %v, %v", at, ok)
	}
	for _, after := range []time.Duration{240 * time.Second, 500 * time.Second} {
		if _, ok := fc.NextChange(t0.Add(after)); ok {
			t.Errorf("NextChange(+%s) should be none", after)
		}
	}
	if _, ok := warnable(0.5, nil, ColdReasonExpired).NextChange(t0); ok {
		t.Error("no live cache never changes")
	}
	if _, ok := (Forecast{}).NextChange(t0); ok {
		t.Error("an unavailable forecast never changes")
	}
}

func TestWarningWording(t *testing.T) {
	cases := []struct {
		w                  Warning
		label, short, a11y string
	}{
		{Warning{0.94, WarningReasonCacheExpired}, "Cache expired · about $0.94", "about $0.94", "Cache expired, about $0.94 to send"},
		{Warning{0.94, WarningReasonModelChanged}, "Model changed · about $0.94", "about $0.94", "Model changed, about $0.94 to send"},
		{Warning{0.52, WarningReasonNone}, "About $0.52 to send", "about $0.52", "About $0.52 to send"},
		{Warning{0.004, WarningReasonCacheExpired}, "Cache expired · under $0.01", "under $0.01", "Cache expired, under $0.01 to send"},
		{Warning{0.004, WarningReasonModelChanged}, "Model changed · under $0.01", "under $0.01", "Model changed, under $0.01 to send"},
		{Warning{0.004, WarningReasonNone}, "Under $0.01 to send", "under $0.01", "Under $0.01 to send"},
	}
	for _, c := range cases {
		if got := c.w.Label(); got != c.label {
			t.Errorf("Label(%+v) = %q, want %q", c.w, got, c.label)
		}
		if got := c.w.ShortLabel(); got != c.short {
			t.Errorf("ShortLabel(%+v) = %q, want %q", c.w, got, c.short)
		}
		if got := c.w.AccessibilityLabel(); got != c.a11y {
			t.Errorf("AccessibilityLabel(%+v) = %q, want %q", c.w, got, c.a11y)
		}
	}
}

func TestFormatAmount(t *testing.T) {
	for usd, want := range map[float64]string{
		0.9375: "$0.94",
		0.52:   "$0.52",
		0.5:    "$0.50",
		0.01:   "$0.01",
		12:     "$12.00",
		1234.5: "$1234.50",
		0.0099: "under $0.01",
		0:      "under $0.01",
	} {
		if got := FormatAmount(usd); got != want {
			t.Errorf("FormatAmount(%v) = %q, want %q", usd, got, want)
		}
	}
}
