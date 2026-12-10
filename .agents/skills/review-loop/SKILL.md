---
name: review-loop
description: Use when reviewing a completed task or a whole branch in this repository, dispatching reviewer subagents, getting a second opinion from another model, deciding whether another review-and-fix round is worth running, or deciding what to do with the findings that remain before merge.
---

# The review loop

Review here is two stages in fresh contexts, a second opinion from a
different model family on a branch, and a rule for when to stop. The
checklist both stages use is
[`docs/guardrails/review-checklist.md`](../../../docs/guardrails/review-checklist.md).

## Per task

1. **Spec review first.** Does the diff implement the task's interfaces and
   acceptance criteria, and only those? Quality is irrelevant if the wrong
   thing was built.
2. **Then code quality**, against the checklist.
3. Both reviewers are fresh contexts. Give them the diff, the task and the
   guardrails. Do not give them the implementer's summary or your own
   conclusion: a reviewer handed a hypothesis returns it confirmed.
4. Use the cheap model tier for this first pass. Bring in a stronger one
   only where it clearly helps (a subtle concurrency or security seam, two
   reviewers disagreeing) and say why.

## Per branch

Before a branch merges, review it whole, and get a second opinion from a
different model family than the one that wrote it. A different family
catches different things.

- Run the second reviewer read-only, from a detached worktree at the commit
  under review, so in-flight edits do not leak in.
- Tell it to diff against the main branch itself. List the findings already
  known so it reports new ones.
- Start it in the background with standard input closed, and watch it: check
  the first output within a minute, and treat output that stops growing as a
  stall, not as progress.
- Merge both reviewers' findings before the fix pass, so one pass fixes
  everything.

## Findings

A finding is `file:line`, one sentence stating the defect, and a concrete
failure scenario: these inputs, this state, this wrong result. "Consider"
is not a finding. Rank them P1, P2, P3 as the checklist defines.

Verify a finding before fixing it. A reviewer is wrong in the same confident
voice it is right in. Reproduce it, or read the code until the scenario
either holds or does not, and say which.

## When to stop

Before starting another round, ask:

- Are the last round's findings fewer and less severe than the round
  before?
- Are they real defects with a failure scenario, or precision in a test and
  wording in a comment?
- Is the likely yield of another round worth its cost in time and quota?

The loop stops when only P3-level edges remain. Then:

1. Write the remaining edges into the component's document as known edges,
   each with why it is acceptable today.
2. Merge.

P1 and P2 findings are always fixed first. If a loop reaches a fourth round
without converging, the problem is usually the design, not the code: stop,
say so, and bring the open question to the owner instead of firing a fifth.

## Before merging

- The touched packages' tests, and the cross-cutting contract suites listed
  in the TDD policy.
- `make ci`, or the parts of it the machine can carry, with the output
  pasted.
- The plan and the status table updated in the same branch.
- Rebase onto the main branch and fast-forward. No merge commit.
