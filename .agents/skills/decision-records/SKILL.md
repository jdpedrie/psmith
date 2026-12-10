---
name: decision-records
description: Use when a decision is made, proposed, assumed or reversed - choosing between approaches, picking a library or vendor, the owner ruling on a question, finding an unanswered question while planning or building, or writing or superseding an ADR.
---

# Decision records

A decision that is not written down will be made again by a session that
never saw the argument, probably differently. There are three places a
decision lives, and which one depends on who made it and whether it is
settled.

| The decision is | Record it in |
|---|---|
| Not made yet | A row in `docs/plan/open-decisions.md`, with a recommended default so work can proceed |
| Made by an agent to keep moving | A row in `docs/plan/planner-decisions.md`: what, why, what reversing it costs |
| Made by the owner, or confirmed by them | An ADR in `docs/architecture/decisions/`, and the register row amended to point at it |

## An open question

Add the row when the question is noticed, not when it becomes urgent.

- **Options:** what is actually on the table.
- **Recommended default:** the assumption work proceeds under. Always give
  one. A question with no default blocks everything behind it.
- **Gate:** the evidence or the person that settles it (a benchmark, a
  measurement from real traffic, the owner).
- **Blocks:** what cannot start until it is settled. Usually nothing.

A plan that relies on the default cites the row number in its Global
Constraints. When the row is resolved, search for that number and revisit
each plan.

Never stop work to wait for an answer that has a safe default. State the
assumption, proceed, and tell the owner the question exists.

## When the owner decides

1. Quote what they said, with the date. Their words are the record; a
   paraphrase is the agent's reading and is labelled as one.
2. Amend the register row: lead with
   `**Resolved by <who> YYYY-MM-DD: <the decision>.**` and keep what was
   there. The row is the history of the question.
3. Write the ADR if a later reader might re-litigate it. Start from
   `ADR-0000-template.md`.
4. Update every plan, guardrail and `AGENTS.md` rule the decision changes,
   in the same commit.

## Writing an ADR

- **The number is the next free one at the moment the file is created.**
  Look at the directory on the main branch, not at a plan that reserved a
  number. Two branches can still claim the same one; the second to merge
  renumbers, with every file that links it.
- **The title is the decision as a sentence**, not a topic: "Postgres access
  is one driver, no ORM", not "Database access".
- **Decision points are numbered and checkable.** Each names the file,
  package or check that carries it out.
- **Alternatives considered** is the part a later reader most needs. Say why
  each lost.
- **Consequences** names what is now forbidden and what enforces it. If the
  decision can be held by a lint rule or a test, write that in the same
  commit and add a row to `docs/guardrails/enforcement.md`.
- Add the row to `docs/architecture/decisions/README.md`.

## Changing a decision

An accepted ADR is never edited, apart from its status line. Write a new ADR
that supersedes it, set the old one to `Superseded` naming the new one, and
lead the register row with `**Superseded YYYY-MM-DD by ADR-NNNN**`. Remove or
change the check that held the old decision in the same commit, so the
documents and the gates never disagree.

## Attribution

A choice an agent made is the agent's: a ruling, a measured pick, a default.
It is never written as the owner's choice, in an ADR, a commit message or a
comment. If it matters who decided, the answer has to be true.

Run `make docs-check` before committing.
