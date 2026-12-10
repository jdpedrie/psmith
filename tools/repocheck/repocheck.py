#!/usr/bin/env python3
"""repocheck enforces the repository's documentation and planning contract.

The rules it holds all decay silently: a link that rotted when a file moved,
a document nobody indexed, a status table that still says "next" about work
that is finished, two decision records with one number, a skill no agent is
told about, a command a document names that no longer exists. None of them
breaks a build, so none of them is noticed, which is why they are checked
mechanically (docs/guardrails/documentation-policy.md).

It reports every problem in one run and exits 1 if there is any. It needs
only the Python standard library (3.9 or later), so it runs in a pre-commit
hook on any machine. `make docs-check` is the entry point; `make test-tools`
runs its tests.
"""

import argparse
import fnmatch
import json
import os
import re
import subprocess
import sys
import urllib.parse
from pathlib import Path

DOCS_INDEX = "docs/README.md"
PLAN_DIR = "docs/plan"
PLAN_INDEX = "docs/plan/README.md"
WORKSTREAMS = "docs/plan/workstreams"
DECISION_REGISTER = "docs/plan/open-decisions.md"
ADR_DIR = "docs/architecture/decisions"
STANDING_RULES = "docs/guardrails/standing-rules.md"
SKILLS_DIR = ".agents/skills"
CONFIG = "tools/repocheck/config.json"

# Directories never walked when the tree is not a git repository. In one, git
# decides: whatever .gitignore excludes is out of scope.
SKIP_DIRS = {
    ".git",
    ".bin",
    ".venv",
    "node_modules",
    "scratch",
    "vendor",
    "target",
    "dist",
    "__pycache__",
    ".pytest_cache",
    ".ruff_cache",
}

ADR_NAME = re.compile(r"^ADR-(\d{4})-[a-z0-9][a-z0-9-]*\.md$")
ADR_STATUS = re.compile(
    r"\*\*Status:\*\*\s*(Proposed|Accepted|Rejected|Deprecated|Superseded)"
)
FENCE = re.compile(r"^\s*(`{3,}|~{3,})")
HEADING = re.compile(r"^(#{1,6})\s+(.*?)\s*#*\s*$")
INLINE_CODE = re.compile(r"(`+)(.+?)\1")
LINK = re.compile(r"\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+\"[^\"]*\")?\s*\)")
LINK_DEFINITION = re.compile(r"^\s{0,3}\[[^\]]+\]:\s*<?(\S+?)>?(?:\s|$)")
ANCHOR = re.compile(r"<a\s+(?:id|name)=\"([^\"]+)\"")
SCHEME = re.compile(r"^[a-zA-Z][a-zA-Z0-9+.-]*:")
TASK = re.compile(r"^###\s+Task\b")
UNTICKED = re.compile(r"^\s*[-*]\s+\[ \]")
DECISION_ROW = re.compile(r"^\|\s*([0-9]+[a-z]?)\s*\|")
MAKE_TARGET = re.compile(r"^[a-z][a-z0-9_-]*$")
MAKE_IN_SPAN = re.compile(r"^(?:\$\s+)?make\s+(.*)$")
MAKE_IN_FENCE = re.compile(r"^\s*(?:\$\s+)?make\s+(\S+)")
MAKE_IN_YAML = re.compile(r"(?:^|[\s;&|(])make\s+([^#\n]*)")
MAKEFILE_RULE = re.compile(r"^([A-Za-z0-9_.-][A-Za-z0-9_. -]*):(?!=)", re.MULTILINE)
USES = re.compile(r"^\s*-?\s*uses:\s*(\S+)")
PINNED = re.compile(r"@[0-9a-f]{40}$")
PLACEHOLDER = re.compile(r"\{\{[A-Z][A-Z0-9_]*\}\}")


def list_files(root):
    """Returns every file in scope, as sorted repository-relative paths."""
    try:
        out = subprocess.run(
            [
                "git",
                "-C",
                str(root),
                "ls-files",
                "--cached",
                "--others",
                "--exclude-standard",
                "-z",
            ],
            capture_output=True,
            check=True,
        ).stdout.decode("utf-8", "replace")
        inside = (
            subprocess.run(
                ["git", "-C", str(root), "rev-parse", "--show-prefix"],
                capture_output=True,
                check=True,
            )
            .stdout.decode()
            .strip()
        )
        if inside == "":
            names = [n for n in out.split("\0") if n]
            return sorted(
                n for n in names if (root / n).exists() or (root / n).is_symlink()
            )
    except (OSError, subprocess.CalledProcessError):
        pass

    found = []

    for base, dirs, files in os.walk(root):
        dirs[:] = [d for d in dirs if d not in SKIP_DIRS]
        rel = os.path.relpath(base, root)

        for name in files + [d for d in dirs if os.path.islink(os.path.join(base, d))]:
            found.append(name if rel == "." else f"{rel}/{name}".replace(os.sep, "/"))

    return sorted(found)


