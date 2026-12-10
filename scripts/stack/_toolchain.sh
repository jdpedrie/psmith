#!/usr/bin/env bash
# Sourced by every script here: pins the Go toolchain.
#
# go.mod's `go` line is a minimum, not a pin: with GOTOOLCHAIN=auto the go
# command builds with any newer toolchain that happens to be installed, and
# "newer" changes behaviour. A pre-commit hook runs with a scrubbed
# environment, so the pin has to be set here and not only in the Makefile.
if [ ! -f .go-version ]; then
	echo "stack: .go-version is missing; write the exact Go version into it (for example 1.25.5)" >&2
	exit 1
fi

GOTOOLCHAIN="go$(cat .go-version)"
export GOTOOLCHAIN
