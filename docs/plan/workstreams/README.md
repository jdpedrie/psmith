# How workstream plans are written

Every `ws-NN-*.md` in this directory is an implementation plan in the house
format. This file is the authoring brief: an agent that writes or expands a
workstream plan follows it exactly. The
[plan-authoring skill](../../../.agents/skills/plan-authoring/SKILL.md) covers
keeping a plan true once work starts.

A workstream is a line of work with one goal that one agent could carry from
start to finish: a component, a contract, a cross-cutting concern. Each has a
row in the [status table](../README.md#status).

## Inputs every plan is argued from

1. [The specification](../../architecture/README.md). Cite section numbers.
2. [`interfaces.md`](../interfaces.md), the only source of cross-workstream
   names. A plan may not invent a different name for anything listed there.
3. The [ADRs](../../architecture/decisions/README.md) and
   [the register](../open-decisions.md). Every assumption taken from the
   register is stated in Global Constraints with its row number.
4. `AGENTS.md`, `docs/guardrails/*.md`, and the skills under
   `.agents/skills/`.

## Required structure

```markdown
# <Workstream name>: Implementation Plan (ws-NN)

**Goal:** one sentence.
**Architecture:** 2–5 sentences naming every package, binary, queue, and table this workstream creates or touches.
**Tech stack:** import paths and versions.
**Spec:** specification §… ; interfaces.md §…
**Milestone:** which milestone phase A reaches.
**Estimate:** rough clock time per phase, and which tasks can run concurrently.

## Global Constraints
- (project-wide rules copied verbatim from AGENTS.md: the ones an implementer
  who sees only one task must still obey)
- (assumed defaults from open-decisions.md, by row number)

## Inbound interfaces (may be stubbed while the owning workstream is in flight)
## Outbound interfaces (what later workstreams consume; exact signatures)

## Docs this workstream must produce
- docs/<component>/README.md, configuration, runbook entries, ADRs for any new decision

---
## Phase A: walking skeleton (fully specified)
### Task 1: <name>
**Files:** create / modify / test, with exact paths
**Interfaces:** consumes / produces, with exact signatures
- [ ] **Step 1: Write the failing test** (code block)
- [ ] **Step 2: Run it and confirm it fails** (`Run:` … `Expected:` …)
- [ ] **Step 3: Implement** (code block)
- [ ] **Step 4: Run tests and lint** (`Run:` … `Expected:` …)
- [ ] **Step 5: Docs** (which doc file changes)
- [ ] **Step 6: Commit** (the message)

## Phase B: breadth (headline tasks)
### Task N: <name>
**Files / Interfaces / Acceptance criteria / Tests to write / Decision dependencies**
(Expanded into a full plan when picked up.)

## Self-review (done by the author before handing over)
- Spec coverage table: requirement → task
- Placeholder scan: nothing left to be decided "later", no "add validation", no "similar to Task N"
- Name consistency with interfaces.md
```

## Rules

- **No placeholders.** Every phase A step has the actual test code and the
  actual implementation. Phase B tasks have concrete acceptance criteria and
  the list of tests, not code.
- **Every task ends with a docs step and a commit step.** Commit messages
  are Conventional Commits scoped by area.
- **Tests first, evidence pasted.** Steps that run tests state the command
  and the expected outcome.
- **Chokepoints are named.** Any task that touches authorization, scoping,
  metering or money says which chokepoint it goes through.
- **Names come from `interfaces.md`.** If a plan needs a new shared name, it
  adds it there in the same commit and says so.
- **ADR numbers are not reserved.** Name the topic and slug; the number is
  claimed when the ADR file is created.
- **Length:** 500 to 1,200 lines. Longer means the workstream should be
  split.
- **Voice:** declarative, no marketing, tables for parallel items, failure
  mode before happy path.

## Recording what happened

- **Built as planned:** tick the steps in place and add `— **done**` and the
  date to the task heading.
- **Built another way:** write a new heading
  `### Task N: <name> — **done**` carrying what was built and the evidence,
  and keep the original list below it under
  `### Task N (original steps): <name>`. The original boxes stay unticked;
  they are the plan as first written.
- **Cut or deferred:** say so under the task, with the date, the reason and
  the decision row. Do not delete the task.
- **Verified:** paste or link the command output under the task.

`make docs-check` fails on a task marked done with an unticked step under it,
and on a workstream with no row in the status table.

## Workstreams

| Plan | Goal |
|---|---|
| [ws-01: model price refresh](ws-01-model-price-refresh.md) | Enabled models' prices follow the catalog, and a change shows as a note on the home screen |

Psmith's earlier lines of work were planned in
their own documents, which [the status table](../README.md#status) links.
Add a row here for each workstream plan as it is written.
