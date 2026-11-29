# Auto-titles, cost, and observability

Three subsystems that hang off the end of a turn: a small model names the conversation, a ledger records what the turn cost, and a tracer ships the turn to Langfuse. All three fire from the supervisor's post-materialization hooks, all three are best-effort, and none of them can fail a turn.

## Auto-titles

When the first assistant message of a conversation lands, the server names the conversation and the context. The logic is in `server/conversations/titles.go`, dispatched in a detached goroutine so a slow title model never holds up the stream.

Two titles get decided independently. The conversation title is generated when the conversation has none. The context title is generated when the context has none and this is the first assistant turn in that context, which catches both the opening context and every context created by compaction. The first-assistant guard counts assistant rows in the context and only proceeds when exactly one exists, the one just inserted. Without that guard the server would regenerate and pay on every turn until a title stuck, which is the wrong cost shape.

The title model is resolved from the profile chain: a title provider, a title model, an optional guide, and a title provider kind. The guide defaults to "Generate a 2 to 5 word title, reply with only the title, no quotes, no punctuation, no preamble." The call builds a two-message transcript (the most recent user message plus the just-materialized assistant message), loads and decrypts the title provider, builds the driver, and sends it synchronously, draining the chunk stream into a string. It does not go through the supervisor.

The result is sanitized: trim whitespace, strip one layer of wrapping quotes, collapse internal whitespace, cap at 80 characters on a word boundary. Whatever survives is written with `UpdateConversationTitle` or `UpdateContextTitle`, and a `title`-tagged Langfuse trace is mirrored best-effort.

### The client-side title sentinel

If the resolved profile carries a non-empty title provider kind, a client owns titling for that profile and the server skips both its cloud roundtrip and its fallback write. The shipped case is `apple_foundation`: the Mac client runs Apple's on-device FoundationModels framework on macOS 26+, names the conversation locally for free, persists through the normal `UpdateConversation` RPC, and owns its own failure fallback. The server stays out of the way entirely.

### The fallback

If titling is not configured, or the model call fails, or the transcript is empty, or the sanitized title is unusable, the server writes a derived fallback instead of leaving a row "Untitled": `"{ProfileName} ({YYYY-MM-DD})"`, using the conversation or context creation date. Each fallback write is independent and best-effort. The point is that an untitled row always surfaces with persona plus date, never a blank.

CreateConversation pre-seeds the conversation title with this same fallback so the sidebar is coherent from the moment the row exists. The generation hook therefore treats a fallback-shaped title (the profile's name plus a parenthesized date — date-agnostic, so a midnight boundary between the two writes can't break the match) as still needing a title, gated to the first assistant turn of the context so a failed generation doesn't retry on every turn. A user-authored title never matches (the profile-name prefix must be exact), so it is never overwritten.

## Cost tracking

Cost lives in two places: per-message columns on `messages`, which are the source of truth for a single turn, and an append-only `cost_events` ledger, which backs the rolled-up per-provider view in Settings.

### Per-message cost

When a model snapshot is enabled onto a provider, its pricing is copied onto the `user_models` row: input, output, cache-read, and cache-write prices per million tokens. That snapshot is what a turn is costed against, so a later price change upstream does not silently rewrite history. There is no separate reasoning-token price; reasoning tokens are counted on the message but priced at zero.

On stream finalization, `server/stream/consume.go` writes the usage columns onto the messages row: the token counts, the raw provider usage blob, and a computed cost per category plus a total. Each category cost is `tokens * pricePerMillion / 1_000_000`. Tool cost is the sum of every tool result's reported cost over the tool loop, which today is only image generation. The total sums the valid components. If the model row has since vanished, the token counts are still recorded but the token costs are left null; tool cost still flows. Compression turns compute cost the same way but never carry tool cost.

### The ledger

`cost_events` is append-only. Each row references a provider (cascade-deleted with it), a model, an amount, and an optional message (set-null on message delete, because deleting a message does not unspend the money). It starts empty at migration time with no backfill; per-message history stays on the messages rows and is not retroactively aggregated. On terminal materialization of an assistant or compression turn, the server appends a ledger row whenever the total cost is positive, including errored runs if the provider still charged for tokens. The insert is best-effort: a ledger failure is logged and does not block materialization, because the messages row is the real per-turn record and the ledger only feeds the summary.

