# Specification

This page is the specification every plan is argued from. It is written from
[the project brief](../plan/project-brief.md): what the owner said is
recorded there, and argued and made precise here.

Sections are numbered so a plan can cite `§3.2` and a reviewer can check the
citation. The detail of each component lives in its design document under
[`docs/design/`](../design/overview.md). This page states what must stay true
and points there. Where the two disagree, the design document is stale: fix
it in the same commit.

Written 2026-12-09, when the repository adopted this system, from the design
documents and the code as they stood. The owner has not reviewed it.

## 1. Purpose

Psmith is a self-hosted chat server for one person who wants every model
from every provider behind one surface, with the configuration the hosted
products hide. The server owns the conversation. The apps are windows onto
it.

### 1.1 Chat with any model, per turn

A conversation is not tied to a model. Each send names a provider and a
model, and the server builds the prompt from the same history whichever is
chosen. A stateful harness (Claude Code, Codex) is the exception (§2.7).

### 1.2 A reply survives the client

The app can be backgrounded, lose its network or be killed mid-reply. The
reply finishes on the server and is there when the client returns.

### 1.3 A conversation is a tree

Any message can be branched from. Editing a message and resending forks a
new branch and keeps the old one. Editing a message in place rewrites its
text and stamps it as edited.

### 1.4 Context is compressed on demand

A long context is summarised into a new one. The user reads and edits the
summary before it replaces anything.

### 1.5 Configuration travels as profiles

A profile holds a system message, a default model, call settings, compression
behavior and a plugin pipeline. A profile inherits from one parent.

### 1.6 The model can use tools

Server tools run in the server. Device tools run on the user's phone or Mac
and answer through the connected client.

### 1.7 The user knows what a send will cost

Before a send that will be expensive, the user is told, with the reason (a
cold cache, a model switch).

### 1.8 What it does not do

No tenants and no sharing between users. No horizontal scale. No end-to-end
encryption of message bodies. No plugins loaded at runtime. No workflow
engine. Each has a reason in the brief (§4) and a decision record.

## 2. Principles and invariants

Each is one sentence a reviewer can hold a diff against, with the record
that argues it.

1. **The server is the source of truth.** A client holds a read-through
   cache and a draft, nothing authoritative.
   ([ADR-0002](decisions/ADR-0002-the-server-owns-provider-traffic-and-history.md))
2. **A provider stream is consumed to completion and persisted whatever the
   client does.** A subscriber can leave and return at any sequence number.
   ([ADR-0004](decisions/ADR-0004-stream-runs-are-durable-chunks-in-a-table.md))
3. **One process and one Postgres.** Anything that would need a second
   moving part needs a new decision first.
   ([ADR-0003](decisions/ADR-0003-one-go-binary-and-one-postgres.md))
4. **The stored message is the record.** It is never rewritten to shape the
   prompt. What the model is sent is built from it by a pure function of the
   rows, and two sends in a row build the same bytes for the history they
   share.
   ([ADR-0022](decisions/ADR-0022-the-wire-prefix-is-byte-stable-across-turns.md))
5. **Every row has one owner.** Every provider, profile, conversation and
   file belongs to exactly one user, and every read and write checks it.
   ([ADR-0016](decisions/ADR-0016-every-row-has-an-owner-and-nothing-is-shared.md))
6. **Credentials are encrypted at rest and never reach a model, a log or an
   export.** Message bodies are plaintext to the server, by choice.
   ([ADR-0011](decisions/ADR-0011-message-bodies-are-plaintext-and-credentials-are-encrypted.md))
7. **A conversation a stateful harness has answered stays with that
   provider.** The harness owns that transcript; we send it only the latest
   message.
   ([ADR-0013](decisions/ADR-0013-a-harness-conversation-is-bound-to-its-provider.md))
8. **Failures are visible.** A failed turn is stored as a failed turn with
   its error. A list that could not be loaded is an error, not an empty
   list.
9. **Generated code has one source.** The schema, the wire contract and the
   web templates are each generated from a file a person edits, and the
   output is committed.
   ([ADR-0005](decisions/ADR-0005-connectrpc-with-a-message-pair-per-rpc.md),
   [ADR-0007](decisions/ADR-0007-postgres-through-pgx-and-sqlc-with-goose-migrations.md))
10. **A feature exists on every client or is recorded as missing.**
    ([ADR-0017](decisions/ADR-0017-ios-is-the-reference-client-and-shared-code-lives-in-psmithkit.md))

## 3. Components

Each subsection says what the component owns and how it fails. The design
document has the mechanics.

### 3.1 The send path (`server/conversations`)

Owns a turn from `SendMessage` to a started stream run: it writes the user
message, resolves the provider and model, runs the plugin pipeline, decides
whether expired blocks leave the prompt, builds the prefix and hands the run
to the supervisor. It also owns editing, branching, compression, titles and
the cost forecast. A send on an archived conversation, or while another run
is live, is refused.
[data-model.md](../design/data-model.md),
[compression.md](../design/compression.md),
[titles-cost-observability.md](../design/titles-cost-observability.md).

