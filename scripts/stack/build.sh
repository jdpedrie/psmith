#!/usr/bin/env bash
# `make build`: the server binary into ./bin, stamped with the version, and a
# compile of every other Go package. ./bin is git-ignored.
#
# The Swift clients build through their own targets (`make swift-build`,
# `make mac-build`, `make ios-build`): they need Xcode and a simulator, and a
# server change should not wait on them.
set -euo pipefail

cd "$(dirname "$0")/../.."
. scripts/stack/_toolchain.sh

version=${PSMITH_VERSION:-$(git rev-parse --short HEAD 2>/dev/null || date +%Y%m%d%H%M)}

mkdir -p bin
go build -ldflags "-X github.com/jdpedrie/psmith/server/auth.buildVersion=${version}" -o bin/psmithd ./cmd/psmithd
go build ./...
