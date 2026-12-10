# ADR-0012: Model metadata is a live catalog and a per-user snapshot

**Status:** Accepted · **Date:** 2026-04-30 · **Owner:** John Pedrie

Reconstructed 2026-12-09 from `docs/design/providers.md`, `docs/design/overview.md`, `server/modelmeta/`, `server/modelproviders/`, `db/migrations/00001_initial.sql`, `db/migrations/00017_drop_catalog_tables.sql`, the deleted `docs/architecture.md` (at `ba402ee`) and commits `8cf4d46`, `d666a01`, `c748ba8` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

We need two things from model metadata. Discovery needs a current list of what a
provider offers, with context window, capabilities and prices. A turn needs stable
numbers to cost against and a capability set to gate on. Those pull in opposite
directions: one wants fresh, the other wants fixed.

[models.dev](https://models.dev) is the source. The first design (2026-04-27) mirrored
it into two tables, `catalog_models` and `catalog_model_providers`, with a synchronous
fetch at startup, a 24h `time.Ticker` and an upsert. Three days later commit `8cf4d46`
replaced that with an in-memory catalog and commit `d666a01` dropped the tables. The
snapshot half (`user_models` not keyed to the catalog) has been there since the first
commit.

## Decision

1. The catalog is `modelmeta.LiveCatalog` in `server/modelmeta/live.go`: an in-memory
   map filled from `https://models.dev/api.json` on first lookup. There is no catalog
   table (migration `00017_drop_catalog_tables.sql`).
2. There is no refresh goroutine and no ticker. A snapshot older than 12 hours is
   refreshed in-line by the next lookup while concurrent callers read the stale copy. A
   failed refresh serves stale and backs off five minutes. `RefreshModelCatalog` forces
   a fetch and `GetCatalogStatus` reports the last one.
3. Drivers and the model-providers service reach the catalog only through the
   `modelmeta.Catalog` interface, handed in as `providers.Deps.Catalog`.
4. Enabling a model copies its metadata into a `user_models` row: display name, context
   window, max output, the four prices per million tokens (input, output, cache read,
   cache write), modalities, capabilities and default settings. The row has no foreign
   key to any catalog.
5. `metadata_source` records where the copy came from: `catalog`, `driver` or `manual`.
   `AddManualModel` creates a row from numbers the user types, for a model no listing
   knows.
6. The user owns the snapshot. `UpdateUserModel` edits any of it, prices included. The
   catalog never rewrites an enabled model. The only way to take new catalog values is
   the explicit `RefreshUserModelMetadata`.
7. Cost, capability gating and the model picker read `user_models`, never the catalog
   (`server/stream/consume.go`, `server/conversations/capabilities.go`).

## Alternatives considered

- Catalog tables refreshed on a ticker. This shipped first and lasted three days. The
  commits record what changed and not why. The likely reason is that the tables held
  nothing a restart could not refetch, since every number a turn needs already lives in
  `user_models`, and they cost a startup fetch, a goroutine, an env var and two sqlc
  query sets.
- Fetch once per process and never again. This was the behaviour from 2026-04-30 to
  2026-07-07. Commit `c748ba8` added the 12h max age because "a long-running psmithd
  served its launch-day model list forever".
- A foreign key from `user_models` to the catalog, reading live values. The original
  `docs/architecture.md` rejects it: catalog rows "can come and go without breaking user
  setups", "pricing changes don't surprise users", hand edits stick, and manual models
  "work on the same code path".

## Consequences

- A cold start needs no network. The first discovery call pays the fetch. A turn never
  does, because it reads the snapshot.
- An upstream price change does not reach an enabled model. Costs stay consistent with
  what the user saw, and they go stale until the user refreshes or edits the row.
  Nothing tells the user a snapshot has drifted.
- A wrong catalog entry is fixed locally by editing the row. That is the point of point
  6, and it is why capability probing only ever adds flags
  ([providers.md](../../design/providers.md)).
- models.dev being down degrades discovery to the stale copy, or to live driver
  discovery on the whitelisted types (`liveUnionTypes`, Anthropic today). It does not
  stop a send.
- Each `psmithd` process holds its own copy of the catalog. That is fine for one binary
  ([ADR-0003](ADR-0003-one-go-binary-and-one-postgres.md)).
- `server/modelmeta/live_test.go` holds points 1 and 2, including
  `TestLiveCatalog_StaleSnapshot_Refetches`. The missing foreign key in
  `00001_initial.sql` holds point 4. Nothing enforces point 7: a new code path that
  prices a turn from the catalog compiles and passes.

## Reversal

Bringing the tables back means recreating the `00001` shape (the Down migration of
`00017` already does), a `DBCatalog` behind the same `Catalog` interface, and a refresh
job. The interface was kept so that swap touches one constructor in `cmd/psmithd`.
Evidence that would justify it: more than one server process, or a need to query catalog
data in SQL. Reversing the snapshot half is a different and larger change. It would make
cost depend on a live fetch and break manual models, and we see no case for it.
