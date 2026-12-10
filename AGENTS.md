# AGENTS.md

Guidance for AI agents (and humans) working in this repository. `CLAUDE.md` is
a symlink to this file. Read this first, then `docs/guardrails/`, then the ADRs
in `docs/architecture/decisions/`. The project plan is `docs/plan/README.md`.

The owner of this repository is **John Pedrie**. "The owner" in every document
here means them. The owner's standing rules for every agent (production, git,
secrets, spend, how to work with them) are in
`docs/guardrails/standing-rules.md`, loaded here:
@docs/guardrails/standing-rules.md

## What this repository is

Psmith is a self-hosted AI chat orchestrator. One Go server, `psmithd`, owns
every conversation, every provider credential and every byte of model output,
and stores it in one Postgres. Clients are thin: an iOS app (the reference
client, used daily), a Mac app, and a web client served by the server itself.
They render state and send commands, and can disconnect at any moment without
losing a reply. It is a personal project for one developer, built for one
person using it every day.

The specification is [`docs/architecture/README.md`](docs/architecture/README.md).
The design, one document per subsystem, starts at
[`docs/design/overview.md`](docs/design/overview.md). Read the overview before
working here.

## Non-negotiables (read twice)

Each rule names the check that holds it. A rule with no check is a convention,
and conventions decay ([enforcement](docs/guardrails/enforcement.md)).

1. **TDD.** No production code without a failing test first.
   `docs/guardrails/tdd-policy.md`.
2. **Docs travel with code.** `docs/guardrails/documentation-policy.md`.
   Behavior changes, doc changes, same commit. Be **especially diligent when a
   plan changes**: a scope cut, a task done a different way, a decision that
   lands, a workstream paused or unpaused each update the workstream file, the
   status table in `docs/plan/README.md`, `open-decisions.md` and
   `interfaces.md` as applicable, in the same commit. The plan is what the
   next session believes; a plan that drifts is worse than no plan.
3. **Evidence, not claims.** Paste command output for every "passes". Work
   with "just the tests left" is not done
   (`docs/guardrails/definition-of-done.md`).
4. **Immutable names.** Anything another system, a stored row or a client
   depends on by name (wire names, schema columns, public API fields, plugin
   names, config keys) is listed in `docs/plan/interfaces.md`. Changing
   one is an ADR, not a refactor.
5. **Chokepoints, not conventions.** A rule that must hold everywhere
   (authentication, per-user ownership, secret redaction, cost arithmetic)
   lives in one place every path goes through, with a test that enumerates the
   paths. A handler that re-implements one by hand is a defect even when it is
   correct today.
6. **Failures are visible.** Never return an empty result on a failure. An
   expected, handled failure is reported in the result; an unexpected one
   stops loudly.
7. **No secrets in the repo, and an agent never sees a secret's value.**
   `gitleaks` runs in pre-commit and `make secrets-scan`.
8. **Every hop authenticated.** No new dependency without credentials, local
   development included.
9. **Pinned toolchain, one command contract.** Tool versions are pinned in
   the `Makefile`; every repository command is a Make target; hooks and
   documents call targets and never spell a command out themselves.
10. **Build output goes only to git-ignored directories** (`bin/`, `.bin/`,
    `clients/**/.build/`).
11. **Repeatable operations are automated jobs, not commands.** A backfill,
    sweep, refresh or rotation runs inside `psmithd`, retried and visible
    (the embeddings worker is the pattern), never as a command plus a runbook
    someone has to remember to read. `docs/guardrails/operations-are-jobs.md`.
12. **Readiness travels with what it depends on.** A change that gives the
    server something new it needs before it can work (a dependency,
    credential, migration, extension) adds that need to startup validation in
    the same change. A precondition that first fails when work starts is one
    startup should have caught.
13. **Use the cheapest check that gives enough confidence.** One package's
    tests over the whole suite, a fake over a live dependency. Check the
    machine's load before a heavy run. The full suite runs before a merge.

The project's own rules continue the numbering. Each names its decision record.

14. **Every RPC has its own request and response message.** Never return a
    domain message (`Profile`, `Conversation`) directly and never return
    `google.protobuf.Empty`. A no-data response is `message FooResponse {}`,
    so any response can grow a field without breaking the schema.
    `buf lint` (the STANDARD rules, in `make lint`) checks it, and fails
    today on the one RPC that breaks the rule and on one unprefixed enum
    ([decision 27](docs/plan/open-decisions.md)).
    [ADR-0005](docs/architecture/decisions/ADR-0005-connectrpc-with-a-message-pair-per-rpc.md).
