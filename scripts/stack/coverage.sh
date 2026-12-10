#!/usr/bin/env bash
# `make coverage`, once per entry of coverage-critical.txt: runs the tests
# that cover the entry and prints its statement coverage as the last line.
# The entry is a Go package directory or one .go file inside one.
#
# Read from the coverage profile rather than `go tool cover -func`, so a file
# entry is weighted by statements exactly as a package is.
set -euo pipefail

cd "$(dirname "$0")/../.."
. scripts/stack/_toolchain.sh

entry=$1

case "${entry}" in
*.go)
	pkg=$(dirname "${entry}")
	want="/${entry}:"
	;;
*)
	pkg=${entry%/}
	want="/${pkg}/"
	;;
esac

profile=$(mktemp)
trap 'rm -f "${profile}"' EXIT

go test "./${pkg}/..." -count=1 -covermode=set -coverprofile="${profile}" >&2

# Profile lines are `<import path>/<file>:<start>,<end> <statements> <count>`.
awk -v want="${want}" '
	NR > 1 && index("/" $1, want) > 0 {
		total += $2
		if ($3 > 0) covered += $2
		else missed = missed "    not covered: " $1 "\n"
	}
	END {
		if (total == 0) {
			print "coverage: no statements found for the entry; the path is wrong or holds no code" > "/dev/stderr"
			exit 1
		}
		printf "%s", missed
		printf "%.1f\n", 100 * covered / total
	}' "${profile}"
