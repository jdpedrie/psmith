# Review Checklist

Two reviews, two fresh contexts, in this order. The spec review runs first
because code quality is irrelevant if the wrong thing was built. The
[review-loop skill](../../.agents/skills/review-loop/SKILL.md) says how to
run them and when to stop.

## Stage 1: Spec compliance

- Does the diff implement the task's **Interfaces** block exactly (names,
  signatures, types)? Any drift breaks the next task.
- Does it implement **only** the task? List anything extra.
- Do the tests test the stated behavior, or the implementation's incidental
  structure?
- Were any acceptance criteria silently narrowed ("handles the common case")?
- Does the failing-test evidence exist in the report?

## Stage 2: Code quality and safety

**Correctness**
- Idempotency: can this handler or job step run twice with the same input
  safely?
- Concurrency: shared state, task lifetimes, cancellation honored?
- Errors: wrapped with context; fatal distinguished from retryable; no empty
  result returned on a failure.
- Time: taken from the injected clock; no sleeps.

**Chokepoint discipline**
- Any authorization, tenant scoping, entitlement or quota logic inside a
  handler instead of the shared chokepoint is blocking.
- Any query on a tenant-owned table without the predicate from the shared
  builder is blocking.

**Readiness**
- Does the change add something a service needs before it can work (a
  dependency, credential, grant, migration, queue) without a readiness check?
  Blocking.
- Is a precondition that can change while the process runs only validated at
  startup? It needs a check.

**Data**
- Migrations: down reverses up; grants are in the migration, never made by
  hand.
- Money in integer minor units; an allocation sums exactly.
- No unbounded data in a message or a job argument.

**Names**
- Is anything in [`interfaces.md`](../plan/interfaces.md) renamed or
  reshaped without an ADR? Blocking.

**Docs**
- Doc comments on exports; component docs updated; ADR for new decisions;
  plan and status table updated.

**Tests**
- Written first; table-driven where cases are parallel; no network; no
  shared state; integration tests skip at runtime rather than hide behind a
  build tag.

Add the project's own blocking findings here as they are learned. Each one
should be a question a reviewer can answer from the diff.

## Severity

| Level | Meaning | What happens |
|---|---|---|
| P1 | Wrong result, data loss, a security or money defect | Fixed before anything else |
| P2 | A defect with a concrete failure scenario that is not P1 | Fixed before merge |
| P3 | An edge with no realistic failure today, or precision in a test | Written into the component's doc as a known edge; does not block |

## Output format

Findings are listed most severe first with `file:line`, a one-sentence defect
statement, and a concrete failure scenario. "Consider..." is not a finding.
Finish with an explicit verdict: **approve**, **approve with non-blocking
notes**, or **request changes**.
