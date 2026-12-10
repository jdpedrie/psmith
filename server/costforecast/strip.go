package costforecast

// StripHorizonTurns is how many later turns a strip is given to earn back
// the cache it breaks. We don't know how long a conversation will run; 20
// fails cheaply in both directions.
const StripHorizonTurns = 20

// StripReason says why ShouldStripExpired answered as it did.
type StripReason string

const (
	// StripNoPrice: the model has no price, so there is no cache bill to
	// protect.
	StripNoPrice StripReason = "no_price"
	// StripColdCache: no live cache holds the prefix. Stripping is free.
	StripColdCache StripReason = "cold_cache"
	// StripFreeTail: the cache is live, but the change sits so close to
	// the end of the prompt that the provider bills those tokens
	// uncached either way.
	StripFreeTail StripReason = "free_tail"
	// StripPaysBack: the cache is live and the saving over the horizon
	// beats the one-time re-bill.
	StripPaysBack StripReason = "pays_back"
	// StripWaits: the cache is live and busting it costs more than the
	// horizon saves.
	StripWaits StripReason = "waits"
)

// StripDecision is the answer and the arithmetic behind it, in USD.
type StripDecision struct {
	Strip  bool
	Reason StripReason
	// SavingUSD is what the expired tokens would cost to keep reading from
	// cache over the horizon. CostUSD is the one-time price of re-billing
	// what the strip pushes out of the cache. Both are zero unless the
	// cache is live and the comparison was made.
	SavingUSD float64
	CostUSD   float64
}

// ShouldStripExpired decides whether a send should drop its expired blocks.
//
// expiredTokens is what stripping removes. tailTokens is everything that
// sits after the first removed block and survives. A cache that matches
// the longest shared prefix re-bills that tail at the write rate where it
// would have read. A marker-only cache loses everything it held.
//
// See docs/design/expiring-blocks.md for the reasoning and worked numbers.
func ShouldStripExpired(f Forecast, expiredTokens, tailTokens int) StripDecision {
	if expiredTokens <= 0 {
		return StripDecision{}
	}
	if !f.Available {
		return StripDecision{Strip: true, Reason: StripNoPrice}
	}
	if f.CacheExpiresAt == nil || f.CacheReadPerMillion == nil {
		return StripDecision{Strip: true, Reason: StripColdCache}
	}
	if f.CacheFreeTailTokens > 0 && tailTokens <= f.CacheFreeTailTokens {
		return StripDecision{Strip: true, Reason: StripFreeTail}
	}
	rebill := tailTokens
	if held := f.CachedTokens - expiredTokens; f.CacheMarkerOnly && held > rebill {
		rebill = held
	}
	read := *f.CacheReadPerMillion
	write := f.InputPerMillion
	if f.CacheWritePerMillion != nil {
		write = *f.CacheWritePerMillion
	}
	d := StripDecision{
		SavingUSD: float64(expiredTokens) * read * StripHorizonTurns / 1e6,
		CostUSD:   float64(rebill) * (write - read) / 1e6,
	}
	if d.SavingUSD > d.CostUSD {
		d.Strip, d.Reason = true, StripPaysBack
	} else {
		d.Reason = StripWaits
	}
	return d
}
