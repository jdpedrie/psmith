# Psmith Project Plan

> **For agentic workers:** this directory is the plan of record. Each
> workstream file under `workstreams/` is an implementation plan in the house
> format ([how plans are written](workstreams/README.md)). Execute them task
> by task under the rules in `docs/guardrails/`. Tick checkboxes and update
> the status table in the same commit as the work.

**Spec:** [`../architecture/README.md`](../architecture/README.md).
**Decisions:** [`../architecture/decisions/`](../architecture/decisions/README.md) and [`open-decisions.md`](open-decisions.md).
**Cross-workstream contracts:** [`interfaces.md`](interfaces.md).
**Decisions an agent made, pending the owner's review:** [`planner-decisions.md`](planner-decisions.md).

## Status

The canonical answer to "what is done". One row per workstream; `make
docs-check` fails when a workstream file has no row. A row says what is true
today, with a date, and is changed in the same commit as the work.

Status is one of **next**, **in progress**, **done**, **paused** (say on
what), or **held** (built, not merged or not released; say where it lives
and what it waits for).

Psmith adopted this system on 2026-12-09, eight months in. The rows below
were backfilled that day from [the backlog](../todo.md) and the design
documents. None of the lines of work has a workstream file in the house
format: each row links the document that plans or describes it. A new line
of work gets a workstream file.

| Line of work | Goal | Status |
|---|---|---|
| Adopting this system | The guardrails, the plan, the registers and the decision records, with `make docs-check` green | **in progress** 2026-12-09. Scaffold merged, 21 decision records reconstructed and awaiting the owner's read. The owner answered the brief's nine gaps and kept the starting-set rules the same day. Open: the owner's read of the decision records; 11 bare work markers fail `make no-todo`; hooks not installed ([decision 8](open-decisions.md)) |
| [Expiring blocks](../design/expiring-blocks.md) | Text a reply marks as worth sending back for only a few turns leaves the prompt when that is cheap | **done** 2026-12-10. Built on the server, web, Mac and iOS, behind the `expiring_blocks` plugin. Committed 2026-12-10 on the owner's word ("commit and push everything completed"). Tested end to end in the web client, the iOS app and the Mac app against a fake provider on 2026-12-10 ([how](../design/expiring-blocks.md#end-to-end-tests)); not yet used with a real provider |
| Test coverage pass ([testing plan](../testing-plan.md)) | Every suite at full coverage | **done** 2026-12-10. Hand-written Go 97.5% of statements (from 71.9%). The shared Swift package 889 tests (from 567), PsmithKit about 95% of lines (from 67%). The iOS app 93.2% of lines (from 74.1%), 615 tests, and the 82 end-to-end tests pass against a live server. The Mac suite 735 tests (from 306) at 95.3% of the app's lines (from 65%); it takes 19 minutes where it took 4. All four suites were rerun whole, one after another in the real tree, on 2026-12-10 and pass; the end-to-end run is the iOS agent's. What stays uncovered needs a device, system UI or a person, and is listed in the testing plan. `make lint` (decision 27) and `make no-todo` still fail |
| iOS stream, scroll and scale ([chat-scroll.md](../clients/chat-scroll.md)) | A streamed reply parks at its top and keeps arriving below the fold, a user's scroll is left alone, and a 400-message conversation stays responsive | **done** 2026-12-10. The tail no longer waits for the stream to end, the terminal moves nothing, and stream stalls at 400 messages went from 119 frames over 100ms to at most 5. Held by per-frame end-to-end tests driven with real touches. Open: opening a 400-message conversation still takes about 4.7s in the simulator, and the Mac transcript keeps the old clip ([backlog](../todo.md)) |
| [Model price refresh](workstreams/ws-01-model-price-refresh.md) | Enabled models' prices follow the catalog, and a change to one shows as a note on the home screen | **done** 2026-12-10. The refresher, its two RPCs, the shared Swift model and the note on iOS, the Mac and the web ([ADR-0023](../architecture/decisions/ADR-0023-enabled-models-prices-follow-the-catalog.md)). The Mac and web notes are uncommitted. Not yet run against the live catalog |
| [Web redesign](../clients/web-redesign/plan.md) | The web client rebuilt to the "Psmith web design" canvas | **done**, with the leftovers in [the backlog](../todo.md) |
| [iOS redesign](../clients/ios-redesign/plan.md) | The iOS app rebuilt to the "Psmith iOS redesign" canvas | **done**, with the leftovers in [the backlog](../todo.md) |
| Mac Settings and main window rebuild | Both Mac windows rebuilt to the redesign canvas | **done** in dark appearance. Light mode is **paused** on boards that don't exist yet ([the backlog](../todo.md)) |
| [Provider sign-in](../design/provider-sign-in.md) | Connect OpenRouter and ChatGPT by signing in | **done** 2026-11-17 against the fake sign-in server. Never run against the real providers |
| [Cost forecast](../design/titles-cost-observability.md) | Warn before an expensive send | **done** 2026-11-27 on the server and PsmithKit |
| [Stateful harness providers](../design/providers.md) | Claude Code and Codex as providers | **done**, verified end to end against the real `codex` binary |
| Dynamic plugins | Plugins activated by config and swapped into a running server | **paused** 2026-07-28, deliberately not started. The findings are in [the backlog](../todo.md) under "Strategic deferrals" |
| Background delivery on iOS | A reply arrives after more than 30 seconds in the background | **paused** on a hosted APNs path, which needs a paid Apple Developer account |

