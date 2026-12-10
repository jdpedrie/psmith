# ADR-0008: A conversation holds contexts, and each context holds a tree of messages

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from docs/design/data-model.md, docs/design/history-builder.md, docs/architecture.md at commit ba402ee, db/migrations/00001_initial.sql and 00003_context_current_leaf.sql, db/queries, server/history and server/conversations by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Two things the product does shape the storage. We branch from any message
and pick a model per turn, so a chat is not a list. We compress a long chat
into a summary and keep going, and the old turns must stay readable.

The first commit makes the first a design input (`docs/architecture.md` at
`ba402ee`): "Conversation forking and per-turn model choice are core
requirements for stateless-provider chats; design the message tree,
history-builder, and transport with these in mind from the start."

## Decision

1. Three tables nest: `conversations`, `contexts`
   (`conversation_id`), `messages` (`context_id`). All three are in
   migration `00001`. A conversation holds no messages directly.
2. A context is one history horizon: the turns since the last compression.
   The active context is the row with the newest `context_activation_time`
   (`GetActiveContextByConversation`). There is no `is_active` flag.
   `ActivateContext` re-activates an old context by updating that time.
3. Messages in a context form a tree through `messages.parent_id`. A chain
   never crosses a context. A linear chat is a tree where every parent has
   one child.
4. Each context stores `current_leaf_message_id` (migration `00003`), the
   branch tip the user is on. It lives on the server so devices agree.
   `SetCurrentLeaf` moves it.
5. `SendMessage` picks the parent in this order: the request's
   `parent_message_id`, then the context's current leaf, then the latest
   message in the active context. `fork_at_root` starts a second root.
6. A branch is a send whose parent already has a child. Regenerate and
   edit-and-resend are branches. The earlier sibling and everything under
   it stay in the tree.
7. Two operations do rewrite. `EditMessage` updates `content` in place and
   stamps `edited_at` (`UpdateMessageContentRole`). `DeleteMessage` removes
   a row and either reparents its children or cascades.
8. `server/history` builds a prefix from the active context only. It walks
   `parent_id` from a leaf to the root and returns
   `ErrLeafNotInActiveContext` or `ErrBrokenParentChain` when the chain
   leaves the context, and `ErrAmbiguousLeaf` when no leaf is pinned and
   the context has more than one.

## Alternatives considered

- An `is_active` boolean on contexts. `docs/architecture.md` at `ba402ee`
  rejects it for a single ordering source: the activation time already
  answers the question.
- A flat message list. The sources do not argue against it by name. The
  passage quoted above makes forking a requirement from the start, which a
  list cannot hold.
- One harness session per conversation (`harness_sessions`, created in
  `00001`, dropped in `00052`). [database.md](../../schema/database.md)
  calls its shape "actively wrong", because state belongs on the message
  that produced it so it forks with the tree.

## Consequences

- A fork costs one row. Nothing is copied.
- Compression opens a new context and leaves the old one on disk
  ([ADR-0014](ADR-0014-compression-is-a-reviewed-summary-then-a-new-context.md)).
- State that must follow a branch hangs off a message: `plugin_state`,
  `messages.harness_handle`.
- Every reader walks a chain. A full-tree read is capped and reports
  truncation, because half a tree draws the wrong shape.
- The schema does not stop a `parent_id` from pointing into another
  context. `SendMessage` rejects it on write
  (`TestFork_RejectsCrossContextParent`) and the builder rejects it on read
  (`TestBuild_BrokenParentChainErrors`).
- Forbidden: a flag that marks a context active, a reader that assumes one
  leaf per context, and a `parent_id` that crosses a context.
- Held by `server/history/history_test.go` and by
  `service_fork_test.go` and `service_branch_test.go` in
  `server/conversations`.
- Profiles and their inheritance are
  [ADR-0009](ADR-0009-profiles-inherit-from-a-single-parent.md).

## Reversal

Flattening to a list means choosing one branch per context and deleting the
rest, then removing `current_leaf_message_id`, the fork paths in
`SendMessage`, and the branch-scoped state. Dropping contexts means
compression rewrites or deletes history. Evidence that would justify
either: branching goes unused for long enough that the chain walk is pure
cost. See [data-model.md](../../design/data-model.md) and
[history-builder.md](../../design/history-builder.md).
