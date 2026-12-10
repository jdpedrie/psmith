# Expiring blocks

An expiring block is a span of a message that is only worth sending to the model for a few turns. After that we drop it from the wire prefix and keep it in the stored message. This document covers what a block is, who declares one, when we strip it, and why "when" is a cost decision and not a counter.

Status: built on the server, web, Mac and iOS. Off until a profile attaches a plugin that declares a block. Tool results and user messages are not covered yet; see Later.

## Why it exists

Some output earns its tokens for two turns and then costs money forever. The case that prompted this: a long conversation whose system prompt makes the model open every reply with a status recap. The recap tells the user where things stand and keeps the model from wandering. Two replies later it is stale. In a 700-token reply, 400 tokens can be recap, and by turn 60 the prefix carries 23,000 tokens of recaps nobody reads.

We already do this for one plugin. `lettered_choices` strips old `<choices>` blocks with its own `HistoryTransformer` and a `keep_last_n` setting. It is specific to that plugin, and it turns itself off for Anthropic because stripping inside a cached prefix busts the cache every turn. Expiring blocks make the mechanism general and fix the cache problem for every provider.

## What a block is

A block is a region of message content with a lifetime, counted in later assistant replies. `after="2"` means the block is live in the reply that contains it and while the two replies after it are the newest. When a third later reply exists, the block is expired.

Expired is not the same as stripped. Expired means we may strip it. Stripped means we have, and it stays that way. The gap between the two is where the cost decision lives.

The stored message never changes. `content` keeps every block. Editing an assistant message shows the raw text with its tags. Only the wire copy loses anything.

## Who declares a block

A block exists only where a plugin declares one. With no such plugin on the profile, nothing is parsed and nothing is stripped. There are two kinds of declaration, and they share one mechanism.

The `expiring_blocks` plugin turns on an inline tag. The model writes it, told to by the profile's system message:

```
<expires after="2">
Status: day 3, the server room. Mara has the keycard. Two clocks running.
</expires>
```

The tag takes one optional flag, `hidden`, covered below. We parse it outside code fences only, and an unclosed tag is plain text.

The plugin adds no prompt text. A reply's format, tag included, is described once, in the system message. A plugin that wrote half of that format would put it in two places. What the plugin gives is a switch and a place to see the feature: it is listed with the other plugins, and without it the tag is ordinary text that shows as typed. It has two settings. A default lifetime makes a bare `<expires>` valid. Hidden by default hides a block unless its tag says `hidden="false"`. An attribute on the tag wins over either.

A plugin can also declare its own delimiters. The capability is `ExpiringBlockProvider`, which returns a list of rules:

| Field | Meaning |
|---|---|
| `Open`, `Close` | the delimiters the plugin already uses |
| `After` | lifetime in later assistant replies |
| `Hidden` | whether the content is kept out of the chat |
| `Stub` | text left in place of a stripped block, usually empty |

The plugin's model output does not change. `lettered_choices` registers `<choices>` with `After` set to its existing `keep_last_n` minus one (that setting counts the reply holding the block). Its own strip and its Anthropic special case are gone. A rule may set `After` to -1, which is `keep_last_n` 0: the block is never worth sending back, even in the reply the user is answering. We do not ask a plugin to nest its tag inside `<expires>`. The plugin already knows the number, and a small model that struggles with one tag does worse with two.

The inline tag is a rule too, marked `Inline`. Its `After` and `Hidden` are the defaults, and the tag's attributes override them per block. `Pipeline.ExpiringRules` keeps the first one it finds.

Two other shapes were on the table on 2026-12-09 and we built neither.

A plugin that writes the instruction for you: a list of named blocks on the
profile, each with a description and a lifetime, from which the plugin
generates the system prompt text. It splits the format. The header and body
of a reply are described in the system message and the expiring block in the
plugin's form, and a format described in two places drifts.

A message formatter in the BAML sense: the profile declares a reply's
sections once, the server renders the instructions from that and parses the
reply into named parts. It keeps the format in one place and would make
sections first-class (expiry, visibility and rendering as properties of a
section). It is also a large feature across the prompt builder, a tolerant
parser and three clients, and it constrains prose to a schema. We noted it as
a direction and did not build toward it. The inline tag behind a plugin does
the job that prompted this.

## Shown or hidden

The wrapper tags are never shown. What happens to the content depends on the block.

A shown block renders as ordinary message text. This is the status recap: the user reads it, the model stops receiving it after two turns.

A hidden block is removed from the chat entirely. It exists for the model: a scratch plan, a consistency checklist. The model writes `<expires after="2" hidden>`, or a plugin sets `Hidden` on its rule.

