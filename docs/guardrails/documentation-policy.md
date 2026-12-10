# Documentation Policy

Documentation is a deliverable, not a by-product. Because most code here is
written by agents with short memories, the documentation is what carries
intent from one session to the next. If it is not written down, it will be
re-decided, probably differently, next week.

## Tiers

| Tier | Where | What | Enforced by |
|---|---|---|---|
| Inline | Doc comments, docstrings, SQL comments | *Why* a symbol exists and its contract. Every exported identifier. Every package says what it is for, what invariants it holds, and what it deliberately does not do. | The stack's linter; `package_docs` in `tools/repocheck/config.json` |
| Component | `docs/<component>/README.md` and siblings | How the component works: topology, data flow, state machines, failure semantics, operational knobs. Behavior, not setup. | `component_roots` in `tools/repocheck/config.json`; review |
| Decision | `docs/architecture/decisions/ADR-NNNN-*.md` | Why we chose X over Y. Immutable once accepted; superseded by a new ADR, never edited. | `make docs-check` (naming, numbering, status) |
| Plan | `docs/plan/` | What is done, what is next, what is assumed, what is undecided. | `make docs-check` (status table, done tasks) |
| Component | `docs/design/`, `docs/api/`, `docs/schema/`, `docs/clients/`, `docs/operations/` | Psmith's component tier predates this policy and keeps its layout: one design document per subsystem, the wire contract, the schema, the client contract, and how to install and configure. | `make docs-check` (links, the index); review |
| Operations | `docs/runbooks/`, `docs/todo.md` | Procedures, and the tactical backlog. | Review |

**ADR numbers are claimed when the ADR is written, not reserved in a plan.**
A plan that says "this becomes ADR-0011" is holding a number it does not own:
any ADR accepted first takes it, and the collision is silent. Plans name the
topic and slug (`ADR-NNNN-metering-transport`); the number is the next free
one at the moment the file is created, and the plan is updated in the same
commit.

## Rules

1. **Every exported symbol has a doc comment** that states the contract:
   inputs, outputs, errors, idempotency, side effects. A comment that
   restates the name is a review rejection.
2. **Every package says what it is for**: its role, the invariants it holds,
   what it deliberately does not do, and which ADRs govern it.
3. **Every schema migration has a header comment** stating what it changes
   and why, and which service reads and writes the objects.
4. **Every configuration variable is documented** in
   `docs/<component>/configuration.md` with type, default, and effect.
   Generate the table from the code when the stack allows, and fail the
   build when the committed table differs.
5. **Changing behavior changes docs in the same commit.** Reviewers check the
   `docs/` diff against the code diff.
6. **Prose style** is the owner's voice, set out in
   [the standing rules](standing-rules.md#writing): short declarative
   sentences, tables only for short enumerable facts, no marketing
   adjectives, no em-dashes. State the failure mode before the happy path
   when they differ in importance.
7. **Generated code that agents read is committed**, so they can read it
   without running the toolchain and so generator drift is visible in review.
   CI regenerates and fails on a diff.
8. **The plan's status table is the canonical answer to "what is done."**
   Every workstream has a row in [`docs/plan/README.md`](../plan/README.md),
   and a task marked `— **done**` leaves no unticked steps under it.
   `make docs-check` enforces both. A canonical answer that drifts is worse
   than none, because it is believed.

   Two conventions for recording a finished task, both deliberate:

   - **Tick the steps in place** when the task was built the way it was
     planned.
   - **Write a new `— **done**` heading carrying the evidence, and leave the
     original list below under `Task N (original steps)`**, when the approach
     changed while it was being built. Those boxes are the plan as first
     written; ticking them would be a false claim about what was planned, so
     the check skips archived sections.

9. **A loose end goes in [`docs/todo.md`](../todo.md)** in the same commit
   that found it: what is deferred, why, and what would close it. A number
   that needs watching goes there too. A question goes in
   [the register](../plan/open-decisions.md) instead, and a choice an agent
   made goes in [planner decisions](../plan/planner-decisions.md). A finding
   that is written nowhere is lost.
10. **A change an outside user can observe updates what they read in the same
    commit**: the public documentation, and a dated changelog entry saying
    what they can now do or must change. Where the public surface is
    generated (an OpenAPI document, a schema), hold this with a test: record
    a digest of the surface beside the changelog and fail until a changed
    surface is recorded against an entry.
11. **Verification is recorded in the plan**, with the command and its
    output. There is no production change log: the only deployment is the
    owner's own, and they run it
    ([the release runbook](../runbooks/production-release.md)).

## The `docs/` index

`docs/README.md` is the table of contents. Adding a document means linking it
from there or from an index it links. `make docs-check` fails on a document
nothing links to and on a link that does not resolve, heading fragments
included.

## What not to document

- Restating code in prose ("this loop iterates over the items").
- Setup steps the `Makefile` already encodes. Link to the target instead.
- Anything that will be stale next week: pin dates and versions when you must
  mention them, and prefer describing invariants over current values.
- History of what was built. That is git's job and the plan's.
