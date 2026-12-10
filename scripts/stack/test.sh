#!/usr/bin/env bash
# `make test`: the full Go suite, uncached.
#
# It needs the test Postgres (the `clark-postgres` container on port 5433,
# AGENTS.md "Local dev setup"): database code is tested against a real
# database through pgtestdb, by decision. Nothing else is live: providers,
# embedders and sign-in servers are fakes started by the tests.
#
# The Swift suites are `make swift-test`. `make ci` runs both.
set -euo pipefail

cd "$(dirname "$0")/../.."
. scripts/stack/_toolchain.sh

go test ./... -count=1
