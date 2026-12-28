#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Dependency-free tests for the pure release version rules.
set -euo pipefail

export GITHUB_REPOSITORY="plauderparty/butler"
# shellcheck source=release.sh
source "$(dirname "${BASH_SOURCE[0]}")/release.sh"

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

expect_ok() {
	local description="$1"
	shift
	if ! ( "$@" ) >/dev/null 2>&1; then
		fail "$description"
	fi
}

expect_fail() {
	local description="$1"
	shift
	if ( "$@" ) >/dev/null 2>&1; then
		fail "$description"
	fi
}

expect_ok "valid version" require_version 2026.12.1
expect_ok "large build number" require_version 2026.12.42
expect_fail "short year rejected" require_version 26.12.1
expect_fail "month zero rejected" require_version 2026.00.1
expect_fail "month 13 rejected" require_version 2026.13.1
expect_fail "zero build rejected" require_version 2026.12.0
expect_fail "leading zero build rejected" require_version 2026.12.01
expect_fail "tag prefix rejected" require_version v2026.12.1

[[ "$(version_compare 2026.12.1 2026.12.2)" == -1 ]] || fail "version ordering"
[[ "$(version_compare 2026.12.2 2026.12.2)" == 0 ]] || fail "version equality"
[[ "$(version_compare 2026.12.10 2027.01.1)" == -1 ]] || fail "new year ordering"
[[ "$(version_compare 2026.12.10 2026.12.2)" == 1 ]] || fail "numeric build order"

expect_ok "same-month increment" require_successor 2026.12.2 2026.12.1
expect_fail "same-month gap" require_successor 2026.12.3 2026.12.1
expect_fail "same-month repeat" require_successor 2026.12.1 2026.12.1
expect_ok "new month starts at one" require_successor 2027.01.1 2026.12.9
expect_fail "new month does not continue build number" require_successor 2027.01.2 2026.12.9
expect_fail "months cannot go backwards" require_successor 2026.11.1 2026.12.1
expect_ok "first release" require_successor 2026.12.1 ""
expect_fail "first release is not build one" require_successor 2026.12.2 ""

[[ "$(printf '26.11.1\n2026.1.1\n2026.12.1\n2026.12.10\n' | highest_version)" == 2026.12.10 ]] ||
	fail "highest version"

echo "release version helpers: ok"
