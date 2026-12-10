#!/usr/bin/env bash
# `make lint`: formatting, the proto linter and vet, in check mode. Changes
# no file.
set -euo pipefail

cd "$(dirname "$0")/../.."
. scripts/stack/_toolchain.sh

# Only files git tracks or would track: an ignored scratch copy of the tree
# is not ours to lint. Generated Go is formatted by its generator.
unformatted=$(git ls-files -co --exclude-standard '*.go' |
	grep -vE '^gen/|_templ\.go$|\.sql\.go$|\.pb\.go$' |
	xargs gofmt -l 2>/dev/null || true)

if [ -n "${unformatted}" ]; then
	echo "lint: FAIL: not gofmt-formatted:" >&2
	printf '%s\n' "${unformatted}" | sed 's/^/    /' >&2
	exit 1
fi

buf lint
go vet ./...
echo "lint: ok"
