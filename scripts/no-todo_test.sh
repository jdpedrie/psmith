#!/usr/bin/env bash
# Tests scripts/no-todo.sh against a throwaway repository.
#
# The marker words are assembled at runtime so this file does not contain
# them and needs no exemption of its own.
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "${tmp}"' EXIT

marker="TO""DO"
fix="FIX""ME"
failed=0

mkdir -p "${tmp}/scripts"
cp "${here}/no-todo.sh" "${tmp}/scripts/no-todo.sh"
git -C "${tmp}" init -q

expect() {
	want=$1
	name=$2
	bash "${tmp}/scripts/no-todo.sh" >/dev/null 2>&1
	got=$?

	if [ "${got}" -ne "${want}" ]; then
		echo "no-todo_test: FAIL ${name}: exit ${got}, want ${want}" >&2
		failed=1
	else
		echo "no-todo_test: ok   ${name}"
	fi
}

echo "x = 1" >"${tmp}/a.py"
expect 0 "a clean tree passes"

echo "# ${marker}: handle the error case" >"${tmp}/a.py"
expect 1 "a bare marker fails"

echo "# ${marker}(PROJ-12): widen once decision 3 lands" >"${tmp}/a.py"
expect 0 "a marker naming a ticket passes"

echo "# ${marker}(sam): revisit after the benchmark" >"${tmp}/a.py"
expect 0 "a marker naming an owner passes"

echo "# ${marker}(PROJ-12): one thing. ${marker}: another" >"${tmp}/a.py"
expect 1 "a tracked marker does not excuse a bare one on the same line"

echo "# ${fix}(PROJ-12): this form is never allowed" >"${tmp}/a.py"
expect 1 "the other markers fail in any form"

echo "x = 1" >"${tmp}/a.py"
echo "Prose may discuss a ${marker} freely." >"${tmp}/notes.md"
expect 0 "markdown is out of scope"

exit "${failed}"
