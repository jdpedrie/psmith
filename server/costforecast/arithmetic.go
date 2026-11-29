package costforecast

import (
	"strconv"
	"strings"
	"time"
)

// Arithmetic is the sum behind the figure WarningAt shows at a moment,
// as a tooltip: "150,000 input tokens at $6.25 per million (cache
// write). Warning level $0.50." once the cache is gone, and "980,000
// cached tokens at $0.50 per million and 4,800 new at $6.25. Warning
// level $0.50." while it lives.
//
// The rates are the ones Compute priced with: cached tokens at the
// cache-read rate, everything else at the cache-write rate, each
// falling back to the input rate when the model has none. PsmithKit's
// CostForecast.arithmetic(at:) is the same sentence for the apps; a
// change to the wording here is a change there.
func (f Forecast) Arithmetic(at time.Time) string {
	writeRate := f.InputPerMillion
	if f.CacheWritePerMillion != nil {
		writeRate = *f.CacheWritePerMillion
	}
	level := "Warning level " + FormatDollars(f.Threshold.USD) + "."
	cached := min(max(f.CachedTokens, 0), f.InputTokens)
	if !f.IsWarm(at) || cached <= 0 {
		note := ""
		if f.CacheWritePerMillion != nil {
			note = " (cache write)"
		}
		return tokenCount(f.InputTokens, "input") + " at " + FormatDollars(writeRate) + " per million" + note + ". " + level
	}
	readRate := f.InputPerMillion
	if f.CacheReadPerMillion != nil {
		readRate = *f.CacheReadPerMillion
	}
	cachedPart := tokenCount(cached, "cached") + " at " + FormatDollars(readRate) + " per million"
	fresh := f.InputTokens - cached
	if fresh <= 0 {
		return cachedPart + ". " + level
	}
	return cachedPart + " and " + grouped(fresh) + " new at " + FormatDollars(writeRate) + ". " + level
}

// FormatDollars is "$6.25", "$0.075": two decimals, and up to four when
// the figure has them (a rate of $0.075 a million must not read $0.08).
func FormatDollars(usd float64) string {
	s := strconv.FormatFloat(usd, 'f', 4, 64)
	for strings.HasSuffix(s, "0") && len(s)-strings.IndexByte(s, '.') > 3 {
		s = s[:len(s)-1]
	}
	return "$" + s
}

// grouped is "150,000": digits in threes, the same in every locale.
func grouped(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	digits := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func tokenCount(n int, kind string) string {
	if n == 1 {
		return grouped(n) + " " + kind + " token"
	}
	return grouped(n) + " " + kind + " tokens"
}
