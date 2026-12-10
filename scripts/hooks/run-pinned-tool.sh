#!/usr/bin/env bash
# Runs one of the repository-pinned tools from .bin/tools.
#
# Hooks must not pick a tool up from PATH: "some version" of a linter or a
# scanner is not a substitute for the pinned one. And a hook must not
# silently pass when its tool is missing, so this fails with instructions.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
tool=$1
shift

binary="${root}/.bin/tools/${tool}"

if [ ! -x "${binary}" ]; then
	echo "hook: ${tool} is not installed at .bin/tools/${tool}" >&2
	echo "hook: run \`make setup\` to install the pinned toolchain" >&2
	exit 1
fi

cd "${root}"
exec "${binary}" "$@"
