# ADR-0021: Project skills live in the repository

**Status:** Accepted · **Date:** 2026-07-28 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from the "Skills" section of `CLAUDE.md`, `AGENTS.md`, `.gitignore`, `tools/repocheck/repocheck.py`, `docs/guardrails/enforcement.md`, and commit `856d5be` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

A skill is a written workflow an agent follows: how to scaffold a plugin, how
to walk a feature through every layer. Ours lived in `~/.claude/skills/` on
one machine, outside the repository. The code moved and they did not.

Commit `856d5be` (2026-07-28) records what that cost. The skills "still said
`internal/`, `Reeve`, `reeved`, `ReeveKit`, and a flat `plugins/` package"
after two renames and a restructure. The add-plugin skill listed a `password`
config field type that never existed and 10 capability interfaces where there
were 16. Both Go skills showed testify, which the repo has never depended on.
The add-provider skill pointed at a plan file under `~/.claude/plans/` whose
name had been recycled for an unrelated plan. The mirror-screen skill gated
on two deleted docs and assumed Mac leads iOS, which is backwards (see
[ADR-0017](ADR-0017-ios-is-the-reference-client-and-shared-code-lives-in-psmithkit.md)).

The same commit states the cause: "nothing about a global skill file
participates in the diff that invalidates it."

## Decision

1. Project workflows are skills committed in this repository, one directory
   per skill with a `SKILL.md`. Today that is `.agents/skills/`.
2. `.claude/skills` is a symlink to `../.agents/skills`, so Claude Code and
   any other agent read one copy.
3. A change to layout, naming or a workflow a skill describes updates the
   skill in the same commit. `CLAUDE.md` says so under "Skills".
4. The five stack workflows are named `psmith-*`: `psmith-vertical-slice`,
   `psmith-add-plugin`, `psmith-add-provider`, `psmith-mirror-screen` and
   `psmith-screenshot-ios`.
5. A skill cites files in the repository. The add-provider skill points at
   `docs/design/providers.md`, not at a plan file in a home directory.
6. `.gitignore` ignores the contents of `.claude/` and unignores
   `.claude/skills`. `settings.local.json` stays out of git.

Points 1 and 2 changed shape on 2026-12-09. The skills moved from a real
`.claude/skills/` directory to `.agents/skills/` with the symlink, as part of
[ADR-0001](ADR-0001-agents-build-under-checked-guardrails.md). That move is
uncommitted today. The decision to keep them in the repository is the same.

## Alternatives considered

- Global skills in `~/.claude/skills/`. This is what we had. It drifted
  through two project renames and the `internal/` to `server/` move without
  anyone noticing, because no diff ever touched it.
- The sources record no other alternative that was weighed.

## Consequences

- A restructure that invalidates a skill shows up in the same diff, where a
  reviewer can see the skill wasn't updated.
- A fresh clone has the workflows. A second machine or a second agent needs
  no setup.
- Skills are now code review surface. A wrong skill is a defect in the repo.
- `make docs-check` holds the symlink (`check_symlink(".claude/skills", ...)`
  in `tools/repocheck/repocheck.py`) and holds that every skill is listed in
  `AGENTS.md` ([enforcement](../../guardrails/enforcement.md)).
- Nothing enforces point 3. No check knows that a renamed package appears in
  a skill. It is held by review and by the rule in `CLAUDE.md`.
- A skill that only makes sense for this repository is forbidden in
  `~/.claude/skills/`. Nothing enforces that either, since it is outside the
  tree.

## Reversal

Moving the skills back out is a file move and a `.gitignore` line. We see no
evidence that would justify it. The cost of the old arrangement is on record
in commit `856d5be`. Moving them to a different in-repo path is not a
reversal, as the 2026-12-09 move shows.
