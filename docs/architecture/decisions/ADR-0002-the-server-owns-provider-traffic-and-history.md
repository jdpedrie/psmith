# ADR-0002: The server owns all provider traffic and all history, and clients are thin caches

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from docs/design/overview.md, docs/design/streaming.md, docs/clients/client-spec.md, docs/architecture.md at commit ba402ee, server/stream and server/history by an agent, from decisions already in force. The owner has not yet read this record.

## Context

iOS kills an app's network connections when the app goes to the background.
A chat client that calls the provider itself loses the in-flight reply every
time the user switches apps. A model turn runs for minutes, so this happens
on most long turns.

The first commit states the motive (`docs/architecture.md` at `ba402ee`):
"Primary motivation for the server/client split: stream resilience for iOS."
The same document sets the invariant: "Server reads the upstream to
completion regardless of client state."
[overview.md](../../design/overview.md) calls this requirement the reason
the server owns history.

## Decision

1. Every provider call starts inside `psmithd`. Clients hold no provider
   credential. Credentials live in `user_model_providers` and no response
   returns them.
2. `ConversationsService.SendMessage` and `Compact` are unary. They write
   the user message, start a run and return a `stream_run_id`. The provider
   call runs in a supervisor goroutine in `server/stream`.
3. `Supervisor.Start` uses the request context for one insert. The run gets
   a new context rooted in `context.Background()` that carries only the
   authenticated user. A client that disconnects cancels nothing. A run
   ends on a terminal chunk, on `CancelStream`, or on the server's own
   timers. This is the one place where code holding a caller's context
   starts a fresh root on purpose.
4. Postgres holds the only authoritative copy of conversations, contexts
   and messages. For a stateless driver the server builds the wire prefix
   every turn in `server/history`. No client sends history.
5. A client holds a read-through cache, an outbound queue and a sequence
   cursor (`clients/PsmithSwift/Sources/PsmithKit/Cache`,
   `OutboundQueue.swift`, `StreamSubscriber`). Discarding all of it and
   re-fetching is always correct.
6. Server-side cursors follow the same rule. `contexts.current_leaf_message_id`
   lives in Postgres so two devices land on the same branch.

## Alternatives considered

- Stream provider tokens straight to the requesting connection.
  [streaming.md](../../design/streaming.md) calls this the naive design:
  when the connection drops, the turn dies or finishes into a void.
- Make `SendMessage` itself a streaming RPC.
  [The API overview](../../api/overview.md) says the launch and the watching
  are separate calls on purpose, so a run's lifetime is not tied to any one
  connection.

## Consequences

- Any client attaches to any run at any time. A second device sees a turn
  the first one started. A new client needs the
  [client spec](../../clients/client-spec.md) and nothing else.
- The server reads plaintext, which compression, plugins and embeddings
  need. End-to-end encryption is off the table. See
  [ADR-0011](ADR-0011-message-bodies-are-plaintext-and-credentials-are-encrypted.md).
- The server has no offline mode. A client that wants one builds a cache and
  a queue, and both are disposable.
- Two exceptions have their own records. A stateful harness holds its own
  transcript
  ([ADR-0013](ADR-0013-a-harness-conversation-is-bound-to-its-provider.md)).
  Device tools run on the client
  ([ADR-0015](ADR-0015-tools-loop-on-the-server-and-device-tools-run-on-the-client.md)).
- Forbidden: a client that calls a provider, a client that stores a
  credential, a handler that ties a run to its request context.
- `TestSubscribe_AfterCompletion_Replays` in `server/stream/stream_test.go`
  runs a stream to the end with no subscriber and replays it afterwards.
  Nothing enforces the client half. It is a convention in the client spec.

## Reversal

Undoing this means clients hold credentials and history, and the supervisor,
the history builder, compression and the plugin pipeline move to each client
or go away. The durable stream design in
[ADR-0004](ADR-0004-stream-runs-are-durable-chunks-in-a-table.md) loses its
purpose. Evidence that would justify it: mobile platforms keep a provider
stream alive in the background for the length of a long turn, and we stop
wanting server-side processing of message text.
