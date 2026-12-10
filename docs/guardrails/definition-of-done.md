# Definition of Done

A task, and by extension a branch, is done when every line below is true and
the evidence is in the report. Agents copy this list into their final report
and tick it with the command output that proves each line.

## Task level

- [ ] A failing test was written first and its failure output is in the report
- [ ] The touched packages' tests pass (command and output pasted)
- [ ] Lint passes on the touched packages (output pasted)
- [ ] New exported symbols have doc comments; new packages say what they are for
- [ ] Any behavior, config, schema or operations change updated the matching
      `docs/` file
- [ ] Any new decision that a future reader might re-litigate has an ADR, or
      a row in [the register](../plan/open-decisions.md) if it is not settled
- [ ] One commit, Conventional Commits message, no unrelated changes
- [ ] No untracked work marker or unimplemented stub left behind
      (`make no-todo`)
- [ ] No new unauthenticated dependency; no secret in the diff
- [ ] Anything new a service needs before it can work has a readiness check
- [ ] A loose end found on the way is in [the backlog](../todo.md)

## Branch level

- [ ] `make ci` green (output pasted, or a link to the run)
- [ ] The cross-cutting contract suites ran
      ([which](tdd-policy.md#impacted-test-runs))
- [ ] The slow suites ran if the branch changes what they cover
- [ ] Spec-compliance review done; code-quality review done; a second opinion
      from a different model family on a whole-branch review; P1 and P2
      findings fixed; remaining P3 edges written into the component's doc
- [ ] The task's checkbox and the status table in
      [`docs/plan/README.md`](../plan/README.md) are updated in the same branch
- [ ] If it needs a migration or a new setting on the owner's deployment:
      the report says so, with what to run and how to back out
      ([the release runbook](../runbooks/production-release.md))

Add a line for each kind of change that has its own proof in this project
(a migration's up/down/up output, a ranking change's evaluation result, a
money change's allocation invariant).

## Not done

Work that has "just the tests left", "docs to follow", or "will fix lint in a
follow-up" is not done and must not be described as done. Say exactly what
remains.
