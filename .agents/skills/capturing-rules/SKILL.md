---
name: capturing-rules
description: Use when the owner states a rule, corrects how an agent worked, says "never" or "always" or "from now on", repeats something they have said before, or when an incident or a failed release teaches something that should hold in future sessions. Also when deciding whether something belongs in agent memory or in the repository.
---

# Capturing rules

This system improves because lessons are written where the next session
will read them, and because a lesson that can be checked becomes a check. A
correction that stays in the conversation is paid for again.

## Where it goes

Ask two questions: must another agent follow it, and can a machine hold it?

| It is | It goes in |
|---|---|
| A rule every agent must follow, from the owner | `docs/guardrails/standing-rules.md`, under its section, in a commit |
| A technical rule about the code (naming, layout, a banned import) | A numbered rule in `AGENTS.md`, and a lint rule or test if one can be written |
| A procedure learned from a release | `docs/runbooks/`, linked to the change-log entry that taught it |
| A number that should have been watched, or any loose end | An entry in `docs/todo.md` |
| A reviewer's question that should be asked every time | `docs/guardrails/review-checklist.md` |
| A choice between designs | An ADR ([decision-records](../decision-records/SKILL.md)) |
| Something only this agent needs: its tools, its access, which model it uses for what | That agent's private memory |
| What was just built, merged or released | Nowhere new. The plan and git already record it |

When in doubt between memory and the repository, choose the repository. A
second agent, or the same agent after its memory is pruned, reads only the
repository.

## How to write the rule

- **The owner's words where they gave them.** A rule the agent inferred is
  written as the agent's reading and labelled so.
- **One or two sentences, imperative.** "Never amend." not a paragraph of
  history.
- **The reason, briefly, when it is not obvious**, and the date and incident
  when there was one. A rule with its reason can be judged later; a rule
  without one is either followed blindly or dropped.
- **Rules only.** No status, no account of what was built. The standing
  rules file is loaded into every session; every line costs attention in all
  of them.
- **Weigh soft feedback as what it is.** A passing remark is not a standing
  rule. If it is unclear whether something was an instruction or a comment,
  ask once, and carry on.

## Make it a check when it can be

For each new rule, ask whether a check could have caught the thing that
prompted it. If so, write the check in the same change:

1. A test that breaks the rule and asserts on the diagnostic.
2. The check, called through a Make target.
3. A row in `docs/guardrails/enforcement.md`.

A rule that has been broken twice while written down has shown that writing
it down is not enough.

## Keeping the rules true

- A rule the owner withdraws is deleted, not left to be half-followed.
- A caution that no longer has a reason is dropped. The exception is a
  caution about a risky or irreversible action: that stays until the owner
  lifts it, whoever wrote it.
- When the standing rules and a memory disagree, the repository wins and the
  memory is corrected.
- Prune private memory of dated status. An index that is half history hides
  the half that matters.
