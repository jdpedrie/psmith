# Model price refresh: Implementation Plan (ws-01)

**Goal:** enabled models' prices follow the catalog, and a change to one shows as a dismissable note on each client's home screen.
**Architecture:** a `PriceRefresher` in `server/modelproviders` started by `cmd/psmithd`, reading `server/modelmeta`'s catalog and writing `user_models` and a new `model_price_changes` table. Two RPCs on `ModelProvidersService`. A repository method pair and a small model in `PsmithKit`, one shared note view in `PsmithUI`, and its placement in the iOS chats list, the Mac conversation list and the web home.
**Tech stack:** Go 1.25.5, pgx and sqlc, goose, ConnectRPC, SwiftUI, templ.
**Spec:** [ADR-0023](../../architecture/decisions/ADR-0023-enabled-models-prices-follow-the-catalog.md); specification §2 (the server is the source of truth); [providers.md](../../design/providers.md).
**Milestone:** none. The project has no milestones.
**Estimate:** server half a day, clients half a day. The three client placements can run concurrently once the Kit model exists.

## Global Constraints

- Test first. Database code is tested against Postgres through `server/testutil`.
- Every RPC has its own request and response message.
- Generated code is regenerated, never edited: `make proto`, `make sqlc`, `make web-generate`.
- The refresh is a job inside `psmithd`, not a command ([operations are jobs](../../guardrails/operations-are-jobs.md)).
- Ownership goes through the chokepoint the service already has: `loadOwnedProvider` for a model, and `user_id` on every `model_price_changes` query.
- The note is built to the board the owner accepted on 2026-12-10: the outlined banner the conversation screen already uses, a tag icon, the model's name, one line per changed price, a dismiss button. Nothing else is added.
- Decisions 35 to 38 in [the register](../open-decisions.md), all resolved.

## Outbound interfaces

- Table `model_price_changes` and column `user_models.pricing_edited_at` (migration 00061).
- `ModelProvidersService.ListModelPriceChanges` and `DismissModelPriceChange`.
- `server_settings` key `price_refresh_last_run`.
- Config `PSMITH_PRICE_REFRESH_INTERVAL`.

## Docs this workstream must produce

- [providers.md](../../design/providers.md): the refresher, the edited stamp, the change rows.
- [database.md](../../schema/database.md): the table and the column.
- The API and configuration references, and [interfaces.md](../interfaces.md).

---
## Phase A

### Task 1: Schema and queries — **done** 2026-12-10

**Files:** `db/migrations/00061_model_price_refresh.sql`, `db/queries/user_models.sql`, `db/queries/model_price_changes.sql`, `server/store/` (generated).
**Acceptance:** the migration applies and reverses; queries list refreshable rows across users, write a row's four prices, stamp and clear `pricing_edited_at`, and upsert, list and dismiss a change by user.

### Task 2: The refresher — **done** 2026-12-10

**Files:** `server/modelproviders/pricerefresh.go`, its test, `cmd/psmithd/main.go`.
**Acceptance, each a test against Postgres with a fake catalog:** a changed price is written and recorded; an unchanged one writes nothing; a hand-edited row, a manual row, a driver row and a disabled row are skipped; a model the catalog lacks is skipped; a catalog failure changes nothing and is reported; a second change keeps the first old price; a price back at its start removes the note; another user's rows are theirs.

### Task 3: RPCs and the edited stamp — **done** 2026-12-10

**Files:** `proto/psmith/v1/model_providers.proto`, `server/modelproviders/service.go`, tests.
**Acceptance:** list returns only the caller's undismissed changes; dismiss clears one and refuses another user's; `UpdateUserModel` stamps a price edit and not a name edit; `RefreshUserModelMetadata` clears the stamp.

### Task 4: PsmithKit — **done** 2026-12-10

**Files:** `clients/PsmithSwift/Sources/PsmithKit/Repository/`, a `ModelPriceChangesModel`, Layer 1 tests against a live `psmithd`.

### Task 5: The note on iOS — **done** 2026-12-10

**Files:** `PriceChangeNote` in `clients/psmithd-ios/PsmithiOS/Chats/ChatsRoot.swift`, `AppModel.priceChanges`, the foreground load in `RootView.swift`, four tests in `ChatsRootFakeTests`.
**Built to:** the board the owner accepted on 2026-12-10. The notes sit above the first conversation, under the filter chips.
**Evidence:** `go test ./... -count=1` 76 packages ok; `swift test --filter ModelPriceChange` 6 tests pass against a live server; `ChatsRootFakeTests` 6 tests pass in the simulator, and the two dismissal tests fail with the button's action removed.

### Task 6: The note on the Mac and the web — **done** 2026-12-10

The owner asked for both on 2026-12-10 ("ok, do the mac and web price change") after seeing the iOS board. Each is the iOS note in its client's own note style, at the top of the list column where that client's offline note already sits. Neither has its own board; the renders were shown to the owner afterwards.

**Mac:** `PriceChangeNote` in `clients/psmithd-mac/PsmithMac/ConversationListView.swift`, above the search field; loaded with the list and when the app becomes active. Four tests in `ConversationListTests`, one with a snapshot.
**Web:** `server/web/price_note.go`, `priceNote` in `shell.templ`, `POST /price-changes/{id}/dismiss`. The dismiss swaps the list column in place with htmx and is a plain form post without it. Handler tests in `price_note_test.go` and a browser test, `TestBrowser_PriceNoteDismissesInPlace`.
**Wording:** `priceLines` in Go mirrors `PsmithModelPriceChange.lines` in PsmithKit; both have the same table of cases.

## Self-review

| Requirement | Task |
|---|---|
| Prices refreshed periodically | 1, 2 |
| A change to an active model is recorded | 2 |
| A dismissable note on the home screen at next open | 3, 4, 5, 6 |
| A hand-set price is left alone | 2, 3 |
