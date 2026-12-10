"""Tests for repocheck. Run with `make test-tools`.

Each test builds a small valid repository in a temporary directory, breaks
one thing, and asserts on the diagnostic. A checker nobody tests is a
convention with extra steps.
"""

import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import repocheck

FENCE = "`" * 3
OPEN = "{" * 2
CLOSE = "}" * 2

VALID = {
    "AGENTS.md": (
        "# AGENTS.md\n\n@docs/guardrails/standing-rules.md\n\n"
        "Run `make docs-check`.\n\n"
        "| Skill | Use when |\n|---|---|\n"
        "| `.agents/skills/demo/SKILL.md` | demo |\n"
    ),
    "Makefile": "docs-check: ## check\n\ttrue\n\nci: docs-check\n",
    ".agents/skills/demo/SKILL.md": (
        "---\nname: demo\ndescription: Use when demonstrating.\n---\n\n# Demo\n"
    ),
    "docs/README.md": (
        "# Docs\n\n- [rules](guardrails/standing-rules.md)\n"
        "- [plan](plan/README.md)\n"
        "- [decisions](architecture/decisions/README.md)\n"
    ),
    "docs/guardrails/standing-rules.md": "# Standing rules\n\n## Git\n\n1. No merges.\n",
    "docs/plan/README.md": (
        "# Plan\n\n## Status\n\n| Workstream | Status |\n|---|---|\n"
        "| [ws-01](workstreams/ws-01-first.md) | next |\n\n"
        "[register](open-decisions.md)\n"
    ),
    "docs/plan/open-decisions.md": (
        "# Open decisions\n\n| # | Decision |\n|---|---|\n| 1 | a |\n| 2 | b |\n"
    ),
    "docs/plan/workstreams/ws-01-first.md": (
        "# First\n\n### Task 1: thing\n\n- [ ] **Step 1: test**\n"
    ),
    "docs/architecture/decisions/README.md": (
        "# Decisions\n\n- [ADR-0001](ADR-0001-first.md)\n"
    ),
    "docs/architecture/decisions/ADR-0001-first.md": (
        "# ADR-0001: First\n\n**Status:** Accepted · **Date:** 2026-01-01\n"
    ),
}

SYMLINKS = {"CLAUDE.md": "AGENTS.md", ".claude/skills": "../.agents/skills"}


class Tree:
    """A temporary repository built from VALID plus a test's changes."""

    def __init__(self, changes=None, remove=(), symlinks=None):
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        files = dict(VALID)
        files.update(changes or {})

        for name in remove:
            files.pop(name, None)

        for name, text in files.items():
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text, encoding="utf-8")

        links = dict(SYMLINKS) if symlinks is None else symlinks

        for name, target in links.items():
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            os.symlink(target, path)

    def check(self):
        return repocheck.check(self.root)

    def close(self):
        self._tmp.cleanup()


