# Development

How the repository's commands, checks and CI fit together.

## The Make contract

The `Makefile` is the single definition of a repository command. Pre-commit
hooks and documents invoke targets by name and never spell a command out
themselves, so a failure can be reproduced with the command the document
shows.

- Do not add a command to a document without adding a target first.
  `make docs-check` fails on a document that names a target the `Makefile`
  does not define.
- `make help` lists the targets. `make ci` is everything that gates a merge,
  in order.
- Tools the repository pins are installed into `.bin/tools` by `make setup`
  and run from there, never from `PATH`: "some version" of a linter or a
  generator is not a substitute for the pinned one.
- Build output goes to `bin/` (the server) and `clients/**/.build/` (the
  apps), both git-ignored. Pinned tools go to `.bin/tools`.

## The stack scripts

The guardrails are the same in any language; five scripts bind them to this
project's stack. Each lives in `scripts/stack/` and is called by the Make
target of the same name. They cover Go. The Swift suites keep their own
targets (`make swift-test-l1`, `make swift-test-l2`), which `make ci` and
`test-impacted.sh` call.

| Script | Called by | Contract |
|---|---|---|
| `build.sh` | `make build` | Build `psmithd` into `bin/`, stamped with the version, and compile every other Go package. |
| `lint.sh` | `make lint` | `gofmt` in check mode over hand-written Go, `buf lint`, `go vet`. Change no file. Exit non-zero on any finding. |
| `test.sh` | `make test` | Run the full Go suite, uncached. It needs the test Postgres. Race detection and shuffled order are not on yet ([decision 6](../plan/open-decisions.md)). |
| `test-impacted.sh <base>` | `make test-impacted` | Run the Go tests of what changed since `<base>` and of what depends on it, the contract suites, and the Swift suites when a client changed. Fall back to everything for a change it cannot classify. |
| `coverage.sh <entry>` | `make coverage`, once per line of `coverage-critical.txt` | Run the tests of the package holding `<entry>` (a package directory or one `.go` file) and print its statement coverage as a bare number, such as `100.0`, as the last line of standard output. Exit non-zero if the tests fail. |

Each script sources `scripts/stack/_toolchain.sh`, which pins Go to the
version in `.go-version`. The pin is set there and not only in the
`Makefile` because a pre-commit hook runs with a scrubbed environment and
goes through neither the `Makefile` nor a shell profile.

## The checkers

| Check | Command | What it holds |
|---|---|---|
| `tools/repocheck` | `make docs-check` | Links and heading fragments, the docs index, the plan's status table and done tasks, ADR naming and numbering, decision numbers, the agent entry-point symlinks, the skills list, Make targets named in documents, unfilled placeholders |
| `scripts/no-todo.sh` | `make no-todo` | No untracked work marker in code. A marker that names a ticket or an owner in parentheses is allowed |
| `scripts/check-coverage.sh` | `make coverage` | 100% on every existing entry of `coverage-critical.txt` |
| `scripts/check-tools.sh` | `make setup` | Per-machine tools are present at their minimum versions |
| gitleaks | `make secrets-scan`, pre-commit | No secret in the tree or the history |

`make test-tools` runs the checkers' own tests. A change to a checker starts
with a test that breaks the rule and asserts on the diagnostic.

### Configuring the checker

`tools/repocheck/config.json` holds the two checks that depend on the
layout: `component_roots` (every directory directly under a root must have
`docs/<name>/README.md`) and `package_docs` (a directory holding source must
also hold a named documentation file). Both are empty here. Psmith's
component documents are organised by subsystem under `docs/design/`, not by
directory, and predate the checker
([planner decision 3](../plan/planner-decisions.md)).

## Pre-commit

`.pre-commit-config.yaml` is the fast subset of `make ci`: the checks worth
paying for on every commit. Anything slower than a second or two per file
belongs in `make ci`. Revisions are pinned; updating them is a reviewed
change. Hooks are never skipped.

The hooks are installed by `make setup`, which needs `pre-commit` on the
machine. Until someone runs it, nothing runs on commit and `make ci` is the
only gate.

## CI

There is no hosted CI ([decision 4](../plan/open-decisions.md)). `make ci`
on this machine is the gate. The Go suite would run on a hosted runner with
a Postgres service. The Swift suites need macOS runners, which is the cost
that deferred it.

## Scratch

`scratch/` is git-ignored: spikes, throwaway output, and files an agent
needs while it works. Nothing in it is part of the repository, and nothing
in the repository may depend on it.
