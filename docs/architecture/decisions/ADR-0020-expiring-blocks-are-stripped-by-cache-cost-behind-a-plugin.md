# ADR-0020: Expiring blocks are stripped by cache cost, behind a plugin

**Status:** Accepted · **Date:** 2026-12-09 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from `docs/design/expiring-blocks.md`, `server/costforecast/strip.go`, `server/costforecast/lifetimes.go`, `pluginapi/expiring.go`, `plugins/expiring_blocks/`, `server/conversations/expiring.go`, `server/history/history.go` and `db/migrations/00060_expiring_blocks.sql` (all uncommitted on this date) by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Some model output earns its tokens for two turns and then costs money on
every send. The case in [expiring-blocks.md](../../design/expiring-blocks.md)
is a status recap at the top of every reply: 400 tokens of a 700-token reply,
and 23,000 tokens of stale recaps in the prefix by turn 60.

Removing them changes bytes inside the cached prefix (see
[ADR-0022](ADR-0022-the-wire-prefix-is-byte-stable-across-turns.md)). A
cached token reads at a tenth of the input price or less. A rewritten one
costs full price, or 1.25x on Anthropic. We measured it on 2026-12-09 with
`cmd/expiring-probe`. Over 60 turns on `claude-sonnet-5-5`, stripping every
turn cost $3.664 against $0.477 for never stripping: 7.7x. On Gemini the
same policy cost the same as never stripping and halved the prompt.

Two constants below are an agent's choice, not the owner's: the 20-turn
horizon and the 2,000-token free tail. The agent that built the feature
picked them, and the owner has confirmed neither. The design doc calls 20
"a guess that fails cheaply in both directions". The free tail is one step
of Gemini's implicit cache.

## Decision

1. A block's lifetime (`after`) is a minimum. Expired means we may strip.
   When a block leaves the wire is decided per send by
   `costforecast.ShouldStripExpired` (`server/costforecast/strip.go`).
2. No price, or a cold cache: strip everything expired. It costs nothing.
3. Warm cache, and what follows the earliest expired block fits in the
   provider's free tail: strip. Gemini's implicit cache has a free tail of
   2,000 tokens. No other provider has one.
4. Otherwise compare. Saving is the expired tokens at the cache read price
   over 20 turns (`StripHorizonTurns`). Cost is what the strip pushes out of
   the cache, at write price minus read price. On a marker-only cache
   (Anthropic, a Gemini `cachedContents` resource) that is everything the
   cache held. On any other it is every token after the earliest expired
   block. Strip when the saving is larger.
5. The cache kind and the free tail come from `costforecast.PolicyFor` in
   `server/costforecast/lifetimes.go`, beside the cache lifetimes.
6. The decision is recorded on the row. `stripExpiredBlocks`
   (`server/conversations/expiring.go`) writes the message's age into
   `messages.blocks_stripped_age` before the build. The history builder
   strips blocks whose lifetime is below that age and nothing else, so it
   stays a pure function of the rows. Stored `content` never changes.
7. A block exists only where a plugin declares one, through
   `pluginapi.ExpiringBlockProvider`. The inline `<expires>` tag is plain
   text unless the `expiring_blocks` plugin is on the profile.
8. `plugins/expiring_blocks` adds no prompt text. The reply's format, tag
   included, is described once, in the profile's system message.

## Alternatives considered

- Strip the moment a block expires. 7.7x the input cost on Anthropic, where
  no send after turn 11 read anything from the cache. Free on Gemini.
- Never strip. On Anthropic with the cache left to lapse before turn 20, it
  cost $0.340 over 40 turns against $0.287 for this rule.
- The payback comparison alone, with no cache kinds. We ran it. On Gemini it
  never stripped a `<choices>` block that every-turn stripping removes free.
- Each plugin strips its own blocks in a `HistoryTransformer`, as
  `lettered_choices` did. It repeats the cache logic per plugin.
- A plugin that writes the tag's instructions into the prompt. The format
  would then live in two places.
- A watermark on the context, or a flag on the message, in place of an age.
  A watermark moves on a branch switch. A flag can't split two lifetimes.
- A BAML-style message formatter: the profile declares a reply's sections
  once, and the server renders the instructions and parses the reply into
  parts. It keeps the format in one place, but it is a large feature across
  three clients and constrains prose to a schema. Noted as a direction, not
  built ([expiring-blocks.md](../../design/expiring-blocks.md#who-declares-a-block)).

## Consequences

- On Anthropic a warm cache always waits. Point 4 can't fire at Sonnet's
  rates ($0.10 read, $2.50 write). Only a five-minute pause strips.
- `lettered_choices` registers `<choices>` as a rule and no longer strips.
- A stripped message stays stripped, on every branch. OpenAI gets the plain
  comparison, because our one run there was unclean.
- Stripping by position in a `HistoryTransformer` is forbidden. Nothing
  enforces that. `strip_test.go`, `history_expiring_test.go` and
  `server/conversations/expiring_test.go` hold the rule itself.

## Reversal

Detaching the plugin is the off switch. Stripped blocks come back onto the
wire, at the cost of one cache miss. A clean OpenAI measurement, a price
change that lets point 4 fire on Anthropic, or a second cache marker in our
Anthropic driver would justify new constants in `PolicyFor`. We would check
with `cmd/expiring-probe`.