`ListProviderCosts` aggregates the ledger per provider over an optional time window. It left-joins so a provider with no events still shows up at zero, and it puts the time-window predicate in the join condition rather than the where clause, because a where-clause window would silently drop providers that had no events in the window. The handler sums a grand total across providers and returns one row each, sorted by label for stable ordering. This drives the Settings cost screen.

## Cost forecast

Cost tracking says what a turn cost. The forecast says what the next one will, before it is sent. The composer shows a small label when the predicted input cost of the next message is over a threshold: "Cache expired · about $0.94".

It exists because the expensive send is invisible. A long conversation on a cached model costs cents per turn while the provider's prompt cache is warm. Walk away for ten minutes and the same message re-bills the whole history at the write rate. Nothing on screen changed. The forecast puts that number where the send button is.

### What it predicts

Input cost only. Output cost depends on a reply nobody has written yet, so we don't guess it.

`GetCostForecast` returns two figures for one conversation and one model. `warm_cost_usd` is the cost if the provider cache is alive at send time. `cold_cost_usd` is the cost if it is not. `cache_expires_at` is when one turns into the other. The client picks: before the expiry it compares the warm cost with the threshold, from the expiry on it compares the cold cost. That is one fetch per reply and one timer, not a poll.

The token estimate is the last reply's reported usage. The next prompt is the last request's prompt (input + cache read + cache write) plus the reply it produced. Anything newer on the branch, such as the question of a failed turn, is estimated at four characters per token. A context with no reply yet (fresh from compression, say) is estimated from its text the same way. No provider is called. `CountContextTokens` is exact and costs a round trip; the forecast is approximate and free.

Pricing follows the model row:

- Warm: the last prompt prices at the cache-read rate. The rest prices at the uncached rate.
- Cold: everything prices at the uncached rate.
- The uncached rate is the cache-write rate where the provider bills writes and caching is on. Otherwise it is the input rate.
- A model with no cache-read price gets no discount.
- A `PricingTier` is chosen by the total predicted prompt, and the whole request prices at it, the same rule the per-message cost uses.

Worked example, a model at $5 input, $0.50 cache read, $6.25 cache write per million. The last request carried 150,000 tokens and the reply was 1,000. Warm, the next send costs 150,000 x $0.50 + 1,000 x $6.25 per million: $0.081. Cold, it costs 151,000 x $6.25 per million: $0.94.

`cold_reason` says why the cold figure applies or will:

| Reason | Meaning |
|---|---|
| `EXPIRED` | The cache lifetime ran out, or runs out at `cache_expires_at`. |
| `MODEL_CHANGED` | The model about to be sent to is not the one that produced the last reply. A model switch is always a cache bust. |
| unspecified | There is no cache to lose: the provider does not cache, caching is off, or the history changed since the last reply. |

"The history changed" means an edit or a delete. Both stamp `contexts.history_edited_at`, and a stamp newer than the last reply means the cached prefix no longer matches what the next request sends. Compression needs no stamp: the new context has no reply in it.

The maths is a pure function, `costforecast.Compute` in `server/costforecast`. `conversations.Service.ForecastCost` gathers its inputs.

### The threshold

One global setting per user, and one optional override per model.

The global setting lives in `user_preferences` beside the context warning level. It has two modes. `share`, the default, takes a percent of the model's flat input price per million tokens and reads it as dollars: 10% on a $5/M model is $0.50, on a $1/M model $0.10. `fixed` takes one dollar amount for every model. The default is a 10% share. The share uses the flat price even when a pricing tier applies, so the threshold holds still as a conversation grows.

The override is `user_models.cost_warning_usd`, a dollar amount on the model row where its prices live. Set, it wins. Clear it and the global setting applies again. A metadata refresh leaves it alone.

Resolution: the model's override, else the fixed amount, else the share. Share mode on a model with no input price has no threshold, so there is no forecast.

There is no profile-level or conversation-level threshold, on purpose. The threshold answers "what is a lot of money to me for one message", and that is a fact about the user and about how a model is priced. It is not a fact about a persona or a chat. Two more layers would mean four places to look when a warning does or does not show, for a number nobody tunes per conversation. Call settings earn their four layers because behaviour differs per conversation. This does not.

A share scales with the model, which is why it is the default. A fixed $0.50 never fires on a cheap model and fires constantly on an expensive one. A share warns when a send costs about what 100,000 uncached tokens would on that model, cheap or dear.

