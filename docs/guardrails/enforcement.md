# Enforcement: chokepoints, not conventions

An agent will follow a rule it has read, in the session it read it, when
nothing pulls the other way. That is not enough to build on. Every rule here
is therefore one of three things, in order of preference:

1. **A check that fails.** A test, a lint rule, a hook, a CI job.
2. **A chokepoint.** One place every path goes through, so the rule is held
   by construction, with a test that enumerates the paths.
3. **A written rule with an owner's gate.** For what cannot be mechanised
   (who may deploy, what needs approval). These live in
   [`standing-rules.md`](standing-rules.md).

A rule that is none of these is a comment. When a rule is broken twice, move
it up this list.

## What holds each rule today

| Rule | Held by |
|---|---|
| No secrets in the tree | `gitleaks` in pre-commit and `make secrets-scan` |
| No untracked work markers | `scripts/no-todo.sh` in pre-commit and `make ci` |
| Links resolve; every document is indexed | `make docs-check` |
| The status table lists every workstream; a done task has no open steps | `make docs-check` |
| ADRs are named, numbered once, and carry a status | `make docs-check` |
| Decision numbers are unique | `make docs-check` |
| `CLAUDE.md` and `.claude/skills` are symlinks, so every agent reads one copy | `make docs-check` |
| Every skill is listed in `AGENTS.md` | `make docs-check` |
| A document or workflow names only Make targets that exist | `make docs-check` |
| Every passage that must describe this project has been written (no unfilled placeholder) | `make docs-check` |
| The security- and money-critical code is fully covered | `make coverage` over [`coverage-critical.txt`](coverage-critical.txt) |
| The stack's gates are real, not silent no-ops | `scripts/stack/*.sh` fail until they are written |
| The checkers themselves work | `make test-tools` |
| Every RPC has its own request and response message | `buf lint` (the STANDARD rules) in `make lint` |
| Every plugin under `plugins/` is linked into the binary | `plugins/all/all_test.go` |
| `pluginapi` imports no service package | `pluginapi/deps_test.go` |
| Hand-written Go is formatted and vets clean | `make lint` |
| Hooks are not skipped | Cannot be held locally, and there is no hosted CI to rerun them ([decision 4](../plan/open-decisions.md)). `make ci` reruns every hook's check before a merge. |
| Generated code is not hand-edited | Nothing. A regenerate-and-diff check would hold it ([the backlog](../todo.md)). |
| `context.Context` is passed, not created, below an entry point | Nothing. A lint rule would hold it. |
| No UI change without a signed-off board | The owner's review ([standing rules](standing-rules.md#design-rules)). |

Add a row whenever a rule gains a check. A rule in `AGENTS.md` with no row
here is a candidate for one.

## Writing a new check

- **It fails loudly when it cannot run.** A hook that silently does nothing
  when its tool is missing protects nothing.
- **It reports everything in one run**, with `file:line` and what to do.
- **It has a test** that breaks the rule and asserts on the diagnostic.
- **It is fast enough for where it runs.** Anything slower than a second or
  two per file belongs in CI, not pre-commit: a hook that developers learn to
  skip protects nothing.
- **It is called through a Make target**, so CI, the hook and a person all
  run the same command.
- **Its exemptions are narrow and written beside it with their reason.**
  Never turn a rule off to pass one case; a disabled rule stops protecting
  everything else too.

## When a gate is in the way

Do not lower it, skip it, or work around it. Either the gate is right and the
change is wrong, or the gate is wrong and changing it is its own reviewed
commit with the reason in the message. "Cover it, or argue it off the list;
do not lower the bar."
