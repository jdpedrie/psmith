# Test-Driven Development Policy

TDD is mandatory in this repository. This is not a preference; it is the
mechanism by which AI-written code stays honest. A test written before the
code is a specification; a test written after is a rationalization.

## The cycle

```
RED    write the smallest test that fails for the right reason
       run it; confirm it fails; confirm the failure message is the one you expect
GREEN  write the least code that makes it pass
       run it; confirm it passes; run the package's full test set
REFACTOR
       clean up with tests green; no behavior change
COMMIT one task, one commit
```

The RED step's "run it and confirm it fails" is not optional. A test that
passes before the implementation exists is testing nothing. Agents paste the
failing output into their task report.

## What "test first" means per layer

Psmith's layers, in the order a feature passes through them
([the vertical-slice skill](../../.agents/skills/psmith-vertical-slice/SKILL.md)).
A row is added as each new layer appears.

| Layer | Test first means |
|---|---|
| Pure Go logic (parsing, pricing, the strip rule, merges) | A table-driven test with stdlib `testing`. No testify. |
| A service over Postgres (`server/<package>`) | A test against a real database through `server/testutil` (pgtestdb: a fresh migrated database per test) that goes through the production code path and asserts on read-back. Never a mocked store. |
| An RPC or HTTP handler | A test through the real handler with a caller identity. Every mutating RPC has cases for: unauthenticated, another user's row, a malformed id, the happy path, and the database state after a refusal. |
| A chokepoint (the auth interceptor, ownership checks, secret redaction) | A test that enumerates every path the chokepoint guards and fails when a new one is unmapped. |
| A provider driver | An `httptest` server that asserts the exact request (path, headers, JSON body) and feeds back canned responses, error statuses and malformed streams included. Never the live API. |
| Anything that calls a model | `fakellm`, scripted. A real provider is used only by a probe the owner approved the spend for. |
| A plugin | Its own package tests, and `plugins/all` for the registration. A `ToolProvider` is tested against `httptest`. |
| A schema migration | The pgtestdb migrator applies every migration to every test database. A migration that rewrites data gets its own test of before and after. |
| The web client (`server/web`) | A handler test that asserts status, redirect and HX headers, the HTML that matters and the database state. A browser test only where JavaScript carries the behavior. |
| A `PsmithKit` repository or view model (Layer 1) | A Swift test that drives the public method against a freshly spawned local `psmithd` (`TestPsmithdServer`, `Fixtures`, `FakeProvider`). |
| A SwiftUI or AppKit view (Layer 2) | A snapshot test of each state that matters. A view that takes input also gets tests driven with real events through an offscreen window, each confirmed to fail on the broken code. |
| An entry point (`cmd/*`) | `main` is a shim over a `run` function. The test calls `run` with its arguments, writers and a context, against pgtestdb and `httptest`. |

[`docs/testing-plan.md`](../testing-plan.md) has the Swift harness and the
inventory of what each layer covers.

## Exemptions (exhaustive)

1. **Generated code**: not tested directly; the generator's inputs are.
2. **The `main` shim itself**: the few lines that build a context and call
   `run`, and the `os.Exit` after it.
3. **Spikes**: throwaway code written to answer a question. It lives on a
   branch that is never merged, or under `scratch/`, which is git-ignored.

Nothing else is exempt. "It is just a config struct" is not an exemption; a
config struct has a test that loads it from a fixture environment.

## Conventions that hold in any language

- **Time and randomness are injected.** Production code asks a clock it was
  given; tests swap it. Never sleep to wait for a condition: poll with a
  short interval and a deadline, or wait on a signal.
- **No network beyond this machine.** HTTP dependencies are `httptest`
  servers; a model is `fakellm`. The one live dependency is the test Postgres
  on port 5433, by decision
  ([ADR-0019](../architecture/decisions/ADR-0019-tests-run-against-real-postgres-and-a-live-server.md)).
- **Tests that need more than that always compile and skip at runtime.** No
  build tag or separate directory that hides them from the linter and the
  type checker. The iOS end-to-end tests check for their server and skip
  without it.
- **No shared state between tests.** A fresh database or namespace per test
  rather than truncation between them. The suite runs in shuffled order.
- **A test asserts behavior, not the implementation's incidental structure.**
- **A test that needs a repository path asks for the root**, never
  `../../..`: a relative hop encodes the package's depth, so moving the
  package breaks a test that has nothing to do with the move.

Language-specific conventions (naming, table shape, assertion library) belong
in a stack skill under `.agents/skills/`, written when the patterns settle.

## CI gates

There is no hosted CI ([decision 4](../plan/open-decisions.md)). `make ci`
is the gate, run on this machine before a merge. The `ci` target in the
Makefile is the list, and it fails fast:

1. `make lint`: gofmt, `buf lint`, `go vet`
2. `make secrets-scan`: gitleaks over the full history
3. `make no-todo`: no untracked work markers
4. `make test`: the full Go suite
5. `make swift-test`: Layer 1 against a live `psmithd`, then the Mac
   snapshot and event tests
6. `make coverage`: 100% on the coverage-critical list
7. `make test-tools`: the repository's own checkers
8. `make docs-check`: the documentation and planning contract

A change does not merge with any of these red.

Two suites sit outside `make ci` because they need the iOS simulator: the
iOS app's tests and `make ios-e2e`. A branch that changes the iOS app or
anything it renders runs them before it merges.

## Impacted-test runs

Locally, per change, run `make test-impacted` rather than the full suite. It
runs:

- the Go packages the change touches,
- the Go packages that depend on them,
- always, the cross-cutting contract suites: `plugins/all` (every plugin is
  registered) and `pluginapi` (the contract imports no service package),
- the Swift Layer 1 suite when anything under `clients/` changed, and the Mac
  suite when the Mac app or a shared view changed.

A change to the wire contract or the schema (`proto/`, `db/`), the module, or
a file the mapping cannot classify runs everything instead of guessing: a gap
in the mapping is not evidence there is nothing to test. This is a local
shortcut only. `make ci` runs before merging to `master`.

## Coverage

Coverage is reported, not gated, with one exception: the entries in
[`coverage-critical.txt`](coverage-critical.txt) stay at **100% line
coverage**, enforced by `make coverage`. Those are the places where a missed
branch is a security or money bug.

The gate runs the entry's own package tests, which here may use the test
Postgres. It does not count coverage that only another package's tests
provide: the code that would be silently wrong has to be proven by the tests
that sit beside it. An entry that does not exist yet is reported as pending,
so the list can name a destination before the work reaches it.

Everything else is reported. The 2026-12-09 coverage pass measured
hand-written Go at 96.6% of statements, up from 71.9%. Generated code
(`gen/`, `*_templ.go`, `*.sql.go`, `*.pb.go`) is not counted.
