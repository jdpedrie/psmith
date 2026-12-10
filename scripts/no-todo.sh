#!/usr/bin/env bash
# Rejects untracked work markers in code.
#
# A bare TODO is a decision deferred to nobody. This repository is built
# mostly by agents, and an agent that can leave "TODO: handle the error case"
# behind will leave it behind and then report the task complete. So the rule
# is not "no markers" but "no *untracked* markers": a marker must name the
# ticket or the person who will resolve it, which makes it greppable and puts
# it in front of a reviewer.
#
#   TODO(PROJ-123): widen the ladder once decision 3 lands   -> allowed
#   TODO(sam): revisit after the benchmark                   -> allowed
#   TODO: fix this                                           -> rejected
#   FIXME and XXX in any form                                -> rejected
#
# Markdown is out of scope: prose about future work is what the plan and the
# ADRs are for, and a document that discusses these markers should be able to
# name them. Untracked-but-not-ignored files are in scope, so the check fails
# before the commit rather than after it.
#
# Written for bash 3.2, which is what macOS ships: no mapfile, no grep -P.
set -uo pipefail

cd "$(dirname "$0")/.."

candidates=$(
	git grep --untracked --no-color -nIE '(TODO|FIXME|XXX)' -- \
		. \
		':!*.md' \
		':!scripts/no-todo.sh' \
		':!.pre-commit-config.yaml' \
		2>/dev/null
)

scanned=$(git ls-files --cached --others --exclude-standard -- . ':!*.md' | wc -l | tr -d ' ')

if [ -z "${candidates}" ]; then
	echo "no-todo: ${scanned} files clean"
	exit 0
fi

offenders=""

while IFS= read -r line; do
	[ -n "${line}" ] || continue

	# Remove every *tracked* marker, then see whether a marker remains.
	stripped=$(printf '%s' "${line}" | sed -E 's/TODO\([^)[:space:]]+\)//g')

	case "${stripped}" in
	*TODO* | *FIXME* | *XXX*)
		offenders="${offenders}${line}
"
		;;
	esac
done <<CANDIDATES
${candidates}
CANDIDATES

if [ -n "${offenders}" ]; then
	echo "no-todo: FAIL: untracked work markers" >&2
	printf '%s' "${offenders}" | sed 's/^/    /' >&2
	echo "no-todo: use TODO(<ticket-or-owner>): ..., or resolve it" >&2
	exit 1
fi

echo "no-todo: ${scanned} files clean"
