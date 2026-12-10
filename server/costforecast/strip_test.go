package costforecast

import (
	"math"
	"testing"
	"time"
)

func warmForecast(input, read float64, write *float64) Forecast {
	expires := time.Now().Add(time.Minute)
	return Forecast{
		Available: true, CacheExpiresAt: &expires,
		InputPerMillion: input, CacheReadPerMillion: &read, CacheWritePerMillion: write,
	}
}

func fptr(v float64) *float64 { return &v }

func TestShouldStripExpired_NothingExpired(t *testing.T) {
	t.Parallel()
	if d := ShouldStripExpired(Forecast{}, 0, 5000); d.Strip || d.Reason != "" {
		t.Errorf("got %+v, want the zero decision", d)
	}
}

func TestShouldStripExpired_FreeWhenThereIsNoCacheToLose(t *testing.T) {
	t.Parallel()
	read := 0.5
	cases := []struct {
		name string
		f    Forecast
		want StripReason
	}{
		{"unpriced model", Forecast{}, StripNoPrice},
		{"cache expired or never written", Forecast{Available: true, InputPerMillion: 5, CacheReadPerMillion: &read}, StripColdCache},
		{"model has no cache-read price", func() Forecast { f := warmForecast(5, 0.5, nil); f.CacheReadPerMillion = nil; return f }(), StripColdCache},
	}
	for _, c := range cases {
		d := ShouldStripExpired(c.f, 400, 1_000_000)
		if !d.Strip || d.Reason != c.want || d.CostUSD != 0 {
			t.Errorf("%s: got %+v, want a free strip for %s", c.name, d, c.want)
		}
	}
}

// The worked numbers in docs/design/expiring-blocks.md: 400 expired tokens
// save 400 x 0.1x x 20 turns = 800 token-equivalents at the input price.
func TestShouldStripExpired_WarmCacheComparesSavingToRebill(t *testing.T) {
	t.Parallel()
	anthropic := warmForecast(5, 0.5, fptr(6.25)) // re-bill at 1.15x
	implicit := warmForecast(5, 0.5, nil)         // re-bill at 0.9x

	cases := []struct {
		name          string
		f             Forecast
		expired, tail int
		strip         bool
		saving, cost  float64
	}{
		{"anthropic, short tail", anthropic, 400, 600, true, 0.004, 0.00345},
		{"anthropic, long tail", anthropic, 400, 1500, false, 0.004, 0.008625},
		{"implicit, tail anthropic refuses", implicit, 400, 800, true, 0.004, 0.0036},
		{"implicit, long tail", implicit, 400, 1500, false, 0.004, 0.00675},
		{"a backlog pays for a long tail", anthropic, 8000, 10_000, true, 0.08, 0.0575},
		{"exactly even waits", implicit, 450, 10_000, false, 0.0045, 0.045},
	}
	for _, c := range cases {
		d := ShouldStripExpired(c.f, c.expired, c.tail)
		if d.Strip != c.strip {
			t.Errorf("%s: strip = %v, want %v (%+v)", c.name, d.Strip, c.strip, d)
		}
		if math.Abs(d.SavingUSD-c.saving) > 1e-12 || math.Abs(d.CostUSD-c.cost) > 1e-12 {
			t.Errorf("%s: saving %v cost %v, want %v and %v", c.name, d.SavingUSD, d.CostUSD, c.saving, c.cost)
		}
		want := StripWaits
		if c.strip {
			want = StripPaysBack
		}
		if d.Reason != want {
			t.Errorf("%s: reason %q, want %q", c.name, d.Reason, want)
		}
	}
	// Saving equal to cost is not a reason to move the prefix.
	even := ShouldStripExpired(implicit, 450, 1000)
	if even.Strip || math.Abs(even.SavingUSD-even.CostUSD) > 1e-12 {
		t.Errorf("even trade: %+v", even)
	}
}

// Measured on Gemini: a change inside the last cache step costs nothing,
// so a choices-shaped block strips on a warm cache however small it is.
func TestShouldStripExpired_FreeTailStripsOnAWarmCache(t *testing.T) {
	t.Parallel()
	gemini := warmForecast(0.25, 0.025, nil)
	gemini.CacheFreeTailTokens = 2000

	d := ShouldStripExpired(gemini, 80, 2000)
	if !d.Strip || d.Reason != StripFreeTail || d.CostUSD != 0 || d.SavingUSD != 0 {
		t.Errorf("inside the free tail: %+v", d)
	}
	// One token past it the ordinary comparison applies, and 80 tokens
	// don't pay for 2,001.
	d = ShouldStripExpired(gemini, 80, 2001)
	if d.Strip || d.Reason != StripWaits {
		t.Errorf("past the free tail: %+v", d)
	}
	// Without a measured free tail nothing is free.
	if d := ShouldStripExpired(warmForecast(0.25, 0.025, nil), 80, 0); d.Reason == StripFreeTail {
		t.Errorf("no free tail configured: %+v", d)
	}
}

// Measured on Anthropic: a strip loses the whole cached prefix, not only
// what follows the first stripped block.
func TestShouldStripExpired_MarkerOnlyCacheRebillsEverythingItHeld(t *testing.T) {
	t.Parallel()
	f := warmForecast(5, 0.5, fptr(6.25))
	f.CachedTokens = 30_000

	// By the tail alone this pays back: 0.04 saved against 0.0115.
	if d := ShouldStripExpired(f, 4000, 2000); !d.Strip || math.Abs(d.CostUSD-0.0115) > 1e-12 {
		t.Fatalf("longest-prefix cache: %+v", d)
	}
	f.CacheMarkerOnly = true
	d := ShouldStripExpired(f, 4000, 2000)
	// 26,000 surviving tokens x (6.25 - 0.5) per million.
	if d.Strip || d.Reason != StripWaits || math.Abs(d.CostUSD-0.1495) > 1e-12 {
		t.Errorf("marker-only cache: %+v", d)
	}
	// The tail is the floor when the forecast knows of less.
	f.CachedTokens = 100
	if d := ShouldStripExpired(f, 400, 1500); math.Abs(d.CostUSD-0.008625) > 1e-12 {
		t.Errorf("tail floor: %+v", d)
	}
}
