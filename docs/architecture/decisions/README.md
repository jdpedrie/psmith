# Architecture decision records

One file per decision, named `ADR-NNNN-<slug>.md`. An ADR says why we chose X
over Y, so the choice is not re-litigated by a session that never saw the
argument. The
[decision-records skill](../../../.agents/skills/decision-records/SKILL.md)
says when to write one and how.

- **Immutable once accepted.** A decision that changes gets a new ADR that
  supersedes the old one; the old one's status line is the only thing edited.
- **The number is claimed when the file is created**, the next free one,
  never reserved in a plan.
- **Start from [the template](ADR-0000-template.md).**
- `make docs-check` holds the naming, the title, the status line and the
  uniqueness of each number.

ADR-0002 to ADR-0022 were reconstructed on 2026-12-09, when the repository
adopted this system, from decisions already in force: the design documents,
the code and git history. Each says so on its second line and names its
sources. **The owner has not read them.** "In force" in the table means the
code does this today; it does not mean the owner has confirmed the record's
account of why. The date is when the decision first appears in git.

Reading them is the review. A record that gets the reason wrong is corrected
in place while it is still unread, and the "Reconstructed" line is replaced
with the date the owner confirmed it. After that it is immutable like any
other.

| ADR | Decision | Dates from | Status |
|---|---|---|---|
| [ADR-0001](ADR-0001-agents-build-under-checked-guardrails.md) | Agents build this repository under checked guardrails | 2026-12-09 | Accepted |
| [ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md) | The server owns all provider traffic and all history, and clients are thin caches | 2026-04-27 | Accepted, in force, unread |
| [ADR-0003](ADR-0003-one-go-binary-and-one-postgres.md) | Psmith runs as one Go server process against one Postgres, with no broker and no workflow engine | 2026-04-27 | Accepted, in force, unread |
| [ADR-0004](ADR-0004-stream-runs-are-durable-chunks-in-a-table.md) | A stream run is a row in stream_runs and its output is sequence-numbered rows in stream_chunks | 2026-04-27 | Accepted, in force, unread |
| [ADR-0005](ADR-0005-connectrpc-with-a-message-pair-per-rpc.md) | The API is ConnectRPC over h2c, and every RPC has its own request and response message | 2026-04-27 | Accepted, in force, unread |
| [ADR-0006](ADR-0006-vendor-sdks-behind-our-own-provider-interface.md) | Each driver talks to its vendor directly behind our own provider interface, with no multi-provider framework | 2026-04-27 | Accepted, in force, unread |
| [ADR-0007](ADR-0007-postgres-through-pgx-and-sqlc-with-goose-migrations.md) | Postgres is reached through pgx and sqlc-generated queries, with goose migrations and no ORM | 2026-04-27 | Accepted, in force, unread |
| [ADR-0008](ADR-0008-conversations-hold-contexts-that-hold-a-message-tree.md) | A conversation holds contexts, and each context holds a tree of messages | 2026-04-27 | Accepted, in force, unread |
| [ADR-0009](ADR-0009-profiles-inherit-from-a-single-parent.md) | Profiles inherit from a single parent | 2026-04-27 | Accepted, in force, unread |
| [ADR-0010](ADR-0010-plugins-are-compiled-in-go-with-opt-in-interfaces.md) | Plugins are compiled-in Go with opt-in interfaces | 2026-04-27 | Accepted, in force, unread |
| [ADR-0011](ADR-0011-message-bodies-are-plaintext-and-credentials-are-encrypted.md) | Message bodies are plaintext and credentials are encrypted | 2026-05-05 | Accepted, in force, unread |
| [ADR-0012](ADR-0012-model-metadata-is-a-live-catalog-and-a-per-user-snapshot.md) | Model metadata is a live catalog and a per-user snapshot | 2026-04-30 | Accepted, in force, unread |
| [ADR-0013](ADR-0013-a-harness-conversation-is-bound-to-its-provider.md) | A harness conversation is bound to its provider | 2026-08-20 | Accepted, in force, unread |
| [ADR-0014](ADR-0014-compression-is-a-reviewed-summary-then-a-new-context.md) | Compression is a reviewed summary, then a new context | 2026-04-27 | Accepted, in force, unread |
| [ADR-0015](ADR-0015-tools-loop-on-the-server-and-device-tools-run-on-the-client.md) | Tools loop on the server and device tools run on the client | 2026-06-07 | Accepted, in force, unread |
| [ADR-0016](ADR-0016-every-row-has-an-owner-and-nothing-is-shared.md) | Every row has an owner and nothing is shared | 2026-04-27 | Accepted, in force, unread |
| [ADR-0017](ADR-0017-ios-is-the-reference-client-and-shared-code-lives-in-psmithkit.md) | iOS is the reference client and shared code lives in PsmithKit | 2026-06-13 | Accepted, in force, unread |
| [ADR-0018](ADR-0018-the-web-client-is-server-rendered-inside-psmithd.md) | The web client is server-rendered inside psmithd | 2026-06-15 | Accepted, in force, unread |
| [ADR-0019](ADR-0019-tests-run-against-real-postgres-and-a-live-server.md) | Tests run against real Postgres and a live server | 2026-04-27 | Accepted, in force, unread |
| [ADR-0020](ADR-0020-expiring-blocks-are-stripped-by-cache-cost-behind-a-plugin.md) | Expiring blocks are stripped by cache cost, behind a plugin | 2026-12-09 | Accepted, in force, unread |
| [ADR-0021](ADR-0021-project-skills-live-in-the-repository.md) | Project skills live in the repository | 2026-07-28 | Accepted, in force, unread |
| [ADR-0022](ADR-0022-the-wire-prefix-is-byte-stable-across-turns.md) | The wire prefix is byte-stable across turns | 2026-05-02 | Accepted, in force, unread |
| [ADR-0023](ADR-0023-enabled-models-prices-follow-the-catalog.md) | Enabled models' prices follow the catalog | 2026-12-10 | Accepted |
| [ADR-0024](ADR-0024-the-project-is-source-available-under-the-functional-source-license.md) | The project is source-available under the Functional Source License | 2026-12-10 | Accepted |

