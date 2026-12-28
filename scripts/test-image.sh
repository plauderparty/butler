#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Contract checks for the minimal runtime image. This does not need a running
# homeserver; startup behavior is covered by Go tests and the Compose examples.
set -euo pipefail

image="${1:?usage: test-image.sh IMAGE}"
docker image inspect "$image" >/dev/null

fail() {
	echo "image contract failed: $*" >&2
	exit 1
}

user="$(docker image inspect --format '{{.Config.User}}' "$image")"
[[ "$user" == "10001:10001" ]] || fail "image user is '$user', expected 10001:10001"

healthcheck="$(docker image inspect --format '{{json .Config.Healthcheck}}' "$image")"
[[ "$healthcheck" == *"/app/butler"* && "$healthcheck" == *"healthcheck"* ]] ||
	fail "image has no built-in butler healthcheck: $healthcheck"

bash "$(dirname "${BASH_SOURCE[0]}")/version-check.sh"

docker run --rm --network none --read-only --tmpfs /tmp \
	--cap-drop ALL --security-opt no-new-privileges:true \
	"$image" version | grep -q '^butler ' || fail "version command failed"

if docker run --rm --network none --entrypoint /bin/sh "$image" -c true >/dev/null 2>&1; then
	fail "image unexpectedly contains /bin/sh"
fi

if docker run --rm --network none --entrypoint /bin/busybox "$image" true >/dev/null 2>&1; then
	fail "image unexpectedly contains busybox"
fi

if docker run --rm --network none --entrypoint /usr/bin/wget "$image" --version >/dev/null 2>&1; then
	fail "image unexpectedly contains wget"
fi

echo "image contract: ok"
