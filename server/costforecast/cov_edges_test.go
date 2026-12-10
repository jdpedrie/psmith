package costforecast

import (
	"testing"

	"github.com/jdpedrie/psmith/server/modelmeta"
)

func TestGrouped(t *testing.T) {
	t.Parallel()
	cases := map[int]string{
		0: "0", 7: "7", 999: "999", 1000: "1,000", 150000: "150,000", 1234567: "1,234,567",
		-5: "-5", -1000: "-1,000", -1234567: "-1,234,567",
	}
	for in, want := range cases {
		if got := grouped(in); got != want {
			t.Errorf("grouped(%d)=%q want %q", in, got, want)
		}
	}
}

func TestFormatDollars_TrimsToTwoToFourDecimals(t *testing.T) {
	t.Parallel()
	cases := map[float64]string{6.25: "$6.25", 0.075: "$0.075", 0.5: "$0.50", 3: "$3.00", 0.0001: "$0.0001", 0.00004: "$0.00"}
	for in, want := range cases {
		if got := FormatDollars(in); got != want {
			t.Errorf("FormatDollars(%v)=%q want %q", in, got, want)
		}
	}
}

func TestCapitalized(t *testing.T) {
	t.Parallel()
	if got := capitalized(""); got != "" {
		t.Errorf("capitalized(\"\")=%q", got)
	}
	if got := capitalized("about $1"); got != "About $1" {
		t.Errorf("capitalized=%q", got)
	}
}

func TestResolveThreshold_Unresolvable(t *testing.T) {
	t.Parallel()
	price := 5.0
	zero, neg := 0.0, -1.0
	cases := []struct {
		name  string
		s     ThresholdSettings
		price *float64
	}{
		{"fixed mode with no amount", ThresholdSettings{Mode: ModeFixed, FixedUSD: 0, SharePercent: 10}, &price},
		{"fixed mode with a negative amount", ThresholdSettings{Mode: ModeFixed, FixedUSD: -1}, &price},
		{"share mode with no price", ThresholdSettings{Mode: ModeShare, SharePercent: 10}, nil},
		{"share mode with a zero price", ThresholdSettings{Mode: ModeShare, SharePercent: 10}, &zero},
		{"share mode with a zero share", ThresholdSettings{Mode: ModeShare, SharePercent: 0}, &price},
		{"non-positive override falls through to an unresolvable global", ThresholdSettings{Mode: ModeFixed, ModelOverrideUSD: &neg}, &price},
	}
	for _, tc := range cases {
		got, ok := ResolveThreshold(tc.s, tc.price)
		if ok || got != (Threshold{}) {
			t.Errorf("%s: got %+v ok=%v, want the zero threshold and false", tc.name, got, ok)
		}
	}

	// A zero override is "unset": the global fixed amount applies.
	got, ok := ResolveThreshold(ThresholdSettings{Mode: ModeFixed, FixedUSD: 2, ModelOverrideUSD: &zero}, nil)
	if !ok || got.USD != 2 || got.Source != SourceGlobalFixed {
		t.Errorf("zero override: %+v ok=%v", got, ok)
	}
}

func TestPricingAt_TierOverridesOnlyWhatItSets(t *testing.T) {
	t.Parallel()
	in, read, write := 3.0, 0.3, 3.75
	tierIn, tierWrite := 6.0, 7.5
	p := Pricing{
		InputPerMillion: &in, CacheReadPerMillion: &read, CacheWritePerMillion: &write,
		Tiers: []modelmeta.PricingTier{{ThresholdTokens: 200_000, InputPerMillion: &tierIn, CacheWritePerMillion: &tierWrite}},
	}

	below := p.at(200_000)
	if *below.InputPerMillion != 3 || *below.CacheWritePerMillion != 3.75 {
		t.Errorf("at the threshold the flat card applies: %v / %v", *below.InputPerMillion, *below.CacheWritePerMillion)
	}

	above := p.at(200_001)
	if *above.InputPerMillion != 6 || *above.CacheWritePerMillion != 7.5 {
		t.Errorf("tier rates not applied: in=%v write=%v", *above.InputPerMillion, *above.CacheWritePerMillion)
	}
	if *above.CacheReadPerMillion != 0.3 {
		t.Errorf("cache read=%v; a subfield the tier leaves unset inherits the flat price", *above.CacheReadPerMillion)
	}
	if *p.InputPerMillion != 3 || *p.CacheWritePerMillion != 3.75 {
		t.Error("at() mutated the receiver's rate card")
	}
}
