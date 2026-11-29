package costforecast

import (
	"strings"
	"testing"
	"time"
)

// The cases and strings are PsmithKit's (CostForecastArithmeticTests.swift).

// summed is the Swift tests' fixture: 150,000 input tokens at $5, $0.50
// read and $6.25 write, against a $0.50 level, cold unless expiresIn is set.
func summed(expiresIn *time.Duration, input, cached int, read, write *float64) Forecast {
	fc := Forecast{
		Available: true, Threshold: Threshold{USD: 0.5, Source: SourceGlobalShare, SharePercent: 10},
		WarmCostUSD: 0.08, ColdCostUSD: 0.94, ColdReason: ColdReasonExpired,
		InputTokens: input, CachedTokens: cached,
		InputPerMillion: 5, CacheReadPerMillion: read, CacheWritePerMillion: write,
	}
	if expiresIn != nil {
		at := t0.Add(*expiresIn)
		fc.CacheExpiresAt = &at
	}
	return fc
}

func TestArithmetic(t *testing.T) {
	alive := dur(240 * time.Second)
	cases := []struct {
		name string
		f    Forecast
		at   time.Time
		want string
	}{
		{"cold", summed(nil, 150_000, 0, f(0.5), f(6.25)), t0,
			"150,000 input tokens at $6.25 per million (cache write). Warning level $0.50."},
		{"cold, no write rate", summed(nil, 150_000, 0, f(0.5), nil), t0,
			"150,000 input tokens at $5.00 per million. Warning level $0.50."},
		{"warm", summed(alive, 984_800, 980_000, f(0.5), f(6.25)), t0,
			"980,000 cached tokens at $0.50 per million and 4,800 new at $6.25. Warning level $0.50."},
		{"warm, rates fall back", summed(alive, 984_800, 980_000, nil, nil), t0,
			"980,000 cached tokens at $5.00 per million and 4,800 new at $5.00. Warning level $0.50."},
		{"cold at the expiry instant", summed(alive, 984_800, 980_000, f(0.5), f(6.25)), t0.Add(240 * time.Second),
			"984,800 input tokens at $6.25 per million (cache write). Warning level $0.50."},
		{"live cache serving nothing", summed(alive, 150_000, 0, f(0.5), f(6.25)), t0,
			"150,000 input tokens at $6.25 per million (cache write). Warning level $0.50."},
		{"fully cached", summed(alive, 150_000, 150_000, f(0.5), f(6.25)), t0,
			"150,000 cached tokens at $0.50 per million. Warning level $0.50."},
		{"cached clamped to the prompt", summed(alive, 1_000, 9_000, f(0.5), f(6.25)), t0,
			"1,000 cached tokens at $0.50 per million. Warning level $0.50."},
	}
	for _, c := range cases {
		if got := c.f.Arithmetic(c.at); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	warm := summed(alive, 984_800, 980_000, f(0.5), f(6.25))
	if got := warm.Arithmetic(t0.Add(239900 * time.Millisecond)); !strings.HasPrefix(got, "980,000 cached tokens") {
		t.Errorf("just before expiry: %q", got)
	}
	tiny := summed(nil, 150_000, 0, f(0.5), f(6.25))
	tiny.Threshold.USD = 0.005
	if got := tiny.Arithmetic(t0); !strings.HasSuffix(got, "Warning level $0.005.") {
		t.Errorf("small level: %q", got)
	}
	if got := summed(nil, 1, 0, f(0.5), f(6.25)).Arithmetic(t0); !strings.HasPrefix(got, "1 input token at") {
		t.Errorf("one token: %q", got)
	}
}

func TestFormatDollarsAndGrouping(t *testing.T) {
	for usd, want := range map[float64]string{6.25: "$6.25", 5: "$5.00", 0.075: "$0.075", 0.0375: "$0.0375", 0.5: "$0.50", 12: "$12.00"} {
		if got := FormatDollars(usd); got != want {
			t.Errorf("FormatDollars(%v) = %q, want %q", usd, got, want)
		}
	}
	for n, want := range map[int]string{0: "0", 999: "999", 1_000: "1,000", 12_345_678: "12,345,678"} {
		if got := grouped(n); got != want {
			t.Errorf("grouped(%d) = %q, want %q", n, got, want)
		}
	}
}
