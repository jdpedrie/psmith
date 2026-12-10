# ADR-0001: Agents build this repository under checked guardrails

**Status:** Accepted · **Date:** 2026-12-09 · **Owner:** John Pedrie

## Context

Most code in this repository will be written by AI agents working under one
person's direction. An agent starts each session with no memory of the last
one, follows the rules it has read, and reports its own work. Three failures
follow from that unless something prevents them: decisions are re-made
differently each session; "done" is claimed without proof; and a rule that
lives only in a conversation is lost at the next one.

## Decision

1. **One entry point.** `AGENTS.md` is what every agent reads first.
   `CLAUDE.md` and `.claude/skills` are symlinks, so there is one copy.
2. **Rules live in the repository**, in `docs/guardrails/`. A rule the owner
   gives that outlives its task is committed to `standing-rules.md`. An
   agent's private memory holds only what that agent alone needs.
3. **A rule that can be a check is a check**
   ([enforcement](../../guardrails/enforcement.md)). `make ci` is the whole
   contract and CI runs exactly it.
4. **Test first, with evidence.** No production code without a failing test,
   and no "passes" without pasted output.
5. **The plan is the record.** `docs/plan/README.md` answers what is done.
   Plans, the status table and the decision register change in the same
   commit as what they describe.
6. **Decisions are written down with their reasons**: an ADR when settled, a
   register row with a stated default until then, so work proceeds under an
   assumption instead of stopping.
7. **The owner gates what cannot be undone**: production, spend, secrets,
   destructive operations. Everything else is the agent's judgment, stated.

## Alternatives considered

- **Rules in the agent's memory or the system prompt only.** Invisible to a
  second agent and to review, and lost on compaction.
- **Review as the only gate.** A reviewer with the same blind spots as the
  author passes the same defects; a check does not get tired.
- **Lightweight process until the project is bigger.** The cost of the
  guardrails is paid once at the start; the cost of not having them is paid
  in every session after.

## Consequences

- Every change carries a test, its docs and its plan update, which is slower
  per commit and faster per month.
- A gate that is in the way is changed in its own reviewed commit, never
  skipped.
- The project began by adopting this system: the owner was interviewed,
  and the answers, the stack and the first plan were written here before any
  code ([the project brief](../../plan/project-brief.md)).

## Reversal

Removing a guardrail is an ADR that supersedes the relevant point here and
deletes the check in the same commit, so the documents and the gates never
disagree.