The subsystems that shipped before any of this was tracked (streaming, the
history builder, plugins, tools, compression, embeddings, auth, encryption,
speech, the MCP server, elicitation, council mode, the game master, profile
sharing) are described in [`docs/design/`](../design/overview.md) and are not
rows here. Their loose ends are in [the backlog](../todo.md).

## Anything paused or held

- **Everything since commit `af3746a` is uncommitted** (2026-12-09):
  expiring blocks, the coverage pass's tests and fixes, and this system's
  adoption all sit in the working tree. The owner commits when they say so.
  Until then a fresh clone has none of it.
- **The coverage pass changed production behavior in five places** to fix
  bugs it found. They are listed for the owner's review in
  [planner decisions, row 9](planner-decisions.md).
- **Light mode on the Mac** waits for boards.

When work is paused on a decision or held back from a release, say so here,
at the top of the plan, with the date, the reason and what ends it. A pause
recorded only in a conversation is discovered by the next session halfway
through building the paused thing.

## Files in this directory

| File | Purpose |
|---|---|
| `README.md` | This overview and the status table |
| [`project-brief.md`](project-brief.md) | What the owner said the project is, in their words; the specification is written from it |
| [`open-decisions.md`](open-decisions.md) | The decisions register, with assumed defaults and gates |
| [`planner-decisions.md`](planner-decisions.md) | Every decision an agent made on the owner's behalf, with how to reverse it |
| [`interfaces.md`](interfaces.md) | The names more than one workstream uses |
| [`workstreams/`](workstreams/README.md) | One implementation plan per workstream |

A line of work that is smaller than a workstream, or that arrives after the
workstreams were cut, gets a pair of files here: `<topic>.md` for the design
and its decisions, and `<topic>-build.md` for the tasks. Add a row above for
each, saying in one sentence what it is, which decision approved it, and its
state.

## Milestones

None, by the owner's word on 2026-12-09: "it's mostly complete, just odds
and ends, bug fixes, occasional new features whn i think of stuff i want."
Work comes from [the backlog](../todo.md) and from what the owner asks for
([decision 7](open-decisions.md)).

## Sequencing

Three lines of work are live and none blocks another. Expiring blocks and
the coverage pass touch the same Go packages and share one working tree, so
they are committed together or in that order. Adopting this system touches
documents, scripts and the `Makefile` only.
