#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Single entry point for release conventions, state inspection, version
# allocation, notes, alias promotion and retention. Only this file defines
# release rules; workflows and Make targets call its subcommands.

set -euo pipefail

release_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=/dev/null
source "$release_root/versions.env"

readonly version_re='^[0-9]{4}\.(0[1-9]|1[0-2])\.([1-9][0-9]*)$'
readonly image="${IMAGE_REGISTRY}/${IMAGE_OWNER}/${IMAGE_NAME}"
readonly image_name="$IMAGE_NAME"
readonly registry="$IMAGE_REGISTRY"
readonly release_keep=4
readonly release_workflow="release.yml"

repository="${GITHUB_REPOSITORY:-}"
if [[ -z "$repository" ]]; then
	origin_url="$(git -C "$release_root" remote get-url origin 2>/dev/null || true)"
	repository="$(sed -E 's#.*github\.com[:/]([^/]+/[^/.]+)(\.git)?$#\1#' <<<"$origin_url")"
	[[ "$repository" != "$origin_url" ]] || repository=""
fi

fail() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

cleanup_paths=()
cleanup() {
	if ((${#cleanup_paths[@]})); then
		rm -rf "${cleanup_paths[@]}"
	fi
}
release_tmp=""
make_tmpdir() {
	release_tmp="$(mktemp -d)"
	cleanup_paths+=("$release_tmp")
}

log() {
	printf '%s\n' "$*" >&2
}

# ---------------------------------------------------------------------------
# Version rules
# ---------------------------------------------------------------------------

is_version() {
	[[ "${1:-}" =~ $version_re ]]
}

require_version() {
	is_version "${1:-}" || fail "version '$1' does not match YYYY.MM.N"
}

version_parts() {
	require_version "$1"
	local rest="${1#*.}"
	printf '%s %s %s\n' "${1%%.*}" "${rest%%.*}" "${rest#*.}"
}

# Compare two YYYY.MM.N versions numerically: -1, 0 or 1.
version_compare() {
	local ay am an by bm bn
	read -r ay am an < <(version_parts "$1")
	read -r by bm bn < <(version_parts "$2")
	if ((10#$ay != 10#$by)); then
		((10#$ay < 10#$by)) && printf '%s\n' -1 || printf '%s\n' 1
	elif ((10#$am != 10#$bm)); then
		((10#$am < 10#$bm)) && printf '%s\n' -1 || printf '%s\n' 1
	elif ((10#$an != 10#$bn)); then
		((10#$an < 10#$bn)) && printf '%s\n' -1 || printf '%s\n' 1
	else
		printf '%s\n' 0
	fi
}

require_successor() {
	local candidate="$1" previous="${2:-}"
	require_version "$candidate"
	if [[ -z "$previous" ]]; then
		local _year _month build
		read -r _year _month build < <(version_parts "$candidate")
		((10#$build == 1)) || fail "first version $candidate must have build number 1"
		return
	fi
	require_version "$previous"
	(( $(version_compare "$candidate" "$previous") > 0 )) ||
		fail "version $candidate must be newer than $previous"
	local cy cm cn py pm pn
	read -r cy cm cn < <(version_parts "$candidate")
	read -r py pm pn < <(version_parts "$previous")
	if ((10#$cy == 10#$py && 10#$cm == 10#$pm)); then
		((10#$cn == 10#$pn + 1)) ||
			fail "version $candidate must be build number $((10#$pn + 1)) after $previous"
	else
		((10#$cn == 1)) ||
			fail "version $candidate starts a new month and must have build number 1"
	fi
}

highest_version() {
	local versions
	versions="$(grep -E "$version_re" || true)"
	[[ -n "$versions" ]] || return 0
	printf '%s\n' "$versions" | sort -V | tail -n 1
}

# ---------------------------------------------------------------------------
# Git, GitHub and registry reads
# ---------------------------------------------------------------------------

remote_tag_commit() {
	local tag="$1"
	git -C "$release_root" ls-remote --tags origin "refs/tags/${tag}" "refs/tags/${tag}^{}" |
		awk -v tag="$tag" '
			$2 == "refs/tags/" tag { direct = $1 }
			$2 == "refs/tags/" tag "^{}" { peeled = $1 }
			END {
				if (peeled != "") print peeled
				else if (direct != "") print direct
			}'
}

github_token="${GH_TOKEN:-${GITHUB_TOKEN:-}}"

require_github() {
	[[ -n "$repository" ]] || fail "GITHUB_REPOSITORY is required"
	if [[ -z "$github_token" ]] && command -v gh >/dev/null 2>&1; then
		github_token="$(gh auth token 2>/dev/null || true)"
	fi
	[[ -n "$github_token" ]] || fail "GH_TOKEN/GITHUB_TOKEN or an authenticated gh CLI is required"
}

github_curl() {
	local method="$1" url="$2" output="$3" status
	require_github
	status="$(curl -sS --retry 3 --retry-delay 1 --retry-connrefused \
		-X "$method" \
		-H "Accept: application/vnd.github+json" \
		-H "Authorization: Bearer ${github_token}" \
		-H "X-GitHub-Api-Version: 2022-11-28" \
		-o "$output" -w '%{http_code}' "$url")" ||
		fail "GitHub API request failed"
	printf '%s\n' "$status"
}

# Returns 55 for a missing release and fails on every other non-200 status.
github_release_by_tag() {
	local tag="$1" output="$2" encoded status
	require_github
	encoded="$(jq -rn --arg value "$tag" '$value|@uri')"
	status="$(github_curl GET "${GITHUB_API_URL:-https://api.github.com}/repos/${repository}/releases/tags/${encoded}" "$output")"
	case "$status" in
	200) return 0 ;;
	404) return 55 ;;
	*) fail "GitHub release lookup for $tag returned HTTP $status" ;;
	esac
}

github_all_releases() {
	require_github
	GH_TOKEN="$github_token" gh api --paginate \
		"repos/${repository}/releases?per_page=100" | jq -s 'add // []'
}

# Read every page of a workflow's runs. Returns non-zero so callers can treat
# workflow run retention as best effort. Output is a flat array of runs.
github_workflow_runs() {
	local workflow="$1" output="$2"
	require_github
	[[ "$workflow" =~ ^[A-Za-z0-9._-]+$ ]] || return 1
	if ! GH_TOKEN="$github_token" gh api --paginate \
		"repos/${repository}/actions/workflows/${workflow}/runs?per_page=100" |
		jq -s -e '
			if length == 0 then
				error("empty workflow runs response")
			elif all(.[]; (.workflow_runs | type) == "array") then
				[.[] | .workflow_runs[]]
			else
				error("unexpected workflow runs response")
			end
		' >"$output"; then
		return 1
	fi
}

github_delete_workflow_run() {
	local id="$1"
	require_github
	[[ "$id" =~ ^[1-9][0-9]*$ ]] || return 1
	GH_TOKEN="$github_token" gh api -X DELETE \
		"repos/${repository}/actions/runs/${id}" >/dev/null
}

registry_repository() {
	printf '%s/%s\n' "$IMAGE_OWNER" "$IMAGE_NAME"
}

registry_token_value=""

registry_token() {
	if [[ -n "$registry_token_value" ]]; then
		printf '%s\n' "$registry_token_value"
		return
	fi
	local response args=(
		--get --silent --show-error --fail --retry 3 --retry-delay 1
		--data-urlencode "service=${registry}"
		--data-urlencode "scope=repository:$(registry_repository):pull"
	)
	if [[ -n "${GITHUB_TOKEN:-}" ]]; then
		args+=(-u "${GITHUB_ACTOR:-x-access-token}:${GITHUB_TOKEN}")
	fi
	response="$(mktemp)"
	if ! curl "${args[@]}" "https://${registry}/token" >"$response"; then
		rm -f "$response"
		fail "could not obtain a registry pull token"
	fi
	registry_token_value="$(jq -er '.token' "$response")" ||
		{ rm -f "$response"; fail "registry token response did not contain a token"; }
	rm -f "$response"
	printf '%s\n' "$registry_token_value"
}

# registry_manifest REF HEADERS BODY -> prints the HTTP status.
registry_manifest() {
	local ref="$1" headers="$2" body="$3" token
	token="$(registry_token)"
	curl -sS --retry 3 --retry-delay 1 --retry-connrefused \
		-D "$headers" -o "$body" -w '%{http_code}' \
		-H "Authorization: Bearer ${token}" \
		-H "Accept: application/vnd.oci.image.index.v1+json" \
		-H "Accept: application/vnd.docker.distribution.manifest.list.v2+json" \
		-H "Accept: application/vnd.oci.image.manifest.v1+json" \
		-H "Accept: application/vnd.docker.distribution.manifest.v2+json" \
		"https://${registry}/v2/$(registry_repository)/manifests/${ref}"
}

registry_blob() {
	local digest="$1" output="$2" token status
	token="$(registry_token)"
	status="$(curl -sS -L --retry 3 --retry-delay 1 --retry-connrefused \
		-o "$output" -w '%{http_code}' \
		-H "Authorization: Bearer ${token}" \
		"https://${registry}/v2/$(registry_repository)/blobs/${digest}")" ||
		fail "registry blob request failed for $digest"
	[[ "$status" == 200 ]] || fail "registry blob $digest returned HTTP $status"
}

registry_digest() {
	local headers="$1" body="$2" digest
	digest="$(awk 'BEGIN { IGNORECASE=1 } /^docker-content-digest:/ { gsub("\r", "", $2); print $2 }' "$headers" | tail -n 1)"
	[[ -n "$digest" ]] || digest="sha256:$(sha256sum "$body" | awk '{print $1}')"
	printf '%s\n' "$digest"
}

# ---------------------------------------------------------------------------
# Image and release state
# ---------------------------------------------------------------------------

image_labels() {
	local manifest="$1" architecture="$2"
	local config_digest tmp blob
	config_digest="$(jq -er '.config.digest' "$manifest")" ||
		fail "image manifest has no config digest"
	make_tmpdir
	tmp="$release_tmp"
	blob="$tmp/config.json"
	registry_blob "$config_digest" "$blob"
	jq -er '[.architecture, (.config.Labels["org.opencontainers.image.version"] // ""), (.config.Labels["org.opencontainers.image.revision"] // "")] | @tsv' "$blob"
}

# Inspect an immutable linux/amd64 image without pulling it.
inspect_image() {
	local version="$1" source_sha="$2" reference="$3"
	require_version "$version"
	[[ "$source_sha" =~ ^[0-9a-f]{40}$ ]] || fail "source revision must be a full commit SHA"
	local tmp headers root status root_digest platforms line labels
	make_tmpdir
	tmp="$release_tmp"
	headers="$tmp/root.headers"
	root="$tmp/root.json"
	status="$(registry_manifest "$reference" "$headers" "$root")" || fail "image lookup failed for $reference"
	if [[ "$status" == 404 ]]; then
		printf 'image_state=absent\nimage_digest=\nimage_reason=not found\n'
		return
	fi
	[[ "$status" == 200 ]] || fail "image lookup for $reference returned HTTP $status"
	root_digest="$(registry_digest "$headers" "$root")"
	platforms="$tmp/platforms.tsv"
	: >"$platforms"

	if jq -e '.manifests | type == "array"' "$root" >/dev/null; then
		while IFS=$'\t' read -r architecture digest; do
			[[ "$architecture" == "amd64" ]] || continue
			headers="$tmp/amd64.headers"
			local manifest="$tmp/amd64.json"
			status="$(registry_manifest "$digest" "$headers" "$manifest")" ||
				fail "could not inspect amd64 manifest $digest"
			[[ "$status" == 200 ]] || fail "amd64 manifest $digest returned HTTP $status"
			labels="$(image_labels "$manifest" amd64)"
			printf 'amd64\t%s\n' "$labels" >"$platforms"
			break
		done < <(jq -r '.manifests[]? | select(.platform.os == "linux" and .platform.architecture == "amd64") | [.platform.architecture, .digest] | @tsv' "$root")
	else
		labels="$(image_labels "$root" single)"
		architecture="$(printf '%s' "$labels" | cut -f1)"
		printf '%s\t%s\n' "$architecture" "$labels" >"$platforms"
	fi

	line="$(awk -F '\t' '$1 == "amd64" { print; exit }' "$platforms")"
	if [[ -z "$line" ]]; then
		printf 'image_state=conflict\nimage_digest=%s\nimage_reason=missing linux/amd64\n' "$root_digest"
		return
	fi
	local actual_arch actual_version actual_revision
	actual_arch="$(printf '%s\n' "$line" | cut -f2)"
	actual_version="$(printf '%s\n' "$line" | cut -f3)"
	actual_revision="$(printf '%s\n' "$line" | cut -f4)"
	if [[ "$actual_arch" != amd64 || "$actual_version" != "$version" || "$actual_revision" != "$source_sha" ]]; then
		printf 'image_state=conflict\nimage_digest=%s\nimage_reason=linux/amd64 labels are architecture=%s version=%s revision=%s\n' \
			"$root_digest" "$actual_arch" "$actual_version" "$actual_revision"
		return
	fi
	printf 'image_state=valid\nimage_digest=%s\nimage_reason=verified linux/amd64\n' "$root_digest"
}

# Classify tag, GitHub release and image independently. Read-only.
release_state() {
	local version="$1" source_sha="$2"
	require_version "$version"
	[[ "$source_sha" =~ ^[0-9a-f]{40}$ ]] || fail "source revision must be a full commit SHA"
	local tmp tag_sha tag_state release_state release_reason release_json image_out image_state image_digest image_reason
	local mode reason rc has_draft
	make_tmpdir
	tmp="$release_tmp"

	tag_sha="$(remote_tag_commit "$version")"
	tag_state="absent"
	if [[ -n "$tag_sha" ]]; then
		if [[ "$tag_sha" == "$source_sha" ]]; then tag_state="match"; else tag_state="conflict"; fi
	fi

	release_state="absent"
	release_reason=""
	release_json="$tmp/release.json"
	if github_release_by_tag "$version" "$release_json"; then
		if [[ "$(jq -r '.draft // false' "$release_json")" == "true" ]]; then
			release_state="conflict"
			release_reason="a draft release exists; automation will not publish or overwrite it"
		elif [[ "$(jq -r '.tag_name // ""' "$release_json")" != "$version" ]]; then
			release_state="conflict"
			release_reason="release tag does not match $version"
		else
			release_state="published"
		fi
	else
		rc=$?
		[[ $rc -eq 55 ]] || exit "$rc"
		has_draft="$(github_all_releases | jq -r --arg tag "$version" 'any(.[]; .tag_name == $tag and (.draft // false))')"
		if [[ "$has_draft" == "true" ]]; then
			release_state="conflict"
			release_reason="a draft release exists; automation will not publish or overwrite it"
		fi
	fi

	image_out="$(inspect_image "$version" "$source_sha" "$version")"
	image_state="$(printf '%s\n' "$image_out" | sed -n 's/^image_state=//p')"
	image_digest="$(printf '%s\n' "$image_out" | sed -n 's/^image_digest=//p')"
	image_reason="$(printf '%s\n' "$image_out" | sed -n 's/^image_reason=//p')"

	mode="resume"
	reason=""
	if [[ "$tag_state" == conflict ]]; then
		mode="conflict"
		reason="tag points at $tag_sha, expected $source_sha"
	elif [[ "$release_state" == conflict ]]; then
		mode="conflict"
		reason="$release_reason"
	elif [[ "$image_state" == conflict ]]; then
		mode="conflict"
		reason="existing image is invalid: $image_reason"
	elif [[ -z "$tag_sha" && ( "$release_state" == published || "$image_state" == valid ) ]]; then
		mode="conflict"
		reason="an image or release exists without the corresponding tag; refusing to recreate a deleted tag"
	elif [[ "$tag_state" == match && "$release_state" == published && "$image_state" == valid ]]; then
		mode="complete"
		reason="tag, published release and verified image exist"
	elif [[ "$release_state" == published && "$image_state" != valid ]]; then
		mode="conflict"
		reason="published release exists without a valid image; do not replace published bytes under the same version"
	elif [[ -z "$tag_sha" ]]; then
		mode="new"
		reason="version is unused"
	else
		mode="resume"
		reason="version is reserved; missing artifacts can be completed"
	fi

	cat <<EOF
version=$version
source_sha=$source_sha
tag_state=$tag_state
tag_sha=$tag_sha
release_state=$release_state
image_state=$image_state
image_digest=$image_digest
image_reason=$image_reason
mode=$mode
reason=$reason
EOF
}

# ---------------------------------------------------------------------------
# Release operations
# ---------------------------------------------------------------------------

resolve_source() {
	local version="$1" event="${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME is required}"
	local pushed_sha="${GITHUB_SHA:?GITHUB_SHA is required}" branch_ref="${GITHUB_REF:-}"
	require_version "$version"
	cd "$release_root"
	local tag_sha source_sha source_version build_date
	tag_sha="$(remote_tag_commit "$version")"
	source_sha="$pushed_sha"
	case "$event" in
	push)
		if [[ -n "$tag_sha" && "$tag_sha" != "$pushed_sha" ]]; then
			fail "version $version is already tagged at $tag_sha; bump VERSION instead of reusing a released version"
		fi
		;;
	workflow_dispatch)
		[[ "$branch_ref" == refs/heads/main ]] ||
			fail "manual releases must be run from main (got $branch_ref)"
		if [[ -n "$tag_sha" ]]; then source_sha="$tag_sha"; fi
		;;
	*) fail "unsupported event $event" ;;
	esac
	git cat-file -e "${source_sha}^{commit}" 2>/dev/null ||
		fail "source commit $source_sha is not available in the checkout"
	source_version="$(git show "${source_sha}:VERSION" 2>/dev/null | tr -d '[:space:]' || true)"
	[[ "$source_version" == "$version" ]] ||
		fail "source commit $source_sha contains VERSION '${source_version}', expected $version"
	build_date="$(git show -s --format=%cI "${source_sha}")"
	cat <<EOF
version=$version
source_sha=$source_sha
build_date=$build_date
tag_exists=$([[ -n "$tag_sha" ]] && echo true || echo false)
EOF
}

validate_new_version() {
	local version="$1" mode="$2"
	require_version "$version"
	[[ "$mode" == new ]] || return 0
	cd "$release_root"
	local reserved highest highest_source highest_mode
	reserved="$(
		{
			git ls-remote --tags origin |
				awk '{ sub("^refs/tags/", "", $2); print $2 }' |
				grep -E "$version_re" || true
			github_all_releases | jq -r '.[].tag_name // empty' |
				grep -E "$version_re" || true
		} | sort -u
	)"
	highest="$(printf '%s\n' "$reserved" | highest_version)"
	if [[ -n "$highest" ]]; then
		[[ "$highest" != "$version" ]] || fail "version $version is already reserved"
		highest_source="$(remote_tag_commit "$highest")"
		[[ -n "$highest_source" ]] ||
			fail "version $highest is reserved without a tag; resolve it before releasing $version"
		highest_mode="$(release_state "$highest" "$highest_source" | sed -n 's/^mode=//p')"
		[[ "$highest_mode" == complete ]] ||
			fail "version $highest is not complete (mode ${highest_mode:-unknown}); repair it before releasing $version"
	fi
	require_successor "$version" "$highest"
	log "version $version is the next release after ${highest:-none}"
}

latest_eligible() {
	local version="$1" highest
	require_version "$version"
	highest="$(
		github_all_releases |
			jq -r '.[] | select(.draft != true) | .tag_name // empty' |
			grep -E "$version_re" |
			highest_version || true
	)"
	if [[ -n "$highest" && "$(version_compare "$version" "$highest")" -lt 0 ]]; then
		printf 'latest_eligible=false\nlatest_highest=%s\n' "$highest"
	else
		printf 'latest_eligible=true\nlatest_highest=%s\n' "$highest"
	fi
}

generate_notes() {
	local version="$1" source_sha="$2" digest="$3" output="$4"
	require_version "$version"
	[[ "$source_sha" =~ ^[0-9a-f]{40}$ ]] || fail "source revision must be a full commit SHA"
	[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] || fail "image digest must be a sha256 digest"
	cd "$release_root"
	git cat-file -e "${source_sha}^{commit}" 2>/dev/null ||
		fail "source commit $source_sha is not available"
	local previous="" tag commit range sha subject author count=0
	while IFS= read -r tag; do
		[[ -n "$tag" && "$tag" != "$version" ]] || continue
		if ! git rev-parse -q --verify "refs/tags/${tag}^{commit}" >/dev/null 2>&1; then
			git fetch --quiet --tags origin || true
		fi
		commit="$(git rev-parse -q --verify "refs/tags/${tag}^{commit}" 2>/dev/null || true)"
		[[ -n "$commit" ]] || continue
		if git merge-base --is-ancestor "$commit" "$source_sha"; then
			previous="$tag"
			break
		fi
	done < <(github_all_releases | jq -r 'sort_by(.published_at // .created_at // "") | reverse | .[] | select(.draft != true) | .tag_name // empty')

	range=("$source_sha")
	[[ -z "$previous" ]] || range=("${previous}..${source_sha}")
	{
		printf '## Butler %s\n\n' "$version"
		printf 'Container image: `%s:%s`\n\n' "$image" "$version"
		printf -- '- Digest: `%s`\n' "$digest"
		printf -- '- Platform: `linux/amd64`\n'
		printf -- '- Source: `%s`\n\n' "$source_sha"
		if [[ -n "$previous" ]]; then
			printf '## Changes since %s\n\n' "$previous"
		else
			printf '## Changes\n\n'
		fi
		while IFS=$'\t' read -r sha subject author; do
			[[ -n "$sha" ]] || continue
			printf -- '- [%s](https://github.com/%s/commit/%s) (%s, `%s`)\n' \
				"$subject" "$repository" "$sha" "$author" "${sha:0:12}"
			count=$((count + 1))
		done < <(git log --no-merges --reverse --format='%H%x09%s%x09%an' "${range[@]}")
		if ((count == 0)); then
			printf -- '- No code commits; release metadata only.\n'
		fi
		if [[ -n "$previous" ]]; then
			printf '\n[Full comparison](https://github.com/%s/compare/%s...%s)\n' \
				"$repository" "$previous" "$source_sha"
		fi
	} >"$output"
}

bump_version() {
	local version_file="$release_root/VERSION" current prefix highest build next
	current="$(tr -d '[:space:]' <"$version_file")"
	prefix="$(date -u +%Y).$(date -u +%m)."
	highest="$(
		{
			if [[ "$current" == "${prefix}"* ]] && is_version "$current"; then printf '%s\n' "$current"; fi
			git -C "$release_root" tag --list "${prefix}*" 2>/dev/null || true
		} | highest_version
	)"
	build=0
	if [[ "$highest" == "${prefix}"* ]]; then
		build=$((10#${highest#"$prefix"}))
	fi
	next="${prefix}$((build + 1))"
	printf '%s\n' "$next" >"$version_file"
	echo "version: ${current:-none} -> ${next}"
}

local_check() {
	local version
	version="$(tr -d '[:space:]' <"$release_root/VERSION")"
	require_version "$version"
	log "note: the automation verifies the next build number against remote releases"
	cd "$release_root"
	bash scripts/version-check.sh
	if git rev-parse --git-dir >/dev/null 2>&1; then
		if git rev-parse -q --verify "refs/tags/$version" >/dev/null 2>&1; then
			log "note: tag $version exists; a manual release run resumes that tag"
		fi
		if [[ -n "$(git status --porcelain)" ]]; then log "warning: working tree is not clean"; fi
	fi
	cat <<EOF
release version: $version
image: ${image}:$version
EOF
}

# Emit the completed runs to delete as JSON. Active runs cannot be deleted and
# therefore occupy retention slots. The current run is protected even if the
# API has not listed it yet; after it finishes the kept total stays at KEEP.
select_workflow_runs_to_delete() {
	local runs_file="$1" keep="$2" current="${3:-}"
	jq -c --argjson keep "$keep" --arg current "$current" '
		def run_id: (.id | tostring);
		def protected_ids:
			[.[] | select(.status != "completed") | run_id] +
			(if $current == "" then [] else [$current] end) |
			unique;
		protected_ids as $protected |
		(if ($protected | length) >= $keep then 0 else $keep - ($protected | length) end) as $slots |
		[.[] |
			select((run_id as $id | ($protected | index($id)) == null))] |
		unique_by(run_id) |
		sort_by([(.created_at // ""), (.id // 0)]) |
		reverse |
		.[$slots:] |
		reverse
	' "$runs_file"
}

# Retain the newest KEEP runs of one workflow. Failures warn instead of failing
# the release: the release itself is already verified at this point.
prune_workflow_runs() {
	local workflow="$1" keep="$2" apply="$3" current="${GITHUB_RUN_ID:-}"
	local tmp runs_json candidates_json id created count=0 failed=0
	make_tmpdir
	tmp="$release_tmp"
	runs_json="$tmp/workflow-runs.json"
	candidates_json="$tmp/workflow-run-candidates.json"

	if ! github_workflow_runs "$workflow" "$runs_json"; then
		log "warning: could not list runs for workflow $workflow; skipping workflow run retention"
		return 0
	fi
	if ! select_workflow_runs_to_delete "$runs_json" "$keep" "$current" >"$candidates_json"; then
		log "warning: could not select runs for workflow $workflow; skipping workflow run retention"
		return 0
	fi

	while IFS=$'\t' read -r id created; do
		[[ -n "$id" ]] || continue
		if (( ! apply )); then
			echo "would delete workflow run $id (created ${created:-unknown})"
			count=$((count + 1))
		elif github_delete_workflow_run "$id"; then
			echo "delete workflow run $id (created ${created:-unknown})"
			count=$((count + 1))
		else
			log "warning: could not delete workflow run $id"
			failed=$((failed + 1))
		fi
	done < <(jq -r '.[] | [.id, (.created_at // "unknown")] | @tsv' "$candidates_json")

	if (( ! apply )); then
		echo "workflow run retention dry run for $workflow: would delete $count workflow run(s)"
	elif ((failed > 0)); then
		log "warning: workflow run retention incomplete for $workflow: deleted $count workflow run(s), $failed failed"
	else
		log "workflow run retention complete for $workflow: deleted $count workflow run(s)"
	fi
}

# Retain the newest N releases across GitHub releases, Git tags, GHCR and
# release workflow runs.
prune_releases() {
	local apply=0 keep="$release_keep" owner account_type package_base
	while [[ $# -gt 0 ]]; do
		case "$1" in
		--apply) apply=1; shift ;;
		--keep)
			[[ $# -ge 2 ]] || fail "--keep requires a number"
			keep="$2"
			shift 2
			;;
		-*) fail "unknown option $1" ;;
		*) break ;;
		esac
	done
	[[ $# -eq 1 ]] || fail "usage: release.sh prune [--apply] [--keep N] CURRENT_VERSION"
	local current="$1"
	require_version "$current"
	[[ "$keep" =~ ^[1-9][0-9]*$ ]] || fail "keep count must be positive"
	cd "$release_root"
	require_github

	local tmp releases_json versions_json order=0 tag id kept older
	make_tmpdir
	tmp="$release_tmp"
	releases_json="$tmp/releases.json"
	github_all_releases >"$releases_json"

	declare -A keep_tag=() delete_release_id=() delete_tag=()
	while IFS= read -r tag; do
		[[ -n "$tag" ]] || continue
		order=$((order + 1))
		if ((order <= keep)); then keep_tag["$tag"]=1; fi
	done < <(jq -r 'sort_by(.published_at // .created_at // "") | reverse | .[] | select(.draft != true) | .tag_name // empty' "$releases_json")
	keep_tag["$current"]=1

	while IFS=$'\t' read -r id tag; do
		[[ -n "$id" && -n "$tag" ]] || continue
		if [[ -z "${keep_tag[$tag]:-}" ]]; then
			delete_release_id["$tag"]="$id"
			delete_tag["$tag"]=1
		fi
	done < <(jq -r '.[] | select(.draft != true) | [.id, (.tag_name // "")] | @tsv' "$releases_json")

	while IFS= read -r tag; do
		[[ -n "$tag" ]] || continue
		is_version "$tag" || continue
		[[ "$tag" != "$current" && -z "${keep_tag[$tag]:-}" ]] || continue
		older=1
		for kept in "${!keep_tag[@]}"; do
			is_version "$kept" || continue
			if (( $(version_compare "$tag" "$kept") >= 0 )); then
				older=0
				break
			fi
		done
		((older)) && delete_tag["$tag"]=1
	done < <(git ls-remote --tags origin | awk '{ sub("^refs/tags/", "", $2); print $2 }' | grep -E "$version_re" || true)

	echo "keeping releases: $(printf '%s\n' "${!keep_tag[@]}" | sort -V | paste -sd, -)"
	echo "current release protected: $current"

	owner="${repository%%/*}"
	account_type="$(gh api "users/${owner}" --jq .type)"
	if [[ "$account_type" == Organization ]]; then
		package_base="/orgs/${owner}/packages/container/${image_name}"
	else
		package_base="/users/${owner}/packages/container/${image_name}"
	fi
	versions_json="$tmp/versions.json"
	gh api --paginate "${package_base}/versions?per_page=100" | jq -s 'add // []' >"$versions_json"
	local image_keep delete_versions item tags image_count=0 delete_count
	image_keep="$(printf '%s\n' "${!keep_tag[@]}" latest | jq -R . | jq -s .)"
	delete_versions="$(jq -c --argjson keep "$image_keep" '
		.[] |
		(.metadata.container.tags // []) as $tags |
		select(($tags | length) > 0) |
		select(([$tags[] | select(. as $t | ($keep | index($t)) != null)] | length) == 0) |
		{id, tags: $tags}
	' "$versions_json")"
	delete_count="${#delete_release_id[@]}"

	for tag in "${!delete_release_id[@]}"; do
		id="${delete_release_id[$tag]}"
		if ((apply)); then
			echo "delete release $tag ($id)"
			gh api -X DELETE "repos/${repository}/releases/${id}" >/dev/null
		else
			echo "would delete release $tag ($id)"
		fi
	done
	for tag in "${!delete_tag[@]}"; do
		[[ "$tag" == "$current" ]] && continue
		if git ls-remote --exit-code --tags origin "refs/tags/${tag}" >/dev/null 2>&1; then
			if ((apply)); then
				echo "delete tag $tag"
				git push --quiet origin ":refs/tags/${tag}"
			else
				echo "would delete tag $tag"
			fi
		fi
	done
	while IFS= read -r item; do
		[[ -n "$item" ]] || continue
		image_count=$((image_count + 1))
		id="$(jq -r '.id' <<<"$item")"
		tags="$(jq -r '.tags | join(",")' <<<"$item")"
		if ((apply)); then
			echo "delete image version $id ($tags)"
			gh api -X DELETE "${package_base}/versions/${id}" >/dev/null
		else
			echo "would delete image version $id ($tags)"
		fi
	done < <(printf '%s\n' "$delete_versions")
	echo "retention complete: kept $keep recent releases plus $current; removed $delete_count release(s), ${#delete_tag[@]} tag(s), $image_count image version(s)"

	prune_workflow_runs "$release_workflow" "$keep" "$apply"
}

usage() {
	cat <<'EOF'
Usage: release.sh COMMAND [ARGS]

Commands:
  image-ref
  resolve-source VERSION
  state VERSION SOURCE_SHA
  inspect-image VERSION SOURCE_SHA TAG_OR_DIGEST
  validate-version VERSION SOURCE_SHA new
  latest-eligible VERSION
  notes VERSION SOURCE_SHA DIGEST OUTPUT_FILE
  bump
  check
  prune [--apply] [--keep N] CURRENT_VERSION
EOF
}

main() {
	case "${1:-}" in
	image-ref) [[ $# -eq 1 ]] || fail "usage: release.sh image-ref"; printf '%s\n' "$image" ;;
	resolve-source) [[ $# -eq 2 ]] || fail "usage: release.sh resolve-source VERSION"; resolve_source "$2" ;;
	state) [[ $# -eq 3 ]] || fail "usage: release.sh state VERSION SOURCE_SHA"; release_state "$2" "$3" ;;
	inspect-image) [[ $# -eq 4 ]] || fail "usage: release.sh inspect-image VERSION SOURCE_SHA REF"; inspect_image "$2" "$3" "$4" ;;
	validate-version) [[ $# -eq 4 ]] || fail "usage: release.sh validate-version VERSION SOURCE_SHA new"; validate_new_version "$2" "$4" ;;
	latest-eligible) [[ $# -eq 2 ]] || fail "usage: release.sh latest-eligible VERSION"; latest_eligible "$2" ;;
	notes) [[ $# -eq 5 ]] || fail "usage: release.sh notes VERSION SOURCE_SHA DIGEST OUTPUT_FILE"; generate_notes "$2" "$3" "$4" "$5" ;;
	bump) [[ $# -eq 1 ]] || fail "usage: release.sh bump"; bump_version ;;
	check) [[ $# -eq 1 ]] || fail "usage: release.sh check"; local_check ;;
	prune) shift; prune_releases "$@" ;;
	help | -h | --help) usage ;;
	*) usage >&2; exit 2 ;;
	esac
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
	trap cleanup EXIT
	main "$@"
fi
