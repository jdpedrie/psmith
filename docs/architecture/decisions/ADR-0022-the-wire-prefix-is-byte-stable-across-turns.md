# ADR-0022: The wire prefix is byte-stable across turns

**Status:** Accepted · **Date:** 2026-05-02 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from `docs/design/history-builder.md`, `docs/design/plugins.md`, `docs/design/expiring-blocks.md` ("Keeping the prefix deterministic"), `plugins/basic_grounding/README.md`, `plugins/text_injector/README.md`, `plugins/lettered_choices/`, `server/history/`, `server/conversations/cache_observability.go`, `docs/architecture.md` as of commit `ba402ee`, and commits `237b1f3`, `095292f` and `b5bfd8d` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Provider prompt caches match on bytes. A cached token reads at a tenth of the
input price or less, and a changed byte in the middle of the prefix makes
everything after it a miss. On Anthropic it is worse: our driver sets one
cache marker, so a change mid-prefix loses everything past the system
prompt ([expiring-blocks.md](../../design/expiring-blocks.md)).

Three changes carry the lesson. `basic_grounding` (commit `237b1f3`,
2026-05-02) was designed around it: rendering the current time at build time
"would tick it forward each turn and bust the cache." `lettered_choices`
stripped old `<choices>` blocks by position, and commit `095292f`
(2026-06-13) found the cost: "Every turn reprocessed the whole tail at full
input price". On 2026-12-09 we measured strip-every-turn on Anthropic at 7.7x
the input cost of leaving the prefix alone
([ADR-0020](ADR-0020-expiring-blocks-are-stripped-by-cache-cost-behind-a-plugin.md)).

The date on this record is the `basic_grounding` commit, the first code built
to the rule.

## Decision

1. Two consecutive sends on the same branch build the same bytes for every
   message they share. `history.Build` (`server/history/history.go`) is a
   deterministic function of the rows, the leaf, the destination provider,
   the settings and the plugin pipeline. It reads no clock.
2. A `HistoryTransformer` does not strip or rewrite older messages by their
   position. Content that should leave the wire after a few turns goes
   through `pluginapi.ExpiringBlockProvider`.
3. A plugin's per-message contribution is rendered once, when the message is
   written, and persisted. `pluginapi.MessageEnvelope` output goes to
   `messages.message_headers` and `messages.message_trailers`, and the
   builder composes header, content and trailer (`composeEnvelope`).
   `basic_grounding` freezes its wall-clock header this way.
4. A decision that depends on time or price is made by the conversations
   service and recorded on the row before the build.
   `messages.blocks_stripped_age` is the case in force. The builder replays
   the record and never recomputes it.
5. Live per-turn state goes at the head, after the cached region, through
   `pluginapi.TurnContextInjector`. It is never persisted and never placed
   in the system slot.
6. A transform that looks up state for a message does it by
   `HistoryPos.MessageID`, not by position, because position shifts.

## Alternatives considered

- Let position-dependent transforms run on demand and measure the damage.
  This was the first design (`docs/architecture.md`, commit `ba402ee`): a
  keep-last-N transform was expected, "is this plugin cache-stable?" was
  called "a graded question, not a binary one", and the server was to report
  trailing-edge depth per turn. The measurement survives in
  `server/conversations/cache_observability.go`. The permission does not: a
  trailing depth of N+1 turned out to cost the whole tail on Anthropic.
- Skip the strip on Anthropic only (commit `095292f`). It held from
  2026-06-13 to 2026-12-09. Every plugin that stripped would have needed the
  same special case, so the strip moved into the core.
- Render plugin text at build time from live config. `text_injector` still
  does this, so that a config change applies to the whole conversation. Its
  README doesn't discuss the cache. Our reading: the same text lands on
  every user message, so the prefix is stable until the config changes.

## Consequences

- Cache hit rates stay high as a conversation grows. That is most of the
  input bill on a long conversation.
- A plugin author can't write the obvious "keep the last N" transform.
- Persisted envelopes can't be changed after the fact. A grounding header
  with a wrong timezone stays wrong on that message.
- Two head-only additions remain: the `lettered_choices` reminder and
  `text_injector`'s `user_head_reminder`. Each changes one user message when
  it stops being the head. Commit `095292f` argues the reminder "lands after
  the breakpoint, so it doesn't affect the cache". That holds for a
  marker-only cache. The sources don't rule on other cache kinds.
- Nothing enforces this for a new plugin. `HistoryPos` still carries
  `FromHead`. `service_cache_obs_test.go` asserts a second turn with no
  plugins is fully stable, and the prefix hashes on `stream_runs` (migration
  00005) record a break after it has happened.

## Reversal

This holds as long as providers bill cached reads far below fresh input and
match on bytes. A provider whose cache follows edits for free, as Gemini's
implicit cache does within 2,000 tokens, earns a per-provider exception in
`costforecast.PolicyFor`, not a repeal. Giving up the rule means accepting
full input price on every turn of a long conversation.
