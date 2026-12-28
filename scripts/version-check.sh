#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Checks that versions.env, go.mod and the Docker image tags agree before a
# dependency update or release.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

# shellcheck disable=SC1091
source versions.env

fail=0

gomod_go="$(awk '/^go /{print $2; exit}' go.mod)"
if [[ -z "$gomod_go" ]]; then
	echo "error: go.mod has no go directive" >&2
	fail=1
elif [[ "$gomod_go" != "$GO_VERSION" ]]; then
	echo "error: go.mod requires go $gomod_go but versions.env pins GO_VERSION=$GO_VERSION" >&2
	echo "       update the go directive and the toolchain together" >&2
	fail=1
fi

if [[ "$GO_IMAGE" != *"$GO_VERSION"* ]]; then
	echo "error: GO_IMAGE ($GO_IMAGE) does not contain GO_VERSION ($GO_VERSION)" >&2
	fail=1
fi

if [[ "$GO_IMAGE" != *"$ALPINE_VERSION"* ]]; then
	echo "error: GO_IMAGE ($GO_IMAGE) does not use ALPINE_VERSION ($ALPINE_VERSION)" >&2
	fail=1
fi

# Dockerfiles and Compose files cannot include versions.env. Keep the defaults
# they need to support standalone builds tied to the canonical values here.
dockerfile_go="$(awk -F= '/^ARG GO_IMAGE=/{print $2; exit}' Dockerfile)"
dockerfile_alpine="$(awk -F= '/^ARG ALPINE_IMAGE=/{print $2; exit}' Dockerfile)"
if [[ "$dockerfile_go" != "$GO_IMAGE" ]]; then
	echo "error: Dockerfile GO_IMAGE ($dockerfile_go) does not match versions.env ($GO_IMAGE)" >&2
	fail=1
fi
if [[ "$dockerfile_alpine" != "$ALPINE_IMAGE" ]]; then
	echo "error: Dockerfile ALPINE_IMAGE ($dockerfile_alpine) does not match versions.env ($ALPINE_IMAGE)" >&2
	fail=1
fi

compose_caddy="$(sed -n 's/.*caddy:${CADDY_VERSION:-\([^}]*\)}.*/\1/p' docker-compose.yml | head -n 1)"
if [[ "$compose_caddy" != "$CADDY_VERSION" ]]; then
	echo "error: docker-compose.yml Caddy default ($compose_caddy) does not match CADDY_VERSION ($CADDY_VERSION)" >&2
	fail=1
fi

for var in GOLANGCI_LINT_VERSION GOVULNCHECK_VERSION CADDY_VERSION TAILWIND_VERSION TAILWIND_TYPOGRAPHY_VERSION; do
	if [[ -z "${!var:-}" ]]; then
		echo "error: $var is empty in versions.env" >&2
		fail=1
	fi
done

if (( fail )); then
	exit 1
fi
echo "toolchain consistent: go $GO_VERSION, alpine $ALPINE_VERSION, lint $GOLANGCI_LINT_VERSION"