def read_text(path):
    """Returns the file's text, or None when it is not a readable text file."""
    if path.is_symlink() or not path.is_file() or path.stat().st_size > 1_000_000:
        return None

    try:
        return path.read_text(encoding="utf-8")
    except (UnicodeDecodeError, OSError):
        return None


def prose_lines(text):
    """Yields (number, line, in_fence) for each line, tracking code fences."""
    fence = None

    for number, line in enumerate(text.splitlines(), start=1):
        match = FENCE.match(line)

        if match and fence is None:
            fence = match.group(1)[0]
            yield number, line, True
            continue

        if match and fence == match.group(1)[0]:
            fence = None
            yield number, line, True
            continue

        yield number, line, fence is not None


def slug(heading):
    """Returns the fragment GitHub gives a heading."""
    text = re.sub(r"!?\[([^\]]*)\]\([^)]*\)", r"\1", heading)
    text = re.sub(r"[`*]", "", text).strip().lower()
    text = re.sub(r"[^\w\- ]", "", text)

    return text.replace(" ", "-")


def heading_slugs(text):
    """Returns every fragment a link into this document may name."""
    seen = {}
    slugs = set()

    for _, line, in_fence in prose_lines(text):
        if in_fence:
            continue

        for anchor in ANCHOR.findall(line):
            slugs.add(anchor.lower())

        match = HEADING.match(line)

        if not match:
            continue

        base = slug(match.group(2))
        count = seen.get(base, 0)
        seen[base] = count + 1
        slugs.add(base if count == 0 else f"{base}-{count}")

    return slugs


def links(text):
    """Yields (line number, target) for every link outside code."""
    for number, line, in_fence in prose_lines(text):
        if in_fence:
            continue

        bare = INLINE_CODE.sub(lambda m: " " * len(m.group(0)), line)

        for match in LINK.finditer(bare):
            yield number, match.group(1)

        definition = LINK_DEFINITION.match(bare)

        if definition:
            yield number, definition.group(1)


