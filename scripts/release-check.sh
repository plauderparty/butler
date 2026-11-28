#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Validates the release preconditions. Run locally with `make release-check`
# and in CI before pushing an image.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

version="$(tr -d '[:space:]' <VERSION)"

if [[ ! "$version" =~ ^[0-9]{2}\.[0-9]{2}\.[0-9]+$ ]]; then
	echo "error: VERSION '$version' does not match YY.MM.N" >&2
	exit 1
fi

yy="${version%%.*}"
mm="${version#*.}"
mm="${mm%%.*}"
now_yy="$(date -u +%y)"
now_mm="$(date -u +%m)"
if [[ "$yy" != "$now_yy" || "$mm" != "$now_mm" ]]; then
	echo "warning: VERSION $version is not in the current UTC month ($now_yy.$now_mm)" >&2
fi

bash scripts/version-check.sh

if git rev-parse --git-dir >/dev/null 2>&1; then
	if git rev-parse -q --verify "refs/tags/$version" >/dev/null; then
		echo "error: tag $version already exists; bump VERSION first" >&2
		exit 1
	fi
	if [[ -n "$(git status --porcelain)" ]]; then
		echo "warning: working tree is not clean" >&2
	fi
fi

cat <<EOF
release ok: $version
  image: ghcr.io/plauderparty/butler:$version
  tags:  $version, $(echo "$version" | cut -d. -f1,2), $(echo "$version" | cut -d. -f1), latest
EOF
