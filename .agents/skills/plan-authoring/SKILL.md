---
name: plan-authoring
description: Use when writing or expanding a workstream plan or a build plan, when a plan changes (a scope cut, a task done a different way, a pause, a hold, a decision that lands), when marking a task done, or when updating the status table in docs/plan/README.md.
---

# Plan authoring

The plan is what the next session believes. It has no memory of the
conversation in which a task was cut or a workstream paused; it has only
`docs/plan/`. A plan that drifts is worse than no plan, because it is
believed.

## Before writing

1. Read [the authoring brief](../../../docs/plan/workstreams/README.md). It
   is the format, and it is exact.
2. Read the specification, `interfaces.md`, the register and the ADRs. A
   plan cites them; it does not restate or contradict them.
3. A new line of work needs the owner's go on the design before a plan is
   written, and on the plan before it is built. "Can we start by X" is not a
   go.

## Which file

| The work is | It goes in |
|---|---|
| A component or concern with one goal, known when the project was cut up | `docs/plan/workstreams/ws-NN-<name>.md` |
| A feature or change that arrives later | `docs/plan/<topic>.md` (design and decisions) and `docs/plan/<topic>-build.md` (tasks) |
| A question, not yet a decision | A row in `docs/plan/open-decisions.md` |

Every plan file gets a row: workstreams in the status table, the others in
"Files in this directory", both in `docs/plan/README.md`.

## Writing tasks

- A task has its own failing test, can be accepted or rejected alone, and
  fits on a page.
- Phase A tasks carry the actual test and the actual implementation. A step
  that says "add validation" or "similar to Task 3" is a placeholder; the
  implementer sees only its own task.
- State the command and the expected output for every step that runs
  something.
- Put in Global Constraints every project-wide rule an implementer who sees
  only one task must still obey, copied verbatim, and every register default
  the plan relies on, by row number.
- Give a clock-time estimate per phase and mark which tasks are independent
  (disjoint files, no shared interface) so they can run at once.

## When the plan changes

Change the plan in the same commit as the thing that changed it. Each of
these is a plan change:

| What happened | What to update |
|---|---|
| A task was built as planned | Tick its steps; add `— **done**` and the date to its heading; paste or link the evidence |
| A task was built another way | New `— **done**` heading with what was built and the evidence; the original list stays below under `Task N (original steps)`, unticked |
| A task was cut, deferred or split | Say so under the task with the date, the reason and the decision row. Do not delete it |
| A decision landed | Its register row; the ADR; every plan whose Global Constraints cite the row |
| Work was paused or unpaused | The note at the top of `docs/plan/README.md`, the status table, the workstream file |
| Work is built but held back | Status **held**: which branch it lives on and what it waits for |
| A shared name was added or changed | `interfaces.md`, and an ADR if the name was already deployed |
| A workstream started or finished | Its row in the status table |

Then run `make docs-check`. It fails on a workstream with no row and on a
done task with an open step; it cannot see the rest, so read the table above
again before committing.

## Done means

A task is marked done only with its evidence beside it: the failing test's
output, the passing run, what was read back. "Verified on a development
environment" is recorded under the task. The owner's deployment is theirs to
run and is not something a task claims.
