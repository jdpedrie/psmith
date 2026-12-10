# ADR-0019: Tests run against real Postgres and a live server

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from `docs/testing-plan.md`, `docs/operations/building-and-codegen.md`, `docs/operations/fakellm.md`, `CLAUDE.md`, `server/testutil/`, `fakellm/`, `clients/PsmithSwift/Tests/`, the `swift-test` targets in `Makefile`, and commits `ba402ee`, `b6f9e35`, `fcaf81c` and `b8571f1` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

The bugs that cost us time were at the seams: a query that compiles and
returns the wrong rows, a save that doesn't save, a view that looks right in
a still and breaks when typed into. A mock at the seam hides exactly those.
[testing-plan.md](../../testing-plan.md) says where the pain was: "Every
regression we've eaten in this codebase has been on the client side". On
interactive views it says they broke "three times in a row in the composer
alone, and none of it shows in a still image."

The rule for database code is in the first commit's `CLAUDE.md` (`ba402ee`,
2026-04-27): "DB code gets pgtestdb." The Swift layers arrived on 2026-04-30
(`b6f9e35`), and the first event tests on 2026-11-06 (`b8571f1`).

## Decision

1. Go code that touches Postgres is tested against real Postgres through
   `testutil.Pool(t)` in `server/testutil/testdb.go`. Each test gets its own
   database, migrated by goose from `db/migrations/`, through
   [pgtestdb](https://github.com/peterldowns/pgtestdb). `go.mod` carries no
   mock library.
2. The test instance is the `clark-postgres` container
   (`pgvector/pgvector:pg16`) on port 5433, credentials `clark:clark`. The
   `PGTESTDB_*` variables override it.
3. The `vector` extension is installed once in `template1`. pgtestdb clones
   from `template1`, and a test database can't create an untrusted extension
   itself.
4. Go tests fake the provider, not the driver. `fakellm` is an
   `httptest.Server` that speaks Anthropic Messages, OpenAI Chat and OpenAI
   Responses. A test runs the real SDK, driver, supervisor and database
   against it.
5. Swift Layer 1 drives every public PsmithKit repository and view model
   method against a real psmithd. `TestPsmithdServer`
   (`clients/PsmithSwift/Tests/Harness/`) builds `bin/psmithd-test`, starts
   it on an ephemeral port with its own database, and drops the database at
   exit. Its provider is `FakeProvider`, an OpenAI-compatible HTTP listener
   in the test process.
6. Swift Layer 2 is snapshot tests of views against committed baselines
   (`clients/psmithd-mac/Tests/PsmithMacSnapshotTests/`,
   `clients/psmithd-ios/PsmithiOSSnapshotTests/`).
7. A view that takes input also gets an event test. It hosts the view in an
   offscreen window and drives it with real mouse and key events, then
   asserts on frames and state. A snapshot alone is not enough.
8. Pure functions get plain unit tests. A unit test of pure logic may hand
   it a small hand-written fake of a narrow interface. The history builder's
   tests do (`fakeQueries`), because the builder is a pure function (see
   [ADR-0022](ADR-0022-the-wire-prefix-is-byte-stable-across-turns.md)). A
   fake never stands in for the database in a test of what a query returns.

## Alternatives considered

- Mocking the database behind the store interface everywhere. The sources
  record no argument against it. They state the rule. The likely reason is
  that the sqlc queries are where the bugs are, and a mock doesn't run them.
- Snapshots as the only UI layer. The 2026-04-30 plan had two layers and no
  event tests. `testing-plan.md` records why that changed: a snapshot with a
  preset draft "passes with the text container stuck at a stale width; these
  fail."
- XCUITest end to end. Deferred in `testing-plan.md` (appendix, "deferred to
  Layer 3") because it needs a parallel Xcode project.

## Consequences

- A test that passes ran the real SQL, the real migrations and the real wire
  parsing.
- Tests need Docker and the container before anything runs. Without `vector`
  in `template1`, every migrated test database fails at migration 00034
  ([building-and-codegen.md](../../operations/building-and-codegen.md)).
- Layer 1 needs the Go toolchain to test Swift.
- Layer 2 runs with `--no-parallel` and takes about four minutes. Event
  tests that drive offscreen windows side by side interfere.
- Snapshots don't capture Liquid Glass or Metal effects. Baselines record
  text and layout only.
- A mock library, and a fake database under code whose job is SQL, are
  forbidden. Nothing enforces that. `make ci` runs `test` and `swift-test`,
  and `CLAUDE.md` says "Don't merge a vertical slice without tests", but no
  check rejects a mock or a view with no event test.

## Reversal

Dropping real Postgres would mean writing a fake for every sqlc query and
trusting it. Only a suite too slow to run would justify that, and pgtestdb's
template clone keeps a fresh database cheap. Dropping the live-server layer
would be justified if a contract test generated from the protos caught the
same class of bug. We have no such test.