Unwrapping happens in the core (`pluginapi.UnwrapExpiringBlocks`), before `DisplayTransformer` and `ContentRenderer` run. A plugin's renderer sees its own delimiters exactly as it does today. Hidden content is also kept out of auto-titles and embeddings. Only a reply is unwrapped. A user who types the tag sees what they typed.

A streaming reply is unwrapped on every frame, by the web handler on the server and by `ExpiringBlocks.streamingDisplayText` in PsmithKit for Mac and iOS. The apps can't see the pipeline, so the conversation carries what they need: `Conversation.inline_expiring_tag` is present when the tag is on and holds the two defaults. When it is absent the clients show the tag as typed. A block whose close has not arrived is treated as closed at the end, and a tag the model is halfway through typing is held back, so no delimiter and no hidden word shows while the reply arrives. Clients only know the inline tag. A plugin rule marked `Hidden` is hidden once the reply settles, not while it streams.

## When we strip

Stripping changes bytes inside the prefix. Everything after the first changed byte is a cache miss on the next send. So stripping has a one-time cost, and the saving arrives slowly.

A cached token reads at a tenth of the input price or less. A rewritten one costs the full input price, or 1.25x on Anthropic. So a stripped token saves very little per turn, and a rewritten one costs 10 to 25 turns of that saving.

What that costs in practice depends on how the provider's cache finds a prefix, and the two kinds we measured are far apart. The numbers are in "Checking the arithmetic against a bill".

On Anthropic, stripping the moment a block expires is ruinous. It changes the prefix on every send, so no send reads more than the system prompt from the cache. Over 60 turns it cost 7.7 times as much as never stripping.

We expected the prefix to stabilise behind the strip point, so that only the live tail was re-billed. On Anthropic it doesn't. The cache holds what a previous request's marker sat on, not every point inside it. Change one byte in the middle and the next send finds nothing past the system prompt. It stops finding even that once the conversation is longer than about 20 blocks, because our driver sets one cache marker and the lookup only reaches back that far.

Gemini's implicit cache is the opposite. It matches the longest shared prefix, in steps of about 2,000 tokens, so it follows a strip. Stripping every turn cost the same as never stripping in both shapes we ran, and the prompt at turn 60 was half the size. `lettered_choices` users on Gemini have always seen this: cache rates in the high 90s with a strip every turn.

OpenAI documents the same matching. Our one run there did not show it, but the provider was timing out throughout, and we don't trust that run.

So the rule takes the provider's prices and its cache kind as inputs. On each send:

1. Collect the expired, unstripped blocks on the chain.
2. If the model has no price, or the cost forecast says this send is cold anyway (cache expired, model switched, history edited, context just compressed, no cache at all), strip them all. It costs nothing.
3. If the earliest expired block sits inside the provider's free tail, strip. The free tail is how close to the end a change can be without costing anything. Gemini's is 2,000 tokens, one step of its implicit cache. No other provider has one yet.
4. Otherwise compare. The saving is the expired tokens at the cache read price, per turn, over a horizon of 20 turns. The cost is what the strip pushes out of the cache, at the write price minus the read price. On a marker-only cache (Anthropic, a Gemini `cachedContents` resource) that is everything the cache held. On any other it is every token after the earliest expired block. Strip when the saving is larger.

The cache kind comes from `costforecast.PolicyFor`, next to the cache lifetimes, so every number we assume about a provider's cache is in one file.

The horizon is a constant. We don't know how long a conversation will run, and 20 is a guess that fails cheaply in both directions.

What this does in practice:

| Provider | Warm cache | Cold cache |
|---|---|---|
| Anthropic | waits | strips |
| Gemini, block within 2,000 tokens of the end | strips every turn | strips |
| Gemini, block further back | batches when a backlog pays for the tail | strips |
| OpenAI and compatible endpoints | batches when a backlog pays for the tail | strips |
| No cache or no price | strips | strips |

On Anthropic step 4 can't fire at current prices. At Sonnet's rates ($0.10 read, $2.50 write) the expired tokens would have to outnumber everything else in the prompt. A user who reads for more than five minutes between sends hits step 2 anyway.

OpenAI documents longest-prefix matching in 128-token steps, which would make a strip cheap but not free. We have not measured it cleanly, so it gets the plain comparison and no free tail.

The lifetime is therefore a minimum. A block lives at least `after` replies and is stripped at the first moment it is worth it.

## Keeping the prefix deterministic

