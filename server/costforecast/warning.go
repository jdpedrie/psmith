package costforecast

import (
	"fmt"
	"strings"
	"time"
)

// The composer's cost label, decided and worded here for clients that
// render on the server. PsmithKit's CostWarning (CostForecast.swift)
// is the same logic for the apps; the two must say the same thing, so
// a change to a string here is a change there.

// WarningReason says what to blame for a cost over the threshold.
type WarningReason int

const (
	// WarningReasonNone: over the threshold with nothing to blame.
	WarningReasonNone WarningReason = iota
	WarningReasonCacheExpired
	WarningReasonModelChanged
)

// Warning is what the composer shows for one forecast at one moment.
type Warning struct {
	AmountUSD float64
	Reason    WarningReason
}

// IsWarm reports whether the provider cache is predicted to be alive.
func (f Forecast) IsWarm(at time.Time) bool {
	return f.CacheExpiresAt != nil && at.Before(*f.CacheExpiresAt)
}

// CostAt is the cost that applies at a moment: warm before the cache
// expires, cold from that moment on.
func (f Forecast) CostAt(at time.Time) float64 {
	if f.IsWarm(at) {
		return f.WarmCostUSD
	}
	return f.ColdCostUSD
}

// WarningAt is what the composer shows at a moment; ok is false for
// nothing. A warning shows only when the applicable cost is strictly
// over the threshold. It carries a reason only when the cold cost is
// the one shown: a warm send over the threshold is just expensive.
func (f Forecast) WarningAt(at time.Time) (w Warning, ok bool) {
	if !f.Available {
		return Warning{}, false
	}
	warm := f.IsWarm(at)
	amount := f.ColdCostUSD
	if warm {
		amount = f.WarmCostUSD
	}
	if !(amount > f.Threshold.USD) {
		return Warning{}, false
	}
	w = Warning{AmountUSD: amount}
	if !warm {
		switch f.ColdReason {
		case ColdReasonExpired:
			w.Reason = WarningReasonCacheExpired
		case ColdReasonModelChanged:
			w.Reason = WarningReasonModelChanged
		}
	}
	return w, true
}

// NextChange is the next moment after `after` at which WarningAt can
// give a different answer; ok is false when it never will. Views
// schedule one refresh for it instead of polling.
func (f Forecast) NextChange(after time.Time) (at time.Time, ok bool) {
	if !f.Available || f.CacheExpiresAt == nil || !f.CacheExpiresAt.After(after) {
		return time.Time{}, false
	}
	return *f.CacheExpiresAt, true
}

// FormatAmount is "$0.94": two decimals. Below one cent, "under $0.01".
func FormatAmount(usd float64) string {
	if !(usd >= 0.01) {
		return "under $0.01"
	}
	return fmt.Sprintf("$%.2f", usd)
}

// ShortLabel is "about $0.94", or "under $0.01". The phone's form.
func (w Warning) ShortLabel() string {
	if w.AmountUSD >= 0.01 {
		return "about " + FormatAmount(w.AmountUSD)
	}
	return FormatAmount(w.AmountUSD)
}

// Label is "Cache expired · about $0.94", "Model changed · about
// $0.94" or "About $0.52 to send".
func (w Warning) Label() string {
	switch w.Reason {
	case WarningReasonCacheExpired:
		return "Cache expired · " + w.ShortLabel()
	case WarningReasonModelChanged:
		return "Model changed · " + w.ShortLabel()
	}
	return capitalized(w.ShortLabel()) + " to send"
}

// AccessibilityLabel is "Cache expired, about $0.94 to send".
func (w Warning) AccessibilityLabel() string {
	switch w.Reason {
	case WarningReasonCacheExpired:
		return "Cache expired, " + w.ShortLabel() + " to send"
	case WarningReasonModelChanged:
		return "Model changed, " + w.ShortLabel() + " to send"
	}
	return capitalized(w.ShortLabel()) + " to send"
}

func capitalized(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