class Checker:
    """Runs every check over one repository root and collects diagnostics."""

    def __init__(self, root):
        self.root = Path(root).resolve()
        self.files = list_files(self.root)
        self.markdown = [f for f in self.files if f.endswith(".md")]
        self.texts = {}
        self.slugs = {}
        self.edges = {}
        self.out = []

    def text(self, name):
        if name not in self.texts:
            self.texts[name] = read_text(self.root / name)

        return self.texts[name]

    def report(self, where, message):
        self.out.append(f"{where}: {message}")

    def run(self):
        self.check_links()
        self.check_reachable()
        self.check_plan()
        self.check_decision_register()
        self.check_adrs()
        self.check_agent_entry()
        self.check_skills()
        self.check_make_targets()
        self.check_workflows()
        self.check_placeholders()
        self.check_configured()

        return sorted(set(self.out))

    # -- links and the index -------------------------------------------------

    def check_links(self):
        for name in self.markdown:
            text = self.text(name)

            if text is None:
                continue

            self.edges[name] = set()

            for number, target in links(text):
                self.check_link(name, number, target)

    def check_link(self, name, number, target):
        if SCHEME.match(target):
            return

        path, _, fragment = target.partition("#")
        path = urllib.parse.unquote(path)

        if path == "":
            dest = name
        elif path.startswith("/"):
            dest = os.path.normpath(path.lstrip("/"))
        else:
            dest = os.path.normpath(os.path.join(os.path.dirname(name), path))

        dest = dest.replace(os.sep, "/")

        if dest.startswith("..") or not (self.root / dest).exists():
            self.report(f"{name}:{number}", f"link target does not exist: {target}")
            return

        if not dest.endswith(".md") or (self.root / dest).is_dir():
            return

        self.edges[name].add(dest)

        if fragment == "":
            return

        if dest not in self.slugs:
            self.slugs[dest] = heading_slugs(self.text(dest) or "")

        if urllib.parse.unquote(fragment).lower() not in self.slugs[dest]:
            self.report(f"{name}:{number}", f"no heading #{fragment} in {dest}")

    def check_reachable(self):
        if self.text(DOCS_INDEX) is None:
            self.report(
                DOCS_INDEX, "missing: it is the index every document is reached from"
            )
            return

        seen = {DOCS_INDEX}
        queue = [DOCS_INDEX]

        while queue:
            for dest in self.edges.get(queue.pop(), ()):
                if dest not in seen:
                    seen.add(dest)
                    queue.append(dest)

        for name in self.markdown:
            if name.startswith("docs/") and name not in seen:
                self.report(
                    name, f"not reachable from {DOCS_INDEX}; link it from an index"
                )

    # -- the plan ------------------------------------------------------------

    def check_plan(self):
        listed = self.edges.get(PLAN_INDEX, set())

        for name in self.markdown:
            if not name.startswith(PLAN_DIR + "/"):
                continue

            if name.startswith(WORKSTREAMS + "/ws-") and name not in listed:
                self.report(
                    name,
                    f"not linked from {PLAN_INDEX}; every workstream has a row in its status table",
                )

            self.check_done_tasks(name)

    def check_done_tasks(self, name):
        done = False

        for number, line, in_fence in prose_lines(self.text(name) or ""):
            if in_fence:
                continue

            heading = HEADING.match(line)

            if heading and len(heading.group(1)) <= 3:
                # An archived "(original steps)" section is the plan as first
                # written, not a claim about what was built.
                done = (
                    bool(TASK.match(line))
                    and "**done**" in line.lower()
                    and "(original steps)" not in line.lower()
                )
                continue

            if done and UNTICKED.match(line):
                self.report(
                    f"{name}:{number}",
                    "unticked step under a task marked done; tick it, or archive the list "
                    "under 'Task N (original steps)'",
                )

    def check_decision_register(self):
        seen = set()

        for number, line, in_fence in prose_lines(self.text(DECISION_REGISTER) or ""):
            row = None if in_fence else DECISION_ROW.match(line)

            if not row:
                continue

            if row.group(1) in seen:
                self.report(
                    f"{DECISION_REGISTER}:{number}",
                    f"decision {row.group(1)} appears twice",
                )

            seen.add(row.group(1))

    # -- decision records ----------------------------------------------------

    def check_adrs(self):
        numbers = {}

        for name in self.markdown:
            if os.path.dirname(name) != ADR_DIR or name.endswith("/README.md"):
                continue

            match = ADR_NAME.match(os.path.basename(name))

            if not match:
                self.report(name, "not named ADR-NNNN-<slug>.md")
                continue

            number = match.group(1)
            numbers.setdefault(number, []).append(name)
            text = self.text(name) or ""
            first = text.splitlines()[0] if text else ""

            if not first.startswith(f"# ADR-{number}: "):
                self.report(f"{name}:1", f"title must start with '# ADR-{number}: '")

            if not ADR_STATUS.search(text):
                self.report(
                    name,
                    "no **Status:** line (Proposed, Accepted, Rejected, Deprecated or Superseded)",
                )

        for number, names in numbers.items():
            if len(names) > 1:
                self.report(
                    ADR_DIR,
                    f"ADR number {number} is used by {len(names)} files: {', '.join(sorted(names))}",
                )

    # -- agent entry points --------------------------------------------------

    def check_agent_entry(self):
        agents = self.text("AGENTS.md")

        if agents is None:
            self.report("AGENTS.md", "missing")
        elif "@" + STANDING_RULES not in agents:
            self.report("AGENTS.md", f"does not load @{STANDING_RULES}")

        self.check_symlink("CLAUDE.md", "AGENTS.md")
        self.check_symlink(".claude/skills", "../" + SKILLS_DIR)

    def check_symlink(self, name, target):
        path = self.root / name

        if not path.is_symlink() or os.readlink(path) != target:
            self.report(
                name,
                f"must be a symlink to {target}, so there is one copy and it cannot drift",
            )

    def check_skills(self):
        base = self.root / SKILLS_DIR
        agents = self.text("AGENTS.md") or ""

        if not base.is_dir():
            return

        for entry in sorted(base.iterdir()):
            if not entry.is_dir():
                continue

            name = f"{SKILLS_DIR}/{entry.name}/SKILL.md"
            text = self.text(name)

            if text is None:
                self.report(f"{SKILLS_DIR}/{entry.name}", "no SKILL.md")
                continue

            meta = frontmatter(text)

            if meta.get("name") != entry.name:
                self.report(
                    name,
                    f"frontmatter name {meta.get('name')!r} is not the directory name {entry.name!r}",
                )

            if not meta.get("description"):
                self.report(
                    name,
                    "frontmatter has no description; it is how an agent finds the skill",
                )

            if name not in agents:
                self.report(name, "not listed in AGENTS.md")

    # -- the command contract ------------------------------------------------

    def check_make_targets(self):
        makefile = self.text("Makefile")

        if makefile is None:
            return

        defined = set()

        for rule in MAKEFILE_RULE.findall(makefile):
            defined.update(rule.split())

        for name in self.markdown:
            for number, target in self.documented_targets(name):
                self.check_target(name, number, target, defined)

        for name in self.files:
            if name != ".pre-commit-config.yaml" and not is_workflow(name):
                continue

            for number, line in enumerate(
                (self.text(name) or "").splitlines(), start=1
            ):
                if line.lstrip().startswith("#"):
                    continue

                for match in MAKE_IN_YAML.finditer(line):
                    for target in make_targets(match.group(1)):
                        self.check_target(name, number, target, defined)

    def documented_targets(self, name):
        for number, line, in_fence in prose_lines(self.text(name) or ""):
            if in_fence:
                # A fenced line is often a command followed by its
                # description, so only the first word after `make` is taken.
                match = MAKE_IN_FENCE.match(line)

                if match and MAKE_TARGET.match(match.group(1)):
                    yield number, match.group(1)

                continue

            for span in INLINE_CODE.finditer(line):
                match = MAKE_IN_SPAN.match(span.group(2).strip())

                if match:
                    for target in make_targets(match.group(1)):
                        yield number, target

    def check_target(self, name, number, target, defined):
        if target not in defined:
            self.report(
                f"{name}:{number}",
                f"`make {target}` names a target the Makefile does not define",
            )

    def check_workflows(self):
        for name in self.files:
            if not is_workflow(name):
                continue

            for number, line in enumerate(
                (self.text(name) or "").splitlines(), start=1
            ):
                match = USES.match(line)

                if not match:
                    continue

                action = match.group(1).strip("'\"")

                if action.startswith(("./", "docker://")):
                    continue

                if not PINNED.search(action):
                    self.report(
                        f"{name}:{number}",
                        f"action {action} is not pinned to a commit; a tag can be moved",
                    )

    # -- adoption ------------------------------------------------------------

    def check_placeholders(self):
        for name in self.files:
            for number, line in enumerate(
                (self.text(name) or "").splitlines(), start=1
            ):
                if PLACEHOLDER.search(line):
                    self.report(
                        f"{name}:{number}",
                        "unfilled placeholder; fill it in or run adopt again",
                    )

    # -- configured checks ---------------------------------------------------

    def check_configured(self):
        raw = self.text(CONFIG)

        if raw is None:
            return

        try:
            config = json.loads(raw)
        except ValueError as err:
            self.report(CONFIG, f"not valid JSON: {err}")
            return

        for base in config.get("component_roots", []):
            root = self.root / base

            if not root.is_dir():
                continue

            for entry in sorted(root.iterdir()):
                documented = (self.root / "docs" / entry.name / "README.md").is_file()

                if entry.is_dir() and not entry.name.startswith(".") and not documented:
                    self.report(
                        f"{base}/{entry.name}", f"no docs/{entry.name}/README.md"
                    )

        for rule in config.get("package_docs", []):
            self.check_package_docs(rule)

    def check_package_docs(self, rule):
        roots = tuple(r.rstrip("/") + "/" for r in rule.get("roots", []))
        excluded = tuple(e.rstrip("/") + "/" for e in rule.get("exclude", []))
        ignore = rule.get("ignore")
        by_dir = {}

        for name in self.files:
            if name.startswith(roots) and not name.startswith(excluded):
                by_dir.setdefault(os.path.dirname(name), []).append(
                    os.path.basename(name)
                )

        for directory, names in sorted(by_dir.items()):
            authored = [
                n
                for n in names
                if fnmatch.fnmatch(n, rule["contains"])
                and not (ignore and fnmatch.fnmatch(n, ignore))
            ]

            if authored and rule["requires"] not in names:
                self.report(
                    directory, f"has {rule['contains']} files and no {rule['requires']}"
                )


def frontmatter(text):
    """Returns the key/value pairs of a document's leading `---` block."""
    lines = text.splitlines()
    meta = {}

    if not lines or lines[0].strip() != "---":
        return meta

    for line in lines[1:]:
        if line.strip() == "---":
            break

        key, sep, value = line.partition(":")

        if sep:
            meta[key.strip()] = value.strip().strip("'\"")

    return meta


def make_targets(arguments):
    """Yields the targets in the words that follow `make`."""
    for word in arguments.split():
        if "=" in word or word.startswith("-"):
            continue

        if not MAKE_TARGET.match(word):
            return

        yield word


def is_workflow(name):
    return name.startswith(".github/workflows/") and name.endswith((".yaml", ".yml"))


def check(root):
    """Returns the sorted diagnostics for the repository at root."""
    return Checker(root).run()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=".", help="repository root (default: .)")
    args = parser.parse_args(argv)

    checker = Checker(args.root)
    found = checker.run()

    for line in found:
        print(f"repocheck: {line}", file=sys.stderr)

    if found:
        print(f"repocheck: FAIL: {len(found)} problem(s)", file=sys.stderr)
        return 1

    print(
        f"repocheck: {len(checker.markdown)} documents, {len(checker.files)} files: ok"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
