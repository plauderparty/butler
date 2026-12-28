#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Run golangci-lint with the project Go toolchain. The upstream linter image
# embeds its own Go version, which can lag behind the minimum required by
# go.mod; building the pinned linter with the pinned toolchain avoids that
# drift. Extra arguments are passed through to golangci-lint run.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

# shellcheck disable=SC1091
source versions.env

export CGO_ENABLED=0
export GOTOOLCHAIN=local

exec go run \
	"github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}" \
	run --build-tags goolm --timeout 10m "$@"
