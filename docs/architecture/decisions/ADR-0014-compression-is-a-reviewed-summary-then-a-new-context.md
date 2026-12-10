# ADR-0014: Compression is a reviewed summary, then a new context

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie

Reconstructed 2026-12-09 from `docs/design/compression.md`, `docs/design/data-model.md`, `server/conversations/service.go`, `server/conversations/edit_delete.go`, `server/conversations/preconditions.go`, `db/queries/messages.sql`, the deleted `docs/architecture.md` (at `ba402ee`) and commit `69d01c8` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

A long conversation outgrows the model's window. Before that, its prefix gets slow and
expensive to resend every turn. The fix is to summarize what came before and continue
from the summary.

A summary is lossy. [compression.md](../../design/compression.md) states the risk of
doing it in one step: "if the model dropped something important the user would have no
recourse". The user is the only one who knows what matters in their conversation, so the
user reads the summary before it replaces anything. The data model already had a place
to put the result: a conversation holds contexts, and only the newest is live
([ADR-0008](ADR-0008-conversations-hold-contexts-that-hold-a-message-tree.md)).

## Decision

1. Compression is two RPCs. `Compact` produces a summary. Only
   `PromoteCompactionToNewContext` moves the conversation forward.
2. `Compact` (`server/conversations/service.go`) renders the active chain, leaf to root,
   calls the compression model as a supervised stream run, and writes one
   `compression_summary` message into the same context. The active context does not
   change.
3. The summary is an ordinary message. The user edits it with `EditMessage` or drops it
   with `DeleteMessage`.
4. A context holds one pending summary at a time. `requireNoPendingCompactionSummary`
   (`server/conversations/preconditions.go`) makes `SendMessage` and `Compact` return
   `FailedPrecondition` until the summary is promoted or deleted. An errored summary
   does not gate the conversation.
5. `PromoteCompactionToNewContext` (`server/conversations/edit_delete.go`) creates a
   context whose parent is the source and whose activation time is now, and seeds it
   with one `context` message built from the summary as it stands after any edit. It
   runs in one transaction.
6. The seed depends on the profile's `compression_mode`. REPLACE (the default) uses the
   summary alone. APPEND prefixes the source context's framing message, so standing
   context survives every compaction.
7. A summary starts one context. A second promote of the same summary returns
   `FailedPrecondition`.
8. The source context is kept whole, summary included. Nothing is deleted. It stops
   being active because a newer context exists.
9. Compression starts when the user asks. There is no automatic compaction.

## Alternatives considered

- One-shot compaction that swaps the summary in immediately.
  [compression.md](../../design/compression.md) calls it "unsafe" for the reason quoted
  above.
- A promote that can run twice. The original `docs/architecture.md` wanted this
  ("compact and try two directions") and promote shipped that way. Commit `69d01c8`
  (2026-11-09) added the refusal in point 7. The code comment gives the reason: a client
  still showing the review after switching back "would start a duplicate".
- Automatic compaction at a token threshold. The original doc rules it out ("Manually
  triggered by the user. No automatic compaction.") and asks the UI to show the token
  count and the model's window instead. It gives no further reason. The likely one is
  the same as for two stages: the user decides when a lossy step happens.
- One summary per destination model. The original doc picks one summary per compression
  event and accepts over-compression when the next model has a bigger window.

## Consequences

- Between the two stages the conversation is blocked on purpose. Clients swap the
  composer for a review bar with two actions, Delete and Confirm.
- A bad summary costs one edit or one delete. It never costs history.
- Storage only grows. Every retired context stays on disk, readable, and reachable by
  semantic search, which is how the model recovers a compressed-out passage.
- The summary row carries the run's usage, cost and `finish_reason`. A summary cut at
  the output cap says `max_tokens`, and clients badge it "Truncated" so the user does
  not promote a cut document.
- The history builder walks only the active context, so the prefix after a promote
  starts at the seed
  ([ADR-0022](ADR-0022-the-wire-prefix-is-byte-stable-across-turns.md)).
- Tests hold the flow: `TestCompact_StageOnlyMaterializesSummary`
  (`service_branch_test.go`), `TestCompact_Preconditions` (`cov_service_paths_test.go`)
  and `TestPromoteCompaction_Rules` (`cov_more_test.go`), all in
  `server/conversations/`. Nothing enforces point 9 beyond there being no code that does
  it.

## Reversal

Adding automatic compaction does not need this record undone if it still stops at the
pending summary: a background `Compact` followed by the same review. Removing the review
is the real reversal. It means `Compact` promotes in the same call and the gate in point
4 goes away. Because the source context is always kept, even that would lose nothing on
disk. The evidence that would justify it is users confirming summaries unread, every
time, over a long period.
