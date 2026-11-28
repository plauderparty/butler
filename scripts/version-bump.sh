#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Bumps VERSION using the format YY.MM.BuildNrOfMonth (UTC).
# The build number is derived from VERSION and any existing git tags for the
# current month, so the script is safe to run repeatedly.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
version_file="$root/VERSION"

current="$(tr -d '[:space:]' <"$version_file")"
yy="$(date -u +%y)"
mm="$(date -u +%m)"
prefix="${yy}.${mm}."

build=0
if [[ "$current" == "$prefix"* ]]; then
	n="${current#"$prefix"}"
	if [[ "$n" =~ ^[0-9]+$ ]]; then
		build="$n"
	fi
fi

if git -C "$root" rev-parse --git-dir >/dev/null 2>&1; then
	while IFS= read -r tag; do
		[[ "$tag" == "$prefix"* ]] || continue
		n="${tag#"$prefix"}"
		[[ "$n" =~ ^[0-9]+$ ]] || continue
		if ((n > build)); then
			build="$n"
		fi
	done < <(git -C "$root" tag --list "${prefix}*" 2>/dev/null || true)
fi

next="${prefix}$((build + 1))"
printf '%s\n' "$next" >"$version_file"
echo "version: ${current:-none} -> ${next}"
