# ADR-0003: Psmith runs as one Go server process against one Postgres, with no broker and no workflow engine

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from docs/design/overview.md, docs/server-assessment.md, docs/operations/installation.md, docs/architecture.md at commit ba402ee, go.mod and cmd/psmithd/main.go by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Psmith is a personal project that one person runs and uses every day. The
first commit says what that buys (`docs/architecture.md` at `ba402ee`):
"Self-hosted personal-use means we optimize for operational simplicity
(single Postgres, no Temporal) over runtime extensibility".

The hard problem is token durability plus client reconnection
([ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md)). A
table and a goroutine solve it
([ADR-0004](ADR-0004-stream-runs-are-durable-chunks-in-a-table.md)). Nothing
else in the system needs more machinery than that.

## Decision

1. `cmd/psmithd` is the whole server. The ConnectRPC services, the web
   client, the stream supervisor, the embeddings worker and the chunk
   cleanup loop are goroutines in one process, wired in
   `cmd/psmithd/main.go`.
2. `cmd/psmith` is an operator CLI (`install`, `useradd`, `genkey`). It is
   not a second service.
3. One Postgres with pgvector is the only stateful dependency. `go.mod`
   names no broker, queue, cache or workflow client. File bytes live on
   local disk under `PSMITH_DATA_DIR`.
4. Coordination between requests is in-process memory: the stream broker in
   `server/stream`, the account event bus in `server/events`, and the
   elicitation and device-tool waits in `server/conversations`. We do not
   use Postgres LISTEN/NOTIFY.
5. There is no workflow engine. A run that was in flight when the process
   died is marked `interrupted` at the next boot
   (`Supervisor.RecoverInterrupted`) and the user retries.
6. Horizontal scale is not a goal. One `psmithd` serves one database. The
   pool is one `pgxpool` with `MaxConns` 25, overridable with
   `PSMITH_DB_MAX_CONNS`.
7. Harness drivers start `claude` and `codex` as child processes of
   `psmithd`. They are subprocesses of the one server, not services.

## Alternatives considered

- Temporal. Rejected in the first commit and again in
  [overview.md](../../design/overview.md). A workflow engine resumes
  execution on another worker, but the provider stream is a socket bound to
  the live process, and no engine revives a dead socket.
  `docs/architecture.md` at `ba402ee`: "Adopting Temporal would add a
  Temporal cluster's worth of operational burden to do a job a goroutine and
  a table already do."
- Postgres LISTEN/NOTIFY for the live tail. The same document rules it out
  because the deployment is a single process.
- Kubernetes and a message broker. overview.md lists both as absent. The
  sources record no argument beyond operational simplicity.

## Consequences

- Install is two containers or one binary and a DSN
  ([installation.md](../../operations/installation.md)).
- A change to the server is a recompile and a restart. A restart interrupts
  every run in flight.
- Load problems get fixed inside this shape.
  [The server assessment](../../server-assessment.md) of 2026-08-11 found
  seven, mostly in the send path and the stream writer. All seven are
  fixed, none with a new component: one insert per chunk flush, an
  explicit pool size, a request-scoped profile cache.
- A second `psmithd` on the same database is unsafe. Its boot marks the
  first one's running runs `interrupted` (`MarkRunningAsInterrupted` has no
  owner scope), and a subscriber on one process never sees the other's live
  chunks.
- Forbidden: adding a broker, a cache server or a workflow engine as a
  dependency, and any feature that needs two server processes to agree.
- Nothing enforces this. No check reads `go.mod` for new infrastructure.

## Reversal

Running more than one server means moving the stream broker, the event bus
and the elicitation and device-tool waits out of process memory, scoping
interrupted-run recovery to the instance that owned the run, and moving
file bytes off local disk. Evidence that would justify it: Psmith serves
enough users that one process runs out of headroom, or it grows multi-step
agent orchestration with steps that resume independently across processes,
which is the condition overview.md names for revisiting a workflow engine.
