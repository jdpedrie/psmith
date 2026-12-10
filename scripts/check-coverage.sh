#!/usr/bin/env bash
# Enforces docs/guardrails/coverage-critical.txt.
#
# That file lists the code where a wrong answer is silent and expensive.
# Everywhere else the ordinary TDD policy applies and the number is reported,
# not gated. A guardrail nobody checks is a comment; this is the check.
#
# For each entry it asks scripts/stack/coverage.sh for the entry's line
# coverage, which that script prints as a bare number on its last line of
# output. This script owns the rule; the stack script owns the measurement.
#
# An entry whose path does not exist yet is reported as pending, not failed,
# so the list can name code that has not been written. The counts are printed
# either way, so "0 enforced" is visible rather than silent. A missing *file*
# inside a directory that exists is not pending: it is a typo, or a rename
# the list was not told about, and excusing it would excuse it forever.
#
# Written for bash 3.2, which is what macOS ships.
set -uo pipefail

cd "$(dirname "$0")/.."

LIST=docs/guardrails/coverage-critical.txt
STACK=scripts/stack/coverage.sh
REQUIRED=100

if [ ! -f "${LIST}" ]; then
	echo "check-coverage: FAIL: ${LIST} is missing" >&2
	exit 1
fi

failed=0
enforced=0
pending=0

while IFS= read -r line || [ -n "${line}" ]; do
	case "${line}" in
	'' | '#'*) continue ;;
	esac

	entry="${line%%[[:space:]]*}"

	if [ ! -e "${entry}" ]; then
		parent=$(dirname "${entry}")

		case "$(basename "${entry}")" in
		*.*)
			if [ -d "${parent}" ]; then
				echo "check-coverage: FAIL ${entry}: the directory exists and the file does not" >&2
				echo "check-coverage:   a typo, or a rename this list was not told about" >&2
				failed=1
				continue
			fi
			;;
		esac

		printf 'check-coverage: pending  %-40s (not written yet)\n' "${entry}"
		pending=$((pending + 1))
		continue
	fi

	if ! output=$(bash "${STACK}" "${entry}" 2>&1); then
		echo "check-coverage: FAIL ${entry}: tests do not pass" >&2
		printf '%s\n' "${output}" | sed 's/^/    /' >&2
		failed=1
		continue
	fi

	got=$(printf '%s\n' "${output}" | tail -n 1 | tr -d '[:space:]%')

	case "${got}" in
	'' | *[!0-9.]* | *.*.*)
		echo "check-coverage: FAIL ${entry}: the stack script did not print a number as its last line" >&2
		printf '%s\n' "${output}" | sed 's/^/    /' >&2
		failed=1
		continue
		;;
	esac

	if awk -v got="${got}" -v req="${REQUIRED}" 'BEGIN { exit !(got + 0 >= req) }'; then
		printf 'check-coverage: ok       %-40s %s%%\n' "${entry}" "${got}"
		enforced=$((enforced + 1))
		continue
	fi

	echo "check-coverage: FAIL ${entry}: ${got}% is below ${REQUIRED}%" >&2
	printf '%s\n' "${output}" | sed '$d' | sed 's/^/    /' >&2
	echo "check-coverage:   cover it, or argue it off the list in a reviewed commit; do not lower the bar" >&2
	failed=1
done <"${LIST}"

if [ "${failed}" -ne 0 ]; then
	exit 1
fi

echo "check-coverage: ${enforced} enforced, ${pending} pending: ok"