### Cache lifetimes

The expiry is the time of the last request plus a lifetime. Every lifetime we assume is in `server/costforecast/lifetimes.go`.

| Provider | Lifetime | Source |
|---|---|---|
| Anthropic | 5 minutes | Documented. Refreshed free on every read, measured from the start of the request. |
| Anthropic, `cache_ttl` 1h or the explicit-cache toggle | 1 hour | Documented. Writes bill at 2x input instead of the row's 1.25x cache-write price, and the forecast prices them so. |
| Anthropic, `cache_enabled` false | none | Nothing is written. Uncached tokens price at the input rate. |
| OpenAI (`api.openai.com`) | 5 minutes | The low end of the documented "5 to 10 minutes of inactivity" for in-memory retention. The driver sends `prompt_cache_key` and no retention setting. Assumed whenever the last prompt was at least 1,024 tokens, because OpenAI reports no write tokens. |
| Gemini with an explicit cache | the resource's own `expires_at` | From the `explicit_caches` row. Requests do not extend it. |
| Everything else | 5 minutes if the last reply's usage shows cache reads or writes, else none | An assumption. No lifetime is documented for OpenAI-compatible endpoints or for Gemini's implicit cache. |

These err toward warning. An OpenAI account with extended retention keeps its cache longer than we say, and the label then claims a cache is dead that is not. The other direction, calling a dead cache alive, hides the cost the label exists to show.

For a single-request turn the "last request" is the stream run's start. A turn that called tools made several requests and only the first one's time is stored, so the reply's own timestamp stands in. That reads up to one request late.

### In the clients

`PsmithKit` holds the shared half. `CostForecast.warning(at:)` returns nil or a `CostWarning` with an amount and a reason, and `CostWarning` owns the wordings so iOS, Mac and web agree: "Cache expired · about $0.94", "Model changed · about $0.94", "About $0.52 to send". A reason shows only when the cold cost is the one on screen. `ConversationViewModel` fetches the forecast on load, after every reply, on a model switch, and after edits, deletes and call-settings saves. It hides it while a reply streams.

## Langfuse tracing

Langfuse is per-user, opt-in, and fully out of the hot path. A user who has not configured it pays nothing: the emit calls look up the user's cached config and return immediately with no allocation and no database hop when it is absent or invalid.

### Config

`user_langfuse_config` holds one row per user: host (defaulting to the US cloud), public key, an encrypted secret key, and an enabled flag. The secret is never echoed back; the get RPC returns a `has_secret_key` boolean instead. Update is tri-state on the secret (leave it, clear it, or replace it), trims a trailing slash off the host, and refuses to enable without both a public key and a secret. Saving refreshes the emitter's cache so the next turn uses the new credentials. There is a test RPC that spins up a throwaway one-shot emitter, sends a synthetic trace, and reports success with latency. On startup, every existing config row is loaded into the emitter cache, because otherwise the first turn after a restart would emit nothing until the user touched the settings.

### The emitter

`server/langfuse` is an async batching client. It POSTs to the Langfuse ingestion endpoint with HTTP basic auth (public key as user, secret as password), a batch of events per request. There are three event types: a trace per assistant turn (session ID set to the conversation ID, so a chat groups), a generation for the LLM call (input prefix, output text, model, token usage, pre-computed cost), and a span per tool call (marked error-level with a status message on failure, so it renders red).

The emitter flushes every 5 seconds or at 32 queued events, with a bounded queue of 1024. Enqueue is non-blocking: if the queue is full, the event is dropped with a warn rather than blocking the supervisor goroutine. There are no retries; a failed POST is logged, and a restart drops anything unflushed. This is acceptable because tracing is observability, not accounting. The ledger above is where money is tracked, and it is durable.

### What gets traced

The assistant emit happens in the per-run hook so it can include the buffered tool spans. It skips errored runs entirely. It builds the trace from the parent user message, sets the generation's tokens and cost from the message columns, and adds one span per tool call carrying the model's arguments as input and the plugin's JSON return as output, error-flagged on failure. Titles and compression get their own traces in the same session, with derived suffixed IDs so they do not collide with the assistant turn. The process-wide post-persist hook today fans out only auto-title generation; the Langfuse assistant emit moved to the per-run hook precisely so the tool spans would be available to attach.