### 3.2 The history builder (`server/history`)

Owns the wire prefix: it walks the active branch of the active context and
produces the messages a driver sends. It reads rows and plugin rules and
nothing else, so it is deterministic (§2.4).
[history-builder.md](../design/history-builder.md),
[expiring-blocks.md](../design/expiring-blocks.md).

### 3.3 The stream supervisor (`server/stream`, `server/streamsvc`)

Owns a run from start to terminal: one goroutine per run consumes the
provider's stream, writes chunks with sequence numbers, runs the tool loop,
and materialises the assistant message at the end. Chunks are written in
batches (50ms or 16 chunks), so a hard crash loses at most the unflushed
batch. A run that stops
producing is ended by an idle timer and stored as errored. A slow live
subscriber is dropped and can replay from the table.
[streaming.md](../design/streaming.md), [tools.md](../design/tools.md).

### 3.4 Providers (`server/providers/*`, `server/modelproviders`, `server/modelmeta`, `server/providerauth`)

A driver per vendor behind one interface. A user owns provider instances
(credentials, endpoint) and enabled models (a metadata snapshot with prices).
Model metadata comes from a live catalog held in memory. Two drivers are
stateful harnesses that run a local CLI.
[providers.md](../design/providers.md),
[provider-sign-in.md](../design/provider-sign-in.md).

### 3.5 Plugins (`pluginapi`, `plugins/*`)

A plugin is compiled in and opts into capabilities through interfaces. The
contract package imports nothing from the server beyond a whitelist of two
packages. A
profile's pipeline is an ordered list of plugins with config, merged down
the inheritance chain. A plugin that fails to build fails the send that
needs it.
[plugins.md](../design/plugins.md), [council.md](../design/council.md),
[game-master.md](../design/game-master.md).

### 3.6 Profiles (`server/profiles`)

Own configuration and its inheritance, system profiles, and export and
import of a profile as a portable bundle that carries no secret.
[data-model.md](../design/data-model.md),
[profile-sharing.md](../design/profile-sharing.md).

### 3.7 Identity (`server/auth`, `server/crypto`)

Sessions, the interceptor every RPC passes through, the bootstrap admin, and
encryption of credentials at rest under the master key. Without a master key
the server stores provider keys in plaintext and says so at startup, and the
key that signs file URLs is a constant
([decision 28](../plan/open-decisions.md)).
[auth-and-users.md](../design/auth-and-users.md),
[encryption.md](../design/encryption.md).

### 3.8 Background work (`server/embeddings`, `server/events`)

The embeddings worker fills message embeddings in the background and
resumes where it stopped. The events bus tells connected clients that
something of theirs changed.
[embeddings-and-search.md](../design/embeddings-and-search.md).

### 3.9 Side surfaces (`server/files`, `server/speechsvc`, `server/mcpserver`, `server/langfusesvc`)

File upload and signed download, text to speech, an MCP server that lets a
model configure Psmith, and tracing to Langfuse.
[speech.md](../design/speech.md), [tools.md](../design/tools.md),
[titles-cost-observability.md](../design/titles-cost-observability.md).

### 3.10 Clients (`clients/`, `server/web`)

PsmithKit holds repositories, view models and the stream hub. PsmithUI holds
shared views. The Mac and iOS apps are thin over them. The web client is
rendered by the server and calls the same services in process.
[client-spec.md](../clients/client-spec.md),
[ios-reference.md](../clients/ios-reference.md), [web.md](../clients/web.md).

## 4. Data

One Postgres database is canonical for everything: users and sessions,
profiles and their plugins, providers and enabled models, conversations,
contexts, messages, stream runs and their chunks, files' metadata,
embeddings. [schema/database.md](../schema/database.md) has every table.

- `messages.content` is the record of what was said. Only the user's own
  edit or delete changes it. Nothing the server does to shape a prompt does.
- `stream_chunks` is transient: chunks are pruned after a run is
  materialised and a safety window has passed.
- Embeddings are rebuildable from messages.
- File bytes live in file storage on disk (`PSMITH_DATA_DIR`), addressed by
  content. The database holds the metadata.
- The model catalog is not stored. It is fetched and held in memory.
- A client's cache is disposable.

Only `psmithd` and the `psmith` CLI write the database. Schema changes are
goose migrations in `db/migrations/`, applied by the server at start.

## 5. Interfaces

The external contract is the ConnectRPC services in `proto/psmith/v1/`
([api/](../api/overview.md)), four plain HTTP endpoints
([non-rpc-endpoints.md](../api/non-rpc-endpoints.md)), the web client's
routes, and the `.psmithprofile` bundle format. Names that cross a boundary
are listed in [`interfaces.md`](../plan/interfaces.md).

## 6. Open questions

Each one is a row in [the decision register](../plan/open-decisions.md),
with the default that work proceeds under.

## Decisions

Why the system is the way it is: [the decision records](decisions/README.md).
