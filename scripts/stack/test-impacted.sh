#!/usr/bin/env bash
# `make test-impacted`: the Go packages a change touches and every package
# that depends on them, and the Swift suites when a client changed.
#
# A local shortcut only. Anyone about to merge runs `make ci`. A change this
# script cannot map runs everything: a gap in the mapping is not evidence
# there is nothing to test.
set -euo pipefail

cd "$(dirname "$0")/../.."
. scripts/stack/_toolchain.sh

# Packages that hold cross-cutting contracts and always run.
ALWAYS="github.com/jdpedrie/psmith/plugins/all github.com/jdpedrie/psmith/pluginapi"

base=${1:-}

if [ -z "${base}" ]; then
	base=$(git merge-base HEAD origin/master 2>/dev/null ||
		git merge-base HEAD master 2>/dev/null || echo HEAD)
fi

changed=$({
	git diff --name-only "${base}"
	git ls-files --others --exclude-standard
} | sort -u)

if [ -z "${changed}" ]; then
	echo "test-impacted: nothing changed since ${base}"
	exit 0
fi

full() {
	echo "test-impacted: $1; running the full suite"
	go test ./... -count=1
	exec make swift-test
}

if printf '%s\n' "${changed}" | grep -qE '^(go\.mod|go\.sum|\.go-version)$'; then
	full "the module or the toolchain changed"
fi

# The wire contract and the schema reach every layer.
if printf '%s\n' "${changed}" | grep -qE '^(proto/|db/|gen/|sqlc\.ya?ml|buf\.)'; then
	full "the wire contract or the schema changed"
fi

swift=$(printf '%s\n' "${changed}" | grep -E '^clients/' || true)

other=$(printf '%s\n' "${changed}" | grep -vE '(\.go$|\.md$|^docs/|^\.agents/|^clients/|^scripts/|^tools/|\.templ$)' || true)

if [ -n "${other}" ]; then
	full "cannot classify $(printf '%s\n' "${other}" | head -n 1)"
fi

module=$(go list -m)
touched=$(printf '%s\n' "${changed}" | grep -E '\.(go|templ)$' | while IFS= read -r file; do
	dir=$(dirname "${file}")

	if [ "${dir}" = "." ]; then
		echo "${module}"
	else
		echo "${module}/${dir}"
	fi
done | sort -u)

if [ -n "${touched}" ]; then
	# One line per package: itself, then everything it imports, test imports
	# included. A package is impacted when any word on its line was touched.
	targets=$(go list -f '{{.ImportPath}} {{join .Deps " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
		awk -v touched="${touched}" '
			BEGIN { n = split(touched, list, "\n"); for (i = 1; i <= n; i++) want[list[i]] = 1 }
			{ for (i = 1; i <= NF; i++) if ($i in want) { print $1; break } }' | sort -u)

	# shellcheck disable=SC2086
	set -- ${targets} ${ALWAYS}
	echo "test-impacted: $# Go package(s) since ${base}"
	go test "$@" -count=1
else
	echo "test-impacted: no Go changed since ${base}"
fi

if [ -n "${swift}" ]; then
	echo "test-impacted: a client changed; running the Swift suites"
	make swift-test-l1

	if printf '%s\n' "${swift}" | grep -qE '^clients/(psmithd-mac|PsmithSwift/Sources/PsmithUI)/'; then
		make swift-test-l2
	fi

	if printf '%s\n' "${swift}" | grep -qE '^clients/psmithd-ios/'; then
		echo "test-impacted: the iOS app changed; run its tests in the simulator (docs/clients/building-ios.md)"
	fi
fi
