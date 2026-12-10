# ADR-0007: Postgres is reached through pgx and sqlc-generated queries, with goose migrations and no ORM

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from docs/schema/database.md, docs/operations/building-and-codegen.md, docs/architecture.md at commit ba402ee, sqlc.yaml, db/, cmd/psmith/install.go and commits 906bba6 and fcaf81c by an agent, from decisions already in force. The owner has not yet read this record.

## Context

One Postgres holds everything
([ADR-0003](ADR-0003-one-go-binary-and-one-postgres.md)). The schema carries
real weight: a message tree, per-run chunk logs, CHECK-constrained
vocabularies, a vector column. We want to write SQL and get typed Go, and
we want the schema's history in files that the binary can apply by itself.

The first commit states the choice in one line (`docs/architecture.md` at
`ba402ee`): "`pgx` directly, with `sqlc` for query codegen. No ORM."

## Decision

1. The driver is `pgx/v5` with one `pgxpool`, built in
   `cmd/psmithd/main.go`.
2. Queries are SQL files in `db/queries/`. `make sqlc` runs `sqlc generate`
   and writes package `store` into `server/store`, with a `Querier`
   interface and pointers for nullable columns (`sqlc.yaml`). The generated
   files are checked in and never edited by hand.
3. The schema is the goose migrations in `db/migrations/`, numbered `00001`
   to `00060` today. sqlc reads its schema from the same directory, so a
   query that does not match the migrations fails at generation.
4. `db/migrations.go` embeds the migrations. `psmith install`
   (`cmd/psmith/install.go`, since commit `906bba6`, 2026-05-04) applies
   them with the goose library. The Docker entrypoint runs it on every
   start. The dev loop uses the `goose` CLI through `make migrate-up` and
   `make migrate-down`.
5. There is no ORM and no query builder. A new query is a new SQL file
   entry and a regenerate.
6. Schema conventions hold across all 60 migrations: an enumeration is
   `TEXT` with a `CHECK`, never a native `ENUM`. There are no triggers.
   Application code sets `updated_at`. IDs are UUIDs minted by the
   application, except `cost_events.id`.
7. Embeddings live in Postgres through pgvector, in `messages.embedding`
   (since commit `fcaf81c`, 2026-06-06). sqlc maps `vector` to
   `pgvector-go`. No migration installs the extension, because it is
   untrusted and a non-superuser cannot create it. `psmith install` creates
   it as a preflight, and the test harness needs it in `template1`.

## Alternatives considered

The sources record no alternative that was weighed for the driver, the
query layer or the migration tool. "No ORM" is stated without an argument.
Two smaller choices do carry reasons:

- Native `ENUM` types. [database.md](../../schema/database.md) rejects them
  "to keep schema evolution painless".
- A separate vector store. Not discussed. The likely reason is ADR-0003:
  one stateful dependency.

## Consequences

- SQL is reviewed as SQL. A column rename breaks generation, not
  production.
- Every query costs a regenerate, and the generated diff rides in the same
  commit.
- Tests run against real Postgres with the same migrations
  ([ADR-0019](ADR-0019-tests-run-against-real-postgres-and-a-live-server.md)).
- A Docker deploy of a new build migrates the database. There is no
  separate step to forget.
- Forbidden: a hand edit in `server/store`, SQL built by string
  concatenation in a service, a native `ENUM`, a trigger, and a schema
  change outside `db/migrations/`.
- The generated files carry a "DO NOT EDIT" header. Nothing else enforces
  point 2: no check regenerates `server/store` and compares it with what is
  committed. Nothing enforces point 6.
- The `sqlc`, `goose` and `buf` CLIs come from `PATH`. The `Makefile` pins
  no version for them. The goose library is pinned in `go.mod` (v3.22.1).

## Reversal

Swapping the query layer means rewriting 24 query files and every call
site of `store.Queries`. Swapping the migration tool means re-baselining 60
migrations and the embedded installer. Evidence that would justify either:
queries whose shape is only known at run time become common enough that
static SQL fights us, or pgvector's exact scan becomes the search
bottleneck and a dedicated index or store is the only fix. See
[building-and-codegen.md](../../operations/building-and-codegen.md) for
the commands.
