#!/usr/bin/env bash
# Installs the pinned gitleaks into .bin/tools.
#
# Built from source with `go install`, so the version is exactly the pin and
# there is no release archive to trust. A project with no Go on the machine
# puts a gitleaks binary of the pinned version at the destination by hand;
# this script then only verifies it.
set -euo pipefail

version=$1
dest=$2

cd "$(dirname "$0")/.."
mkdir -p "$(dirname "${dest}")"

if [ -x "${dest}" ] && "${dest}" version 2>/dev/null | grep -q "${version#v}"; then
	echo "install-gitleaks: ${dest} is ${version}"
	exit 0
fi

if ! command -v go >/dev/null 2>&1; then
	echo "install-gitleaks: FAIL: no gitleaks ${version} at ${dest}, and no Go to build it with" >&2
	echo "install-gitleaks: install Go, or place a gitleaks ${version} binary at ${dest}" >&2
	exit 1
fi

GOBIN="$(cd "$(dirname "${dest}")" && pwd)" go install "github.com/zricethezav/gitleaks/v8@${version}"
echo "install-gitleaks: built ${version} into ${dest}"