## In force with no record yet

Decisions the reconstruction found in the sources that the list above does
not cover. Each is described in the document named. A record is written when
the area is next touched ([decision 33](../../plan/open-decisions.md)).

- Call settings resolve per field through four layers: conversation, profile,
  model, provider. A model's constraints can lock a setting.
  [data-model.md](../../design/data-model.md)
- Thinking is one effort level, translated per driver, never a token budget.
  [providers.md](../../design/providers.md)
- A harness turn forks every time, and the session handle lives on the
  assistant row. Harness drivers pin the sandbox to read-only and approval to
  never. [providers.md](../../design/providers.md)
- Capability probing is additive only, started by the user, and dry-run
  first. [providers.md](../../design/providers.md)
- The Claude Code and Codex clients are written in this repository
  (`claudesdk/`, `codexsdk/`), not taken from community packages.
- A send retries only until the first chunk. A failure mid-stream is never
  retried. The first-chunk and idle timeouts are five minutes.
  [streaming.md](../../design/streaming.md)
- One run in flight per conversation, and every mutating RPC is refused while
  it runs. [streaming.md](../../design/streaming.md)
- Account events are a hint channel with no replay.
  [auth-and-users.md](../../design/auth-and-users.md)
- Cache impact is measured from prefix hashes on each run, not declared by
  plugins. [history-builder.md](../../design/history-builder.md)
- Session tokens are opaque and stored as SHA-256 hashes, not JWTs. A row
  that belongs to someone else reads as not found.
  [auth-and-users.md](../../design/auth-and-users.md)
- A profile bundle never carries a credential, and import never overwrites.
  [profile-sharing.md](../../design/profile-sharing.md)
- MCP servers are registered once per user and attached to a profile by
  reference, strict at attach and lenient at build.
  [plugins.md](../../design/plugins.md)
- Psmith exposes itself as an MCP server, and a seeded profile drives it in
  process. [tools.md](../../design/tools.md)
- Plugin config forms come from a fixed field vocabulary. A plugin never
  ships its own client editor. [plugins.md](../../design/plugins.md)
- Files are content-addressed on local disk, deduplicated per user, and
  served through short-lived signed URLs.
  [non-rpc-endpoints.md](../../api/non-rpc-endpoints.md)
- Schema conventions: `TEXT` with a `CHECK` in place of an enum, no triggers,
  cascade on ownership edges and set-null on audit edges.
  [database.md](../../schema/database.md)
- Sparse updates use optional fields plus `clear_fields` on every Update
  RPC. [api/overview.md](../../api/overview.md)
- Every build carries its commit hash and reports it through `Probe`.
  [building-and-codegen.md](../../operations/building-and-codegen.md)
- UI is built to named boards on a design canvas, with a light twin of each.
  [ios-redesign/plan.md](../../clients/ios-redesign/plan.md),
  [web-redesign/plan.md](../../clients/web-redesign/plan.md)