class RepocheckTest(unittest.TestCase):
    def diagnostics(self, **kwargs):
        tree = Tree(**kwargs)
        self.addCleanup(tree.close)

        return tree.check()

    def assertReports(self, needle, **kwargs):
        found = self.diagnostics(**kwargs)
        self.assertTrue(
            any(needle in line for line in found),
            f"expected a diagnostic containing {needle!r}, got {found}",
        )

    def assertClean(self, **kwargs):
        self.assertEqual([], self.diagnostics(**kwargs))

    def testValidTreeIsClean(self):
        self.assertClean()

    # -- links ---------------------------------------------------------------

    def testBrokenRelativeLinkIsReported(self):
        self.assertReports(
            "docs/guardrails/standing-rules.md:3: link target does not exist: gone.md",
            changes={
                "docs/guardrails/standing-rules.md": "# Standing rules\n\n[x](gone.md)\n"
            },
        )

    def testMissingHeadingFragmentIsReported(self):
        self.assertReports(
            "no heading #spend in docs/guardrails/standing-rules.md",
            changes={
                "docs/README.md": VALID["docs/README.md"]
                + "- [spend](guardrails/standing-rules.md#spend)\n"
            },
        )

    def testHeadingFragmentResolves(self):
        self.assertClean(
            changes={
                "docs/README.md": VALID["docs/README.md"]
                + "- [git](guardrails/standing-rules.md#git)\n"
                + "- [top](#docs)\n"
            },
        )

    def testHeadingSlugsFollowGitHub(self):
        text = "# A\n\n## The `owner`'s machine — notes\n\n## Twice\n\n## Twice\n"
        self.assertEqual(
            {"a", "the-owners-machine--notes", "twice", "twice-1"},
            repocheck.heading_slugs(text),
        )

    def testLinksInsideCodeAreIgnored(self):
        self.assertClean(
            changes={
                "docs/guardrails/standing-rules.md": (
                    "# Standing rules\n\n`[x](gone.md)`\n\n"
                    f"{FENCE}\n[y](gone-too.md)\n{FENCE}\n"
                )
            },
        )

    def testExternalLinksAreNotFetched(self):
        self.assertClean(
            changes={
                "docs/guardrails/standing-rules.md": (
                    "# Standing rules\n\n[x](https://example.com/a) [m](mailto:a@example.com)\n"
                )
            },
        )

    # -- reachability --------------------------------------------------------

    def testDocumentNotReachableFromTheIndexIsReported(self):
        self.assertReports(
            "docs/orphan.md: not reachable from docs/README.md",
            changes={"docs/orphan.md": "# Orphan\n"},
        )

    # -- the plan ------------------------------------------------------------

    def testWorkstreamMissingFromStatusTableIsReported(self):
        self.assertReports(
            "docs/plan/workstreams/ws-02-second.md: not linked from docs/plan/README.md",
            changes={
                "docs/plan/workstreams/ws-02-second.md": "# Second\n",
                # Reachable another way, so only the status-table rule fires.
                "docs/plan/workstreams/ws-01-first.md": VALID[
                    "docs/plan/workstreams/ws-01-first.md"
                ]
                + "\n[next](ws-02-second.md)\n",
            },
        )

    def testDoneTaskWithUntickedStepIsReported(self):
        self.assertReports(
            "docs/plan/workstreams/ws-01-first.md:5: unticked step under a task marked done",
            changes={
                "docs/plan/workstreams/ws-01-first.md": (
                    "# First\n\n### Task 1: thing — **done**\n\n- [ ] **Step 1: test**\n"
                )
            },
        )

    def testArchivedOriginalStepsAreNotAClaim(self):
        self.assertClean(
            changes={
                "docs/plan/workstreams/ws-01-first.md": (
                    "# First\n\n### Task 1: thing — **done**\n\n- [x] built another way\n\n"
                    "### Task 1 (original steps): thing\n\n- [ ] **Step 1: test**\n"
                )
            },
        )

    def testDuplicateDecisionNumberIsReported(self):
        self.assertReports(
            "docs/plan/open-decisions.md:7: decision 2 appears twice",
            changes={
                "docs/plan/open-decisions.md": VALID["docs/plan/open-decisions.md"]
                + "| 2 | c |\n"
            },
        )

    # -- decision records ----------------------------------------------------

    def testDuplicateAdrNumberIsReported(self):
        self.assertReports(
            "ADR number 0001 is used by 2 files",
            changes={
                "docs/architecture/decisions/ADR-0001-second.md": (
                    "# ADR-0001: Second\n\n**Status:** Proposed\n"
                ),
                "docs/architecture/decisions/README.md": (
                    "# Decisions\n\n- [a](ADR-0001-first.md)\n- [b](ADR-0001-second.md)\n"
                ),
            },
        )

    def testAdrTitleMustCarryItsNumber(self):
        self.assertReports(
            "ADR-0001-first.md:1: title must start with '# ADR-0001: '",
            changes={
                "docs/architecture/decisions/ADR-0001-first.md": (
                    "# ADR-0002: First\n\n**Status:** Accepted\n"
                )
            },
        )

    def testAdrNeedsAStatus(self):
        self.assertReports(
            "ADR-0001-first.md: no **Status:** line",
            changes={
                "docs/architecture/decisions/ADR-0001-first.md": "# ADR-0001: First\n"
            },
        )

    def testMisnamedDecisionFileIsReported(self):
        self.assertReports(
            "docs/architecture/decisions/notes.md: not named ADR-NNNN-<slug>.md",
            changes={
                "docs/architecture/decisions/notes.md": "# Notes\n",
                "docs/architecture/decisions/README.md": (
                    "# Decisions\n\n- [a](ADR-0001-first.md)\n- [n](notes.md)\n"
                ),
            },
        )

    # -- agent entry points --------------------------------------------------

    def testClaudeMdMustBeASymlinkToAgentsMd(self):
        self.assertReports(
            "CLAUDE.md: must be a symlink to AGENTS.md",
            changes={"CLAUDE.md": "# A copy that will drift\n"},
            symlinks={".claude/skills": "../.agents/skills"},
        )

    def testSkillsSymlinkIsRequired(self):
        self.assertReports(
            ".claude/skills: must be a symlink to ../.agents/skills",
            symlinks={"CLAUDE.md": "AGENTS.md"},
        )

    def testAgentsMdMustLoadTheStandingRules(self):
        self.assertReports(
            "AGENTS.md: does not load @docs/guardrails/standing-rules.md",
            changes={
                "AGENTS.md": "# AGENTS.md\n\n`.agents/skills/demo/SKILL.md`\n",
            },
        )

    def testSkillNameMustMatchItsDirectory(self):
        self.assertReports(
            ".agents/skills/demo/SKILL.md: frontmatter name 'other' is not the directory name 'demo'",
            changes={
                ".agents/skills/demo/SKILL.md": "---\nname: other\ndescription: x\n---\n"
            },
        )

    def testSkillNeedsADescription(self):
        self.assertReports(
            ".agents/skills/demo/SKILL.md: frontmatter has no description",
            changes={".agents/skills/demo/SKILL.md": "---\nname: demo\n---\n"},
        )

    def testSkillMustBeListedInAgentsMd(self):
        self.assertReports(
            ".agents/skills/hidden/SKILL.md: not listed in AGENTS.md",
            changes={
                ".agents/skills/hidden/SKILL.md": "---\nname: hidden\ndescription: x\n---\n"
            },
        )

    # -- the command contract ------------------------------------------------

    def testDocumentedMakeTargetMustExist(self):
        self.assertReports(
            "AGENTS.md:5: `make deploy` names a target the Makefile does not define",
            changes={
                "AGENTS.md": VALID["AGENTS.md"].replace(
                    "make docs-check", "make deploy"
                )
            },
        )

    def testMakeInProseIsNotACommand(self):
        self.assertClean(
            changes={
                "AGENTS.md": VALID["AGENTS.md"] + "\nWe make sure and make progress.\n"
            },
        )

    def testMakeArgumentsAreNotTargets(self):
        self.assertClean(
            changes={
                "AGENTS.md": VALID["AGENTS.md"]
                + f"\n`make docs-check BASE=main`\n\n{FENCE}\nmake ci    everything CI runs\n{FENCE}\n"
            },
        )

    def testWorkflowMakeTargetMustExist(self):
        self.assertReports(
            ".github/workflows/ci.yaml:3: `make lint` names a target the Makefile does not define",
            changes={
                ".github/workflows/ci.yaml": "jobs:\n  a:\n    run: make lint\n",
            },
        )

    def testWorkflowActionsArePinnedToACommit(self):
        self.assertReports(
            ".github/workflows/ci.yaml:2: action actions/checkout@v4 is not pinned to a commit",
            changes={
                ".github/workflows/ci.yaml": (
                    "steps:\n  - uses: actions/checkout@v4\n"
                    "  - uses: actions/checkout@" + "a" * 40 + " # v4\n"
                    "  - uses: ./.github/actions/setup\n"
                ),
            },
        )

    # -- adoption ------------------------------------------------------------

    def testUnfilledPlaceholderIsReported(self):
        self.assertReports(
            "docs/guardrails/standing-rules.md:3: unfilled placeholder",
            changes={
                "docs/guardrails/standing-rules.md": (
                    f"# Standing rules\n\nThe owner is {OPEN}OWNER{CLOSE}.\n"
                )
            },
        )

    # -- configured checks ---------------------------------------------------

    def testComponentNeedsItsDocs(self):
        config = json.dumps({"component_roots": ["app"]})
        self.assertReports(
            "app/billing: no docs/billing/README.md",
            changes={
                "tools/repocheck/config.json": config,
                "app/billing/main.txt": "x\n",
            },
        )

    def testComponentWithDocsIsClean(self):
        config = json.dumps({"component_roots": ["app"]})
        self.assertClean(
            changes={
                "tools/repocheck/config.json": config,
                "app/billing/main.txt": "x\n",
                "docs/billing/README.md": "# Billing\n",
                "docs/README.md": VALID["docs/README.md"]
                + "- [b](billing/README.md)\n",
            },
        )

    def testPackageNeedsItsDocFile(self):
        config = json.dumps(
            {
                "package_docs": [
                    {
                        "roots": ["lib"],
                        "contains": "*.go",
                        "ignore": "*_test.go",
                        "requires": "doc.go",
                    }
                ]
            }
        )
        found = self.diagnostics(
            changes={
                "tools/repocheck/config.json": config,
                "lib/a/a.go": "package a\n",
                "lib/b/b.go": "package b\n",
                "lib/b/doc.go": "package b\n",
                "lib/c/c_test.go": "package c\n",
            },
        )
        self.assertEqual(["lib/a: has *.go files and no doc.go"], found)


if __name__ == "__main__":
    unittest.main()
