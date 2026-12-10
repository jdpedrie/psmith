#!/usr/bin/env bash
# Tests scripts/check-coverage.sh with a fake stack script, so the gate's own
# logic (pending, below the bar, failing tests, a mistyped path) is proven
# without any language toolchain.
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "${tmp}"' EXIT

failed=0

mkdir -p "${tmp}/scripts/stack" "${tmp}/docs/guardrails" \
	"${tmp}/lib/full" "${tmp}/lib/part" "${tmp}/lib/broken" "${tmp}/lib/noisy"
cp "${here}/check-coverage.sh" "${tmp}/scripts/check-coverage.sh"
: >"${tmp}/lib/full/scope.go"

cat >"${tmp}/scripts/stack/coverage.sh" <<'FAKE'
#!/usr/bin/env bash
case "$1" in
lib/full | lib/full/scope.go) echo "ok  lib/full 0.1s"; echo "100.0" ;;
lib/part) echo "87.5" ;;
lib/noisy) echo "all good" ;;
*) echo "tests failed" >&2; exit 1 ;;
esac
FAKE

expect() {
	want=$1
	needle=$2
	name=$3
	shift 3
	printf '%s\n' "$@" >"${tmp}/docs/guardrails/coverage-critical.txt"
	out=$(bash "${tmp}/scripts/check-coverage.sh" 2>&1)
	got=$?

	if [ "${got}" -ne "${want}" ] || ! printf '%s' "${out}" | grep -qF -- "${needle}"; then
		echo "check-coverage_test: FAIL ${name}: exit ${got} (want ${want}), output:" >&2
		printf '%s\n' "${out}" | sed 's/^/    /' >&2
		failed=1
	else
		echo "check-coverage_test: ok   ${name}"
	fi
}

expect 0 "0 enforced, 0 pending" "an empty list passes and says so" "# only a comment" ""
expect 0 "1 enforced, 0 pending" "a fully covered package passes" "lib/full   the scope predicate"
expect 0 "1 enforced, 0 pending" "a fully covered file passes" "lib/full/scope.go"
expect 0 "0 enforced, 1 pending" "a package not written yet is pending" "lib/later"
expect 1 "lib/part: 87.5% is below 100" "a package below the bar fails" "lib/part"
expect 1 "lib/broken: tests do not pass" "failing tests fail the gate" "lib/broken"
expect 1 "lib/full/gone.go: the directory exists and the file does not" \
	"a mistyped file is not excused as pending" "lib/full/gone.go"
expect 1 "lib/noisy: the stack script did not print a number" \
	"output that is not a number fails" "lib/noisy"
expect 1 "lib/part: 87.5% is below 100" "one failure fails the run after a pass" "lib/full" "lib/part"

exit "${failed}"