Two sends in a row must build the same bytes, or the cache never holds. A decision that depends on the clock can't be recomputed in the builder.

We record the decision on the message. `messages.blocks_stripped_age` is null until the send-time rule strips that message's expired blocks. Then it holds the message's age at that send. The history builder strips every block whose lifetime is below the recorded age and nothing else, so it stays a pure function of the rows. An age and not a flag, because one message can hold blocks with different lifetimes: a strip at age 3 takes an `after="2"` block and leaves an `after="5"` one, and the next build has to make the same split. The conversations service makes the decision and writes the column before it builds (`stripExpiredBlocks` in `server/conversations/expiring.go`). It logs every decision with the token counts and both sides of the comparison.

Per-message state is what makes branching simple. A fork shares its ancestors' rows, so it shares their stripped state, and the shared prefix stays byte-identical across branches. A watermark on the context would move when the user switches branches and bust both.

A reply that was nothing but blocks strips to `[expired]`, since providers refuse an empty turn.

A stripped message stays stripped. If the user branches from a point that puts a stripped message back inside its lifetime, the model doesn't get the block back. Lazy stripping makes that rare, since a block is usually long expired before it is stripped.

## What the model sees

By default a stripped block leaves nothing. The model sees its older replies without the recap and its recent ones with it. `lettered_choices` has worked this way from the start without the model dropping the format, because the system prompt restates it every turn.

A rule can set a `Stub`, a short marker such as `[status removed]`. That is for content the model is likely to refer back to, where silence invites it to invent what was there.

## What doesn't change

Stateful harnesses (Claude Code, Codex) own their transcript. We send them the latest message only, so there is nothing to strip.

Compression leaves out every block past its lifetime, stripped or not. A summary is written once, so there is no cached prefix to protect, and stale status text is what a summary should not carry.

The cost forecast does not know about a strip the next send would make. It prices the prefix as the last reply saw it, so on the send that strips it reads slightly high. The stored message, edit, and export all keep every block.

## Later

Tool results are where the larger savings are: search hits, file reads, fetched pages. A `ToolProvider` should be able to give a result a lifetime. It needs one extra rule: a provider requires the tool result to stay in the transcript, so an expired result is replaced with a stub, never removed. That is a second slice.

User messages could carry blocks too (a pasted log that matters for two turns). Nothing here prevents it. We have no request for it yet.

## End-to-end tests

One test per client drives the real client against a real server and a fake provider: four turns typed into the composer, each reply carrying a shown status block and a hidden plan, both `after="1"`, streamed five characters at a time so every tag arrives in pieces.

| Client | Test | Runs under |
|---|---|---|
| Web | `TestBrowser_ExpiringBlocksEndToEnd` (`server/web`), headless Chrome | `go test ./server/web` |
| iOS | `ExpiringBlocksE2ETests` | `make ios-e2e` |
| Mac | `ExpiringBlocksE2ETests`, offscreen window | `make mac-e2e` |

Each checks the same things. No tag and no hidden word is ever on screen, sampled every 30 to 60ms while the reply arrives and again once it settles. Every shown block stays readable, including after a reload, when its copy has left the prompt. The provider is sent each block while it is live (turns 2 and 3), and on turn 4 the first reply's two blocks are gone while the rest of that reply and the later blocks remain.

The model is unpriced in all three, so a block is stripped the moment it expires. A priced model on a warm cache waits, and the wait is covered by the unit tests in `server/conversations/expiring_test.go`, not here. The apps' tests use the demo seeder's fake model: a prompt containing `expiring N` gets the reply above marked with N, and `GET /requests?contains=` on the fake returns the request bodies it was sent.

Passed on all three on 2026-12-10. Not covered: a real provider, a plugin's own delimiters (`lettered_choices`) in a client, and the edit view showing the raw tags.

## Checking the arithmetic against a bill

`cmd/expiring-probe` replays one synthetic conversation against a real provider row three times: never strip, strip every turn, and the shipped rule. It records the usage the provider reports for each turn and prices it. The replies are synthetic, so every policy sends the same conversation and the only difference is what was stripped. `-cold-at 20` waits out the cache before turn 20, which is the only way to see the shipped rule strip at current prices.

```bash
go run ./cmd/expiring-probe -dsn "$PSMITH_DSN" -user john -provider Anthropic -model claude-haiku-4-5-20251001 -dry-run
```

It spends real money. `-dry-run` prints a ceiling first.

We ran it on 2026-12-09. Each reply was about 1,330 tokens, a little over half of it an `after="2"` block, behind a 6,000-token system prompt.

