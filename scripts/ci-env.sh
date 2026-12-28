#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Export resolved versions.env values to later GitHub Actions steps.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=/dev/null
source "$root/versions.env"

: "${GITHUB_ENV:?GITHUB_ENV is required}"
for name in \
	GO_VERSION GO_IMAGE ALPINE_VERSION ALPINE_IMAGE \
	GOLANGCI_LINT_VERSION GOVULNCHECK_VERSION GOTOOLCHAIN \
	CADDY_VERSION IMAGE_REGISTRY IMAGE_OWNER IMAGE_NAME; do
	printf '%s=%s\n' "$name" "${!name}" >>"$GITHUB_ENV"
done
