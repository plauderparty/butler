#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Keeps only the newest N release tags of the container package plus "latest".
#
# Multi-arch builds create one package version per platform sharing the same
# tag, so retention is computed per *release tag*, never per raw package
# version. Run with APPLY=1 to actually delete; the default is a dry run.
set -euo pipefail

KEEP="${KEEP:-4}"
UNTAGGED_DAYS="${UNTAGGED_DAYS:-7}"
APPLY="${APPLY:-0}"
PACKAGE="${PACKAGE:-butler}"

if ! command -v gh >/dev/null 2>&1; then
	echo "error: gh CLI is required" >&2
	exit 1
fi
if ! command -v jq >/dev/null 2>&1; then
	echo "error: jq is required" >&2
	exit 1
fi

if [[ -z "${GITHUB_REPOSITORY:-}" ]]; then
	remote="$(git remote get-url origin 2>/dev/null || true)"
	GITHUB_REPOSITORY="$(sed -E 's#.*github\.com[:/]([^/]+/[^/.]+)(\.git)?$#\1#' <<<"$remote")"
fi
owner="${GITHUB_REPOSITORY%%/*}"
[[ -n "$owner" ]] || { echo "error: cannot determine repository owner" >&2; exit 1; }

account_type="$(gh api "/users/$owner" --jq .type)"
if [[ "$account_type" == "Organization" ]]; then
	base="/orgs/$owner/packages/container/$PACKAGE"
else
	base="/users/$owner/packages/container/$PACKAGE"
fi

echo "package: $base (keep $KEEP release tags, apply=$APPLY)"

versions_file="$(mktemp)"
trap 'rm -f "$versions_file"' EXIT

gh api --paginate "$base/versions?per_page=100" \
	--jq '.[] | [.id, ((.metadata.container.tags // []) | join(",")), .created_at] | @tsv' \
	>"$versions_file"

# Collect every tag that looks like YY.MM.N.
mapfile -t release_tags < <(
	awk -F'\t' '{n=split($2,t,","); for(i=1;i<=n;i++) if (t[i] ~ /^[0-9][0-9]\.[0-9][0-9]\.[0-9]+$/) print t[i]}' "$versions_file" |
		sort -Vr | awk '!seen[$0]++'
)

if (( ${#release_tags[@]} <= KEEP )); then
	echo "nothing to prune: ${#release_tags[@]} release tag(s) present"
	exit 0
fi

declare -A keep
for tag in "${release_tags[@]:0:$KEEP}"; do
	keep["$tag"]=1
done

echo "keeping: ${release_tags[*]:0:$KEEP}"

deleted=0
untagged_cutoff=$(( $(date -u +%s) - UNTAGGED_DAYS * 86400 ))
while IFS=$'\t' read -r id tags created; do
	[[ -n "$id" ]] || continue

	# Untagged platform images left behind by a pruned multi-arch release.
	if [[ -z "${tags//,}" ]]; then
		created_ts=$(date -u -d "$created" +%s 2>/dev/null || echo 0)
		if (( created_ts > 0 && created_ts < untagged_cutoff )); then
			if [[ "$APPLY" == "1" ]]; then
				echo "deleting untagged version $id ($created)"
				gh api -X DELETE "$base/versions/$id"
			else
				echo "would delete untagged version $id ($created)"
			fi
			deleted=$((deleted + 1))
		fi
		continue
	fi

	tags_of_version="$(tr ',' '\n' <<<"$tags" | grep -E '^[0-9][0-9]\.[0-9][0-9]\.[0-9]+$' || true)"
	[[ -n "$tags_of_version" ]] || continue

	should_delete=1
	while IFS= read -r tag; do
		if [[ -n "${keep[$tag]:-}" ]]; then
			should_delete=0
			break
		fi
	done <<<"$tags_of_version"
	(( should_delete )) || continue

	if [[ "$APPLY" == "1" ]]; then
		echo "deleting version $id [$tags]"
		gh api -X DELETE "$base/versions/$id"
	else
		echo "would delete version $id [$tags]"
	fi
	deleted=$((deleted + 1))
done <"$versions_file"

echo "done: $deleted version(s) ${APPLY:+selected}"