15. **Generated code is never edited by hand.** `server/store/` comes from
    `db/queries/*.sql` (`make sqlc`), `gen/` and the Swift bindings from
    `proto/` (`make proto`), `server/web/*_templ.go` from the `.templ` files
    (`make web-generate`). Edit the source and regenerate. Generated files are
    committed. Nothing holds this yet.
    [ADR-0007](docs/architecture/decisions/ADR-0007-postgres-through-pgx-and-sqlc-with-goose-migrations.md).
16. **`context.Context` is a parameter.** Pass it down the call chain. Only an
    entry point (main, an RPC or HTTP handler, a CLI action) creates one.
    Calling `context.Background()` below that breaks cancellation and
    timeouts. Nothing holds this yet.
17. **Database code is tested against Postgres.** Use
    [`pgtestdb`](https://github.com/peterldowns/pgtestdb) through
    `server/testutil`: each test gets a fresh migrated database. Pure
    functions get pure unit tests. Code whose job is SQL is never tested
    against a mock. There is no mock library; a small hand-written fake of a
    narrow interface is fine for pure logic.
    [ADR-0019](docs/architecture/decisions/ADR-0019-tests-run-against-real-postgres-and-a-live-server.md).
18. **Swift changes carry two layers of tests.** Every new public method on a
    `PsmithKit` repository or view model gets a Layer 1 test against a fresh
    local `psmithd`. Every view that matters to the user gets a Layer 2
    snapshot test, and a view that takes input also gets tests driven with
    real events, confirmed to fail on the broken code.
    [`docs/testing-plan.md`](docs/testing-plan.md),
    [ADR-0019](docs/architecture/decisions/ADR-0019-tests-run-against-real-postgres-and-a-live-server.md).
19. **A feature goes through every layer, on both apps.** Proto, database,
    service, handler, PsmithKit, Mac, iOS, with the gate at each. Non-UI
    client code lives in `clients/PsmithSwift`, not in an app target. A
    surface that exists on one app gets its counterpart on the other.
    [ADR-0017](docs/architecture/decisions/ADR-0017-ios-is-the-reference-client-and-shared-code-lives-in-psmithkit.md).
20. **The wire prefix is byte-stable.** Two sends in a row build the same
    bytes for the history they share, or provider caches never hit. Nothing
    rewrites history by position. Anything that changes with time is decided
    once and recorded on the row. Two plugins still add a reminder to the
    newest user message only, which moves one message a turn; the record
    lists them.
    [ADR-0022](docs/architecture/decisions/ADR-0022-the-wire-prefix-is-byte-stable-across-turns.md).
21. **A plugin is a package under `plugins/<name>/`** that registers in
    `init()`, is imported by `plugins/all`, and opts into behavior through the
    interfaces in `pluginapi`. `pluginapi` imports no service package beyond
    a whitelist of two (`server/providers`, `server/modelmeta`). Held by
    `plugins/all/all_test.go` and `pluginapi/deps_test.go`.
    [ADR-0010](docs/architecture/decisions/ADR-0010-plugins-are-compiled-in-go-with-opt-in-interfaces.md).
22. **Skills are updated with the code they describe.** A change to layout,
    naming or a workflow a skill covers updates the skill in the same commit.
    [ADR-0021](docs/architecture/decisions/ADR-0021-project-skills-live-in-the-repository.md).

## Repo at a glance

```
AGENTS.md              this file; CLAUDE.md is a symlink to it
.agents/skills/        repo skills (listed below); .claude/skills is a symlink
cmd/                   entry points: psmithd (the server), psmith (operator CLI), dev tools
server/                the server, one package per concern
  conversations/       the send path, tool loop, compression, titles, cost forecast
  history/             builds the wire prefix from the message tree
  stream/, streamsvc/  the stream supervisor, durable chunks, subscribe and replay
  providers/           one driver per vendor behind our own interface
  store/               sqlc-generated queries; never hand-edited
  web/                 the web client: templ templates and htmx handlers
pluginapi/             the plugin contract; out-of-tree plugins compile against it
plugins/<name>/        one package per plugin; plugins/all links them in
proto/psmith/v1/       the wire contract; gen/ is its generated Go
db/migrations/         goose migrations; db/queries/ is the sqlc input
fakellm/               the fake LLM every test uses in place of a provider
claudesdk/, codexsdk/  Go clients for the Claude Code and Codex CLIs
clients/
  PsmithSwift/         PsmithKit (repositories, view models) and PsmithUI (shared views)
  psmithd-mac/         the Mac app
  psmithd-ios/         the iOS app
docs/                  see docs/README.md
  guardrails/          the rules every session follows
  architecture/        the specification and the decision records (ADRs)
  plan/                the plan of record: status, workstreams, decisions
  design/              how each subsystem works
  runbooks/            operations, one page per procedure
scripts/               the checks the Makefile and pre-commit call
  stack/               the five scripts that bind the contract to Go and Swift
tools/repocheck/       the documentation and planning checker, with its tests
scratch/               git-ignored space for spikes and throwaway output
```

Dependencies run one way. `cmd/` wires `server/` packages together. Service
packages import `pluginapi`, `server/store` and each other's interfaces.
`plugins/` import `pluginapi` and never a service package. `pluginapi`
itself may import only `server/providers` and `server/modelmeta`. The apps import
`PsmithUI`, which imports `PsmithKit`, which talks to the server over the wire
and nothing else.

## Toolchain

Tools come from two places. **Repo-pinned** tools have a `*_VERSION` variable
in the `Makefile` and are installed into `.bin/tools` by `make setup`; never
take one from `PATH`. **Per-machine** tools are only version-checked, by
`scripts/check-tools.sh`.

| Tool | Version | Source | Notes |
|---|---|---|---|
| gitleaks | v8.28.0 | repo-pinned | `make secrets-scan` and the pre-commit hook |
| templ | v0.3.1020 | repo-pinned | `make web-generate`, run through `go run` at the pinned version |
| pre-commit | ≥ 3.3 | per-machine | `.pre-commit-config.yaml`; `make setup` installs the hooks |
| python3 | ≥ 3.9 | per-machine | runs `tools/repocheck`; standard library only |
| go | 1.25.5 | per-machine | pinned by `.go-version`; the stack scripts set `GOTOOLCHAIN` from it |
| buf | ≥ 1.63 | per-machine | `make proto`, and `buf lint` inside `make lint` |
| sqlc | ≥ 1.30 | per-machine | `make sqlc` |
| goose | ≥ 3.27 | per-machine | `make migrate-up`, `make migrate-down` |
| swift | ≥ 6.3 | per-machine | the Swift packages and both apps; comes with Xcode |
| xcodegen | ≥ 2.45 | per-machine | `make ios-project` generates the iOS Xcode project |
| docker | any | per-machine | runs the test Postgres |

A row for every tool is added in the same commit that starts using it.

## Local dev setup

Tests and the smoke-test database use a dedicated Postgres container
`clark-postgres` on port **5433** (kept off 5432 to avoid clashing with other
projects):

```bash
docker run -d --name clark-postgres \
  -e POSTGRES_USER=clark -e POSTGRES_PASSWORD=clark -e POSTGRES_DB=clark \
  -p 5433:5432 pgvector/pgvector:pg16
```

Defaults baked into `Makefile` (`GOOSE_DBSTRING`) and `server/testutil`
(pgtestdb config) point at this instance with credentials `clark:clark`.
Override via env vars (`PGTESTDB_HOST/PORT/USER/PASSWORD/DB`) if your setup
differs.

pgtestdb clones from `template1`, and the `vector` extension is untrusted, so
individual test databases can't create it themselves. Install it once into
`template1` so every cloned test database inherits it:

```bash
docker exec clark-postgres psql -U clark -d template1 -c "CREATE EXTENSION IF NOT EXISTS vector"
```

## Common workflows

```
make setup             verify tool versions; install pinned tools and the pre-commit hooks
make build             build psmithd into ./bin and compile every Go package
make lint              gofmt, buf lint and go vet, in check mode
make test              the full Go suite (needs the test Postgres)
make swift-test        both Swift layers: swift-test-l1 (behavior) and swift-test-l2 (Mac snapshots)
make test-impacted     only the tests a change is likely to affect (BASE=<ref>)
make coverage          100% on the coverage-critical list
make secrets-scan      gitleaks over the full history; the hook scans what is staged
make no-todo           no untracked work markers in code
make docs-check        links, the docs index, the plan's status, ADRs, skills, commands
make test-tools        the tests of the repository's own checkers
make ci                everything that gates a merge, in order
make proto             regenerate Go and Swift bindings from proto/
make sqlc              regenerate server/store from db/queries
make web-generate      regenerate the web client's templ output
make migrate-up        apply migrations to the local database
make run               run psmithd from source
make mac-app           assemble the Mac app without launching it
make ios-build         build the iOS app for the simulator
make ios-e2e           the iOS end-to-end tests against a real psmithd
```

`build`, `lint`, `test`, `test-impacted` and `coverage` call
`scripts/stack/*.sh` ([the stack scripts](docs/development/README.md#the-stack-scripts)).
There is no hosted CI yet; `make ci` is the contract
([decision 4](docs/plan/open-decisions.md)).

## Architecture invariants

The statements that must stay true as the system grows. The specification
argues them ([§2](docs/architecture/README.md#2-principles-and-invariants)).

1. The server is the source of truth. A client holds a cache and a draft,
   nothing authoritative.
   [ADR-0002](docs/architecture/decisions/ADR-0002-the-server-owns-provider-traffic-and-history.md).
2. A provider stream is consumed to completion and persisted whatever the
   client does. A dropped client loses nothing.
   [ADR-0004](docs/architecture/decisions/ADR-0004-stream-runs-are-durable-chunks-in-a-table.md).
3. One process and one Postgres. No broker, no workflow engine.
   [ADR-0003](docs/architecture/decisions/ADR-0003-one-go-binary-and-one-postgres.md).
4. The stored message is never rewritten to shape the prompt. What the model
   is sent is built from it, and the builder is a pure function of the rows.
   [ADR-0022](docs/architecture/decisions/ADR-0022-the-wire-prefix-is-byte-stable-across-turns.md).
5. Every provider, profile, conversation and file belongs to exactly one
   user, and every read and write checks it.
   [ADR-0016](docs/architecture/decisions/ADR-0016-every-row-has-an-owner-and-nothing-is-shared.md).
6. Credentials are encrypted at rest and never reach a model, a log or an
   export. Message bodies are plaintext to the server.
   [ADR-0011](docs/architecture/decisions/ADR-0011-message-bodies-are-plaintext-and-credentials-are-encrypted.md).
7. A conversation a stateful harness has answered stays with that provider.
   [ADR-0013](docs/architecture/decisions/ADR-0013-a-harness-conversation-is-bound-to-its-provider.md).

## Agent skills

| Skill | Use when |
|---|---|
| `.agents/skills/plan-authoring/SKILL.md` | Writing or changing a workstream, a build plan, the status table or the decision register |
| `.agents/skills/decision-records/SKILL.md` | A decision is made, proposed, assumed or reversed; writing an ADR |
| `.agents/skills/review-loop/SKILL.md` | Reviewing a task or a branch, or deciding whether another review round is worth running |
| `.agents/skills/capturing-rules/SKILL.md` | The owner states a rule, corrects an approach, or an incident teaches something that should hold from now on |
| `.agents/skills/psmith-vertical-slice/SKILL.md` | Shipping a feature through every layer: proto, database, Go service, RPC handler, PsmithKit, Mac, iOS |
| `.agents/skills/psmith-add-plugin/SKILL.md` | Adding a plugin under `plugins/<name>/` |
| `.agents/skills/psmith-add-provider/SKILL.md` | Adding a driver under `server/providers/<name>/` |
| `.agents/skills/psmith-mirror-screen/SKILL.md` | Building the counterpart of a surface on the other app |
| `.agents/skills/psmith-screenshot-ios/SKILL.md` | Capturing or driving the iOS simulator |

A skill is written when the same explanation has been given twice.

Process skills from the `superpowers` plugin apply on top when installed:
`brainstorming` before design, `writing-plans` before multi-task work,
`subagent-driven-development` or `executing-plans` to execute,
`test-driven-development` always, `requesting-code-review` and
`verification-before-completion` before claiming done. Without the plugin,
follow `docs/guardrails/ai-development-workflow.md` by hand.

## Where to look for deeper docs

- Project plan: `docs/plan/README.md` (status), `docs/plan/workstreams/`
- Open decisions and their assumed defaults: `docs/plan/open-decisions.md`
- Decisions an agent made on the owner's behalf: `docs/plan/planner-decisions.md`
- Names more than one part of the system uses: `docs/plan/interfaces.md`
- How each subsystem works: `docs/design/`, one document per subsystem
- The wire contract: `docs/api/`. The schema: `docs/schema/database.md`
- Client contract and the reference client: `docs/clients/`
- The Swift test layers and their inventory: `docs/testing-plan.md`
- Installing, configuring, building: `docs/operations/`
- Runbooks: `docs/runbooks/`
- The tactical backlog: `docs/todo.md`. A loose end found while building
  goes there in the same commit, unless it is a question (the register) or
  a choice an agent made (planner decisions).

## Things agents must never do here

- Mark a task done without pasted test output
- Leave the plan, the status table or a decision out of date after changing
  what they describe
- Rename anything listed in `docs/plan/interfaces.md` without an ADR
- Return an empty result set on a failure
- Add a command or a runbook step for a repeatable operational task instead
  of an automated job
- Skip a hook with `--no-verify`, or lower a gate to get past it
- Commit `.env`, keys, or tokens, or print a secret's value
- Push, deploy, or change production without the owner's explicit word
- Hand-edit generated code (`server/store/`, `gen/`, `*_templ.go`, the Swift
  `Generated/` directory)
- Move the pointer, show a window or launch the Mac app on the owner's
  machine. Verify UI headlessly
- Change a design or a behavior a user can see without a board the owner has
  signed off
- Add a `Co-Authored-By` trailer or any AI attribution to a commit
- Put project planning in an agent's memory. It belongs under `docs/`
