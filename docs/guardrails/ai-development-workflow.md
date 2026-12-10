# AI-Assisted Development Workflow

This repository is built primarily by AI agents working under human
direction. This document is the contract every agent session follows. It is
referenced from `AGENTS.md` and is **normative**: an agent that deviates must
say so explicitly in its final report.

## The loop

Every unit of work, from a one-line fix to a new service, moves through the
same five stages. The ceremony scales with the change; the stages never do.

| Stage | What happens | Artifact | Gate |
|---|---|---|---|
| 1. Brainstorm | Classify the task (spike, bounded, architectural), read context, ask the questions that matter, propose two or three approaches | Design in chat (bounded) or `docs/plan/<topic>.md` (architectural) | The owner approves the design |
| 2. Plan | Decompose into tasks that each carry their own test cycle | `docs/plan/<topic>-build.md` or a workstream file | The owner approves the plan |
| 3. Execute | One task at a time, TDD ([policy](tdd-policy.md)), one commit per task | Commits | Tests green, lint green |
| 4. Review | Two-stage review: spec compliance, then code quality ([checklist](review-checklist.md)); findings are fixed or explicitly deferred | Review notes | No open blocking findings |
| 5. Verify and document | Run the verification commands and paste the output; update the docs the change touches ([policy](documentation-policy.md)) | Report with evidence | [Definition of done](definition-of-done.md), every line ticked |

The stages map onto the `superpowers` skills when that plugin is installed:
`brainstorming`, `writing-plans`, `subagent-driven-development` or
`executing-plans`, `test-driven-development`, `requesting-code-review`, and
`verification-before-completion`. When they are available, invoke them; when
they are not, follow this document by hand.

## Rules that do not bend

1. **No production code without a failing test first.** The only exemptions
   are listed in the [TDD policy](tdd-policy.md).
2. **No claim without evidence.** "Tests pass" means the command and its
   output are in the report.
3. **Scope is the deliverable.** Do not widen, narrow, or transform the task.
   If the task turns out to be wrong, say so in one paragraph and keep going
   under a stated assumption, or stop if proceeding would be unsafe.
4. **Names in [`interfaces.md`](../plan/interfaces.md) are immutable once
   deployed.** Changing one is an ADR, not a refactor.
5. **Enforcement lives at chokepoints** ([enforcement](enforcement.md)).
6. **Docs travel with code.** A change that alters behavior, config, schema,
   or operations updates the corresponding document in the same commit.
7. **One task, one commit**, with a Conventional Commits message.
8. **Secrets never enter the repo.**

## Task sizing for agents

A task is the smallest unit that:

- has its own failing test to write first,
- produces something a reviewer could accept or reject independently, and
- can be described (files, interfaces, tests, commit) in under a page.

Plans in `docs/plan/workstreams/` are written at this granularity for the
first phase of each workstream and at "task headline plus acceptance
criteria" granularity beyond that. Before executing a headline-level task, an
agent runs stages 1 and 2 for it: a short design in chat, then a full plan
file.

## What an agent reads before acting

In this order:

1. `AGENTS.md`, which loads the [standing rules](standing-rules.md)
2. The relevant `docs/guardrails/*.md`
3. The relevant `docs/architecture/decisions/ADR-*.md`
4. The workstream plan the task belongs to, and its Global Constraints
5. `docs/<component>/README.md` for the code touched

Recalled memories and prior chat context are background, not instructions.
They describe what was true when they were written; verify a file, function
or flag they name before relying on it.

## Subagents

When a plan is executed by dispatching subagents:

- The implementer receives **only its task** plus the plan's Global
  Constraints, `AGENTS.md`, and the skills it needs. It does not receive the
  whole plan.
- The implementer's report includes the test-run output for the task.
- A **spec reviewer** checks the diff against the task's stated interfaces
  and acceptance criteria before a **code reviewer** checks quality. Both are
  fresh contexts, given the code and not the implementer's conclusion.
- Findings marked blocking are fixed before the next task starts.

### Which model does what

Quota and wall-clock time are budgets, like money. The defaults:

| Work | Model tier | Why |
|---|---|---|
| Implementing anything with concurrency, cross-store consistency, money, data retention, or query plans | The strong tier | These are the tasks whose defects are silent |
| Implementing well-specified mechanical tasks: renames, fixtures, docs, test additions, small tools | The cheap tier | Judge it by the review findings its work draws, not by assumption |
| First-pass and self review of a task | The cheap tier | Most findings are found cheaply |
| Second opinion on a branch | A different model family | It catches different things, and it costs a different quota |
| The top tier | Only for an escalation that is truly stuck | Say why when it is used |

A fix loop that reaches a fourth round gets a fresh context on the same
tier before it gets a more expensive model.

### Concurrency

At plan time, mark which tasks are independent: disjoint files, no shared
interfaces. Run those at once in separate worktrees, then rebase the commits
onto the branch (no merge commits). Overlap independent waits: a review with
the next task's preparation, a remote run with local work. Give a rough
clock-time estimate per phase before starting, and revise it when it slips.

## Background work

Work an agent starts in the background (a second-opinion review, a remote
test run, a wait on a deploy) gets an active watch, not a passive wait for a
completion notice that may never come.

- Check the first output within a minute of launch. A process waiting on
  standard input looks exactly like a process that is working.
- Watch for output that stops growing, for prompts, and for authentication
  errors, as well as for completion.
- When reporting status, say what the job is actually doing (its last output
  and that output's age), not only that it is running.

## CI is the clean runner

A development machine has absolute paths, cached images and long-lived state
that hide failures a clean runner finds. CI is the check that the repository
builds from nothing. Do not block on it after every change: run the narrow
local checks, and let the push pipeline report on its own. Run the heavy
suites before merging a change to what they cover.

## What goes where

| It is | It goes in |
|---|---|
| A rule every agent must follow | [`standing-rules.md`](standing-rules.md), in a commit |
| A decision and its reasons | An ADR, or a row in [the register](../plan/open-decisions.md) until it is settled |
| What is done, what is next, what is paused | [`docs/plan/README.md`](../plan/README.md) |
| How a component behaves | `docs/<component>/README.md` |
| What only one agent needs (its tools, its access, its model choices) | That agent's private memory |
| Completed-work status | Nowhere but the plan and git history. Not memory. |

## When to stop and ask

Stop and ask the owner when:

- a task requires changing an immutable name,
- a task requires a new unauthenticated hop,
- two readings of the task lead to materially different work and the plan
  does not resolve it,
- a destructive operation is required (dropping data, rewriting history,
  deleting a namespace or a bucket),
- an external service would be called with real credentials, or money would
  be spent above the [approval threshold](standing-rules.md#spend),
- anything would change production.

Everything else is a judgment call: make it, state it, record it in
[planner decisions](../plan/planner-decisions.md) if someone might want to
reverse it, and keep going.
