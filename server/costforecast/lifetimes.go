package costforecast

import "time"

// Cache lifetimes per driver. Every number a forecast assumes about how
// long a provider keeps a prompt cache lives in this file.
const (
	// Anthropic, default ephemeral cache. Documented: 5 minutes,
	// refreshed at no cost each time the cached prefix is read,
	// measured from the start of the request.
	anthropicLifetime = 5 * time.Minute
	// Anthropic with cache_ttl = 1h, or with the explicit-cache toggle
	// on (the driver maps that toggle to the 1-hour tier). Documented.
	anthropicLongLifetime = time.Hour
	// A 1-hour write bills at 2x the input price; the model row's
	// cache-write price is the 5-minute rate (1.25x). Documented.
	anthropicLongWriteMultiple = 2.0

	// OpenAI, in-memory retention. Documented as "5 to 10 minutes of
	// inactivity, up to one hour". The driver sends prompt_cache_key
	// and no retention setting, so we take the low end. Accounts that
	// default to extended retention keep entries longer; the forecast
	// then calls a cache dead that is not, which errs toward warning.
	openAILifetime = 5 * time.Minute
	// OpenAI caches prompts from 1,024 tokens up and reports no write
	// tokens, so a first reply shows no cache activity even though it
	// seeded one. Documented minimum.
	openAIMinPromptTokens = 1024

	// Everyone else: OpenAI-compatible endpoints, Gemini's implicit
	// cache, the subprocess harnesses. None documents a lifetime. When
	// the last reply's usage shows cache activity we assume 5 minutes,
	// the shortest figure any major provider publishes.
	observedLifetime = 5 * time.Minute

	// Gemini's implicit cache matches the longest shared prefix in
	// steps of about this many tokens. Measured with cmd/expiring-probe
	// on gemini-3.1-flash-lite: cached counts move in multiples of
	// roughly 2,020, and a change this close to the end of the prompt
	// costs nothing, because the last step is billed uncached either
	// way. See docs/design/expiring-blocks.md.
	geminiImplicitStepTokens = 2000
)

// Provider type identifiers, as the drivers register them.
const (
	typeAnthropic        = "anthropic"
	typeOpenAICompatible = "openai-compatible"
	typeGoogle           = "google"
)

// CacheFacts is what PolicyFor decides from.
type CacheFacts struct {
	// ProviderType is the driver type of the provider about to be
	// sent to.
	ProviderType string
	// OfficialOpenAI is true when an openai-compatible provider points
	// at api.openai.com.
	OfficialOpenAI bool
	// AnthropicCacheDisabled mirrors anthropic.cache_enabled = false in
	// the resolved call settings.
	AnthropicCacheDisabled bool
	// AnthropicOneHour is true when the resolved call settings select
	// the 1-hour tier, directly or through the explicit-cache toggle.
	AnthropicOneHour bool
	// ExplicitCacheExpiresAt is the expiry of a Gemini cachedContents
	// resource tracked for this context and model, if one exists.
	ExplicitCacheExpiresAt *time.Time
	// LastPromptTokens and LastCacheTokens describe the last reply's
	// request: its whole prompt, and the cache-read plus cache-write
	// part of it.
	LastPromptTokens int
	LastCacheTokens  int
}

// CachePolicy is how the provider about to be sent to caches prompts.
// The zero value means it does not.
type CachePolicy struct {
	// Lifetime runs from the last request. Each request refreshes it.
	Lifetime time.Duration
	// FixedExpiry, when set, replaces Lifetime: the cache is a
	// resource with its own expiry that requests do not extend.
	FixedExpiry *time.Time
	// WriteInputMultiple, when > 0, prices cache writes at this
	// multiple of the input rate instead of the model's cache-write
	// price. Applies only to models that have a cache-write price.
	WriteInputMultiple float64
	// MarkerOnly is true when the cache can only be read back at a
	// point an earlier request marked, as Anthropic's is. A change
	// anywhere in the prefix then loses all of it, not only what
	// follows the change.
	MarkerOnly bool
	// FreeTailTokens is how close to the end of the prompt a change
	// can sit without costing anything. Zero when we have not measured
	// one.
	FreeTailTokens int
}

// Caches reports whether there is any cache to speak of.
func (c CachePolicy) Caches() bool {
	return c.Lifetime > 0 || c.FixedExpiry != nil
}

func (c CachePolicy) expiry(lastRequest time.Time) time.Time {
	if c.FixedExpiry != nil {
		return *c.FixedExpiry
	}
	return lastRequest.Add(c.Lifetime)
}

// writeRate is the rate uncached tokens price at when it differs from
// the input rate. Nil when the provider does not bill writes (the model
// has no cache-write price) or nothing caches.
func (c CachePolicy) writeRate(rates Pricing) *float64 {
	if !c.Caches() || rates.CacheWritePerMillion == nil {
		return nil
	}
	if c.WriteInputMultiple > 0 && rates.InputPerMillion != nil {
		w := *rates.InputPerMillion * c.WriteInputMultiple
		return &w
	}
	return rates.CacheWritePerMillion
}

// PolicyFor maps a provider and its resolved settings to a cache policy.
func PolicyFor(f CacheFacts) CachePolicy {
	switch f.ProviderType {
	case typeAnthropic:
		if f.AnthropicCacheDisabled {
			return CachePolicy{}
		}
		if f.AnthropicOneHour {
			return CachePolicy{Lifetime: anthropicLongLifetime, WriteInputMultiple: anthropicLongWriteMultiple, MarkerOnly: true}
		}
		return CachePolicy{Lifetime: anthropicLifetime, MarkerOnly: true}
	case typeGoogle:
		if f.ExplicitCacheExpiresAt != nil {
			// A cachedContents resource covers a fixed message prefix.
			return CachePolicy{FixedExpiry: f.ExplicitCacheExpiresAt, MarkerOnly: true}
		}
		if f.LastCacheTokens > 0 {
			return CachePolicy{Lifetime: observedLifetime, FreeTailTokens: geminiImplicitStepTokens}
		}
	case typeOpenAICompatible:
		if f.OfficialOpenAI && f.LastPromptTokens >= openAIMinPromptTokens {
			return CachePolicy{Lifetime: openAILifetime}
		}
	}
	if f.LastCacheTokens > 0 {
		return CachePolicy{Lifetime: observedLifetime}
	}
	return CachePolicy{}
}
