#!/usr/bin/env bash
# Builds kernel/vmlinuz and kernel/lib/modules with gokrazy's own kernel
# build tool, which compiles in a Docker (or podman) container. Run
# scripts/vendor-kernel.sh first.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
source versions.env

scripts/check-kernel.sh config
GOBIN=$PWD/kernel/_build go install "github.com/gokrazy/autoupdate/cmd/gokr-rebuild-kernel@$AUTOUPDATE_COMMIT"
# the tool stats these outputs before building, so they must pre-exist
mkdir -p kernel/lib; [[ -e kernel/vmlinuz ]] || : > kernel/vmlinuz
(cd kernel/_build && ./gokr-rebuild-kernel)
scripts/check-kernel.sh built
