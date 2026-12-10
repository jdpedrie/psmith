#!/usr/bin/env bash
# Verifies that the per-machine tools match the floors in AGENTS.md.
#
# `make setup` runs this before installing hooks, so a mismatched tool is
# reported once, by name and version, instead of surfacing later as a
# confusing lint or build failure. It never installs anything: what to
# install is a platform decision, and silently upgrading a developer's
# toolchain is worse than telling them what is wrong.
#
# Repo-pinned tools are deliberately absent: the Makefile pins each and
# installs it into .bin/tools.
set -uo pipefail

cd "$(dirname "$0")/.."

failed=0

# name | command | version-extraction (sed, one group) | minimum
#
# Add a row for every per-machine tool the stack needs, in the commit that
# starts using it, and the matching row in the AGENTS.md toolchain table.
TOOLS=(
	"python3|python3 --version|Python \\([0-9.]*\\).*|3.9.0"
	"pre-commit|pre-commit --version|pre-commit \\([0-9.]*\\).*|3.3.0"
	"go|go version|go version go\\([0-9.]*\\).*|1.25.5"
	"buf|buf --version|\\([0-9.]*\\).*|1.63.0"
	"sqlc|sqlc version|v\\([0-9.]*\\).*|1.30.0"
	"goose|goose --version|goose version: v\\([0-9.]*\\).*|3.27.0"
	"swift|swift --version|.*Apple Swift version \\([0-9.]*\\).*|6.3.0"
	"xcodegen|xcodegen --version|Version: \\([0-9.]*\\).*|2.45.0"
)

# Tools with no meaningful version floor; presence is the whole requirement.
PRESENCE_ONLY=(git make docker)

version_ge() {
	[ "$1" = "$2" ] || [ "$(printf '%s\n%s\n' "$2" "$1" | sort -V | head -n1)" = "$2" ]
}

for spec in "${TOOLS[@]}"; do
	IFS='|' read -r name cmd extract minimum <<<"${spec}"

	if ! command -v "${name}" >/dev/null 2>&1; then
		echo "check-tools: MISSING ${name} (need >= ${minimum})" >&2
		failed=1
		continue
	fi

	raw=$(eval "${cmd}" 2>&1 | head -n1)
	got=$(printf '%s' "${raw}" | sed -n "s/${extract}/\1/p" | head -n1)

	if [ -z "${got}" ]; then
		echo "check-tools: UNKNOWN ${name}: could not read a version from '${raw}'" >&2
		failed=1
		continue
	fi

	if version_ge "${got}" "${minimum}"; then
		printf 'check-tools: ok       %-12s %s (>= %s)\n' "${name}" "${got}" "${minimum}"
	else
		echo "check-tools: TOO OLD ${name} ${got} (need >= ${minimum})" >&2
		failed=1
	fi
done

for name in "${PRESENCE_ONLY[@]}"; do
	if command -v "${name}" >/dev/null 2>&1; then
		printf 'check-tools: ok       %-12s present\n' "${name}"
	else
		echo "check-tools: MISSING ${name}" >&2
		failed=1
	fi
done

exit "${failed}"