Anthropic, `claude-sonnet-5-5`, 60 turns back to back:

| Policy | Strips | Tokens read from cache | Tokens written | Input cost |
|---|---|---|---|---|
| Never | 0 | 2,635,773 | 84,497 | $0.477 |
| Every turn | 56 | 65,779 | 1,462,205 | $3.664 |
| Shipped rule | 0 | 2,636,180 | 84,529 | $0.477 |

Stripping every turn read nothing from the cache after turn 11. By turn 60 each send wrote 42,707 tokens where never stripping wrote 1,304. The shipped rule waited on all 56 turns that had something to strip, which is the right call at these rates.

Anthropic again, 40 turns, with the cache left to lapse before turn 20:

| | Never | Shipped rule |
|---|---|---|
| Turns 1 to 19 | $0.107 | $0.107 |
| Turn 20, cold | $0.078 | $0.048 |
| Turns 21 to 40 | $0.155 | $0.131 |
| Total | $0.340 | $0.287 |

On the cold turn the rule stripped 16 replies and wrote 19,380 tokens where never stripping wrote 31,331. That is 16% off the run. The saving is on the rewrite and on every read after it.

OpenAI, `gpt-6.1-terra`, first 53 turns (the provider timed out repeatedly and no run of ours finished cleanly):

| Policy | Uncached input tokens | Tokens read from cache | Input cost |
|---|---|---|---|
| Never | 174,436 | 854,656 | $0.217 |
| Every turn | 487,145 | 107,520 | $0.493 |

Stripping every turn read the 2,688-token system prompt and nothing else, on nearly every send. We don't know why. OpenAI documents longest-prefix matching, which should have hit everything before the newly expired reply. The shipped rule never stripped here either. Its run died on a 400 at turn 39, tracking the never-strip run until then ($0.106 against $0.121 at turn 30, the gap being cache noise). The implicit cache is uneven even on an unchanged prefix: never stripping still paid full price for 17% of its input, and single turns missed the cache outright.

Gemini, `gemini-3.1-flash-lite`, 60 turns back to back, two shapes. Recap is the shape above. Choices is a 60-word block closing each reply with `after="0"`, which is how `lettered_choices` at `keep_last_n` 1 behaves.

| Shape | Policy | Strips | Uncached input | Read from cache | Prompt at turn 60 | Input cost |
|---|---|---|---|---|---|---|
| Recap | Never | 0 | 196,450 | 1,000,135 | 37,229 | $0.0741 |
| Recap | Every turn | 56 | 247,492 | 419,384 | 18,641 | $0.0724 |
| Recap | Shipped rule | 14 | 243,730 | 449,770 | 18,625 | $0.0722 |
| Choices | Never | 0 | 205,991 | 985,940 | 37,094 | $0.0762 |
| Choices | Every turn | 58 | 187,709 | 871,281 | 32,538 | $0.0687 |
| Choices | Shipped rule | 0 | 187,395 | 1,006,160 | 37,116 | $0.0720 |
| Choices, `after="1"` | Never | 0 | 182,503 | 1,010,194 | 37,123 | $0.0709 |
| Choices, `after="1"` | Every turn | 57 | 191,874 | 871,331 | 32,661 | $0.0698 |
| Choices, `after="1"` | Shipped rule | 0 | 187,827 | 1,004,124 | 37,120 | $0.0721 |

The costs are within run-to-run noise of each other (one cache miss on turn 32 of the choices never-strip run is most of its gap). Stripping every turn is free here and halves the prompt in the recap shape. Even with nothing stripped, 2,000 to 4,000 tokens a turn go uncached because the cache moves in 2,000-token steps, so a change near the end re-bills tokens that were going to be billed anyway.

The "shipped rule" rows above are the rule before it knew about cache kinds. It batched the recap blocks every four turns and never stripped the choices blocks. That is why the free tail exists. With it, the same two runs:

| Shape | Strips | Uncached input | Read from cache | Prompt at turn 60 | Input cost |
|---|---|---|---|---|---|
| Recap | 14, all by comparison | 273,011 | 421,733 | 18,651 | $0.0788 |
| Choices | 58, all free tail | 186,941 | 873,315 | 32,577 | $0.0686 |

The choices shape now strips every turn and matches the strip-every-turn run. The recap shape's block starts three replies back, outside the free tail, so it still batches. Its cost moved from $0.0722 to $0.0788 with identical decisions, which is the size of the noise between runs.

The probe's own test runs the three policies against a simulated byte-keyed cache that holds every point inside a prefix. That model matches Gemini and is far kinder than Anthropic.
