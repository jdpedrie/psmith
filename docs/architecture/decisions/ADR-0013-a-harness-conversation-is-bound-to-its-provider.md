# ADR-0013: A harness conversation is bound to its provider

**Status:** Accepted · **Date:** 2026-08-20 · **Owner:** John Pedrie

Reconstructed 2026-12-09 from `docs/design/providers.md`, `proto/psmith/v1/types.proto`, `server/conversations/stateful.go`, `server/conversations/service.go`, `db/queries/messages.sql`, `server/providers/claudecode`, `server/providers/codex`, `claudesdk/`, `codexsdk/`, the deleted `docs/architecture.md` (at `ba402ee`) and `docs/harness-plan.md` (at `2e306d6`), and commits `ab40ae8`, `0dde639` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Psmith has two kinds of provider. A stateless provider (Anthropic, OpenAI-compatible,
Google) gets the whole wire prefix every turn, and the server owns history
([ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md)). A stateful
harness (`claude-code-subprocess`, `codex-app-server`) owns its transcript. We send it
the newest message and it remembers the rest.

Both sides then hold a history, and they disagree the first time a user edits an old
message. Commit `ab40ae8` settles that inside one harness: every turn forks, and the
handle the fork produces is stored on the assistant row (`messages.harness_handle`). It
left a hole. Commit `0dde639` names it: "Nothing pinned the provider. A bound
conversation could be sent to any other one, handing a codex handle to claude-code".

## Decision

1. The split is a type distinction. A driver implements `providers.StatelessProvider` or
   `providers.StatefulProvider` (`server/providers/providers.go`), and `SendMessage`
   branches on it.
2. A conversation is bound to a harness provider from the moment that harness answers in
   it. The binding is not a column. It is derived: the provider of the newest message
   with a `harness_handle` (`ConversationHarnessProvider` in `db/queries/messages.sql`).
   It is conversation-scoped, where handles are branch-scoped.
3. `checkHarnessBinding` in `server/conversations/stateful.go` refuses two sends with
   `FailedPrecondition`: a bound conversation sent to any other provider, and a
   conversation a stateless provider has already answered sent to a harness. An
   unanswered conversation accepts a harness.
4. The system prompt is frozen. `resolveHarnessSystemPrompt` computes it once and passes
   it to `StartSession`. Later profile edits do not reach the conversation.
5. Attachments are refused with `InvalidArgument`. Neither driver reads
   `WireMessage.Attachments`.
6. Both refusals run before the user row is written, so a refused send leaves nothing
   behind.
7. Clients learn the binding from `Conversation.harness` (`HarnessBinding` in
   `proto/psmith/v1/types.proto`), which carries `system_prompt_frozen` and
   `accepts_attachments` as fields. It is set on `GetConversation`, `CreateConversation`
   and `UpdateConversation`, and left unset on `ListConversations`. The server refuses
   regardless of what a client shows.
8. Changing model inside the bound provider stays allowed. The handle encodes the model.

## Alternatives considered

- One session per conversation with forking disallowed. This was the design from the
  first commit (`docs/architecture.md`: forking and per-message model switching
  "explicitly disallowed") and in `docs/harness-plan.md`. Fork-per-turn replaced it when
  both CLIs turned out to support forking. Migration `00052_message_harness_handle.sql`
  dropped `harness_sessions`, a table from `00001` that never had a query.
- Letting a harness join a conversation mid-way. Refused because, in the words of
  `checkHarnessBinding`, its transcript "would start at the switch", so earlier turns
  stay visible to the user and invisible to the model.
- Dropping attachments silently. Commit `ab40ae8` rejects it: a dropped image "reads as
  the model ignoring the image".
- Inferring the two flags from the driver type on the client. Commit `0dde639` puts them
  on the binding so "a harness that grows file support needs no client release".

## Consequences

- To move a harness conversation to another provider, the user starts a new
  conversation. There is no prefix to hand over.
- Editing a profile's system message changes nothing in a bound conversation. Editing an
  assistant turn drifts: Psmith shows the edit and the harness does not know.
- History-shaped plugin capabilities do not fire: `HistoryTransformer` sees one message,
  and `SystemPrompter` text is fixed at session open. `ToolProvider` tools are dropped
  because the harness runs its own, so the tool loop of
  [ADR-0015](ADR-0015-tools-loop-on-the-server-and-device-tools-run-on-the-client.md)
  never wraps a harness send.
- The binding is only as permanent as the handles. Deleting every message that carries a
  handle unbinds the conversation. Nothing tests that case.
- `server/conversations/stateful_send_test.go` holds points 3, 5, 6 and 7:
  `TestStatefulSend_BoundConversationRefusesAnotherProvider`,
  `TestStatefulSend_HarnessRefusesAnAnsweredConversation`,
  `TestStatefulSend_RejectsAttachmentsWithoutPersisting` and
  `TestGetConversation_ReportsTheHarnessBinding`. Nothing tests point 4.

## Reversal

Lifting the binding needs a way to hand a transcript to another backend: replay Psmith's
stored history into a fresh session on the new provider and accept the drift from edits.
Both flags on `HarnessBinding` are already fields, so a driver that learns to take
attachments or a new system prompt flips one without a client release. Evidence that
would justify the replay work: users abandoning harness conversations because they
cannot switch. See [providers.md](../../design/providers.md) for the full send path.
