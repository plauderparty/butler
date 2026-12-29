#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Dependency-free tests for the pure release version rules.
set -euo pipefail

export GITHUB_REPOSITORY="plauderparty/butler"
export GH_TOKEN="release-test-token"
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

expect_contains() {
	local file="$1" needle="$2" description="$3"
	grep -F -- "$needle" "$file" >/dev/null || fail "$description"
}

expect_not_contains() {
	local file="$1" needle="$2" description="$3"
	if grep -F -- "$needle" "$file" >/dev/null; then
		fail "$description"
	fi
}

test_tmp="$(mktemp -d)"
trap 'cleanup; rm -rf "$test_tmp"' EXIT

selected_ids() {
	select_workflow_runs_to_delete "$1" "$2" "$3" | jq -r 'map(.id) | sort | map(tostring) | join(",")'
}

# Active runs occupy retention slots, so the current run is included and older
# completed runs are removed to leave four total once it finishes.
cat >"$test_tmp/active.json" <<'EOF'
[
  {"id": 1, "status": "completed", "created_at": "2026-01-01T00:00:00Z"},
  {"id": 2, "status": "queued", "created_at": "2026-01-02T00:00:00Z"},
  {"id": 3, "status": "in_progress", "created_at": "2026-01-03T00:00:00Z"},
  {"id": 4, "status": "waiting", "created_at": "2026-01-04T00:00:00Z"},
  {"id": 5, "status": "requested", "created_at": "2026-01-05T00:00:00Z"}
]
EOF
[[ "$(selected_ids "$test_tmp/active.json" 4 3)" == "1" ]] ||
	fail "active runs must count toward the retention limit"

# More than four active runs are all preserved, and every completed run is old.
cat >"$test_tmp/over-active.json" <<'EOF'
[
  {"id": 1, "status": "completed", "created_at": "2026-01-01T00:00:00Z"},
  {"id": 2, "status": "queued", "created_at": "2026-01-02T00:00:00Z"},
  {"id": 3, "status": "in_progress", "created_at": "2026-01-03T00:00:00Z"},
  {"id": 4, "status": "queued", "created_at": "2026-01-04T00:00:00Z"},
  {"id": 5, "status": "waiting", "created_at": "2026-01-05T00:00:00Z"},
  {"id": 6, "status": "requested", "created_at": "2026-01-06T00:00:00Z"}
]
EOF
[[ "$(selected_ids "$test_tmp/over-active.json" 4 3)" == "1" ]] ||
	fail "all completed runs must be removed when more than four are active"

# The API can lag behind the currently executing run; it still consumes a slot.
cat >"$test_tmp/current-absent.json" <<'EOF'
[
  {"id": 5, "status": "completed", "created_at": "2026-01-05T00:00:00Z"},
  {"id": 6, "status": "completed", "created_at": "2026-01-06T00:00:00Z"},
  {"id": 7, "status": "completed", "created_at": "2026-01-07T00:00:00Z"},
  {"id": 8, "status": "completed", "created_at": "2026-01-08T00:00:00Z"},
  {"id": 9, "status": "completed", "created_at": "2026-01-09T00:00:00Z"}
]
EOF
[[ "$(selected_ids "$test_tmp/current-absent.json" 4 10)" == "5,6" ]] ||
	fail "current run must count even when absent from the run list"

# The current run is protected regardless of its reported status.
cat >"$test_tmp/current-completed.json" <<'EOF'
[
  {"id": 1, "status": "completed", "created_at": "2026-01-01T00:00:00Z"},
  {"id": 2, "status": "completed", "created_at": "2026-01-02T00:00:00Z"},
  {"id": 3, "status": "completed", "created_at": "2026-01-03T00:00:00Z"},
  {"id": 4, "status": "completed", "created_at": "2026-01-04T00:00:00Z"}
]
EOF
[[ "$(selected_ids "$test_tmp/current-completed.json" 4 4)" == "" ]] ||
	fail "current run must be protected even when reported completed"

cat >"$test_tmp/few.json" <<'EOF'
[
  {"id": 1, "status": "completed", "created_at": "2026-01-01T00:00:00Z"},
  {"id": 2, "status": "in_progress", "created_at": "2026-01-02T00:00:00Z"}
]
EOF
[[ "$(selected_ids "$test_tmp/few.json" 4 2)" == "" ]] ||
	fail "fewer than four runs must produce no deletions"

# Pagination can repeat a run when the list shifts between pages; a duplicate
# must neither consume a second slot nor produce a second delete request.
cat >"$test_tmp/duplicate.json" <<'EOF'
[
  {"id": 1, "status": "completed", "created_at": "2026-01-01T00:00:00Z"},
  {"id": 2, "status": "in_progress", "created_at": "2026-01-02T00:00:00Z"},
  {"id": 3, "status": "completed", "created_at": "2026-01-03T00:00:00Z"},
  {"id": 4, "status": "completed", "created_at": "2026-01-04T00:00:00Z"},
  {"id": 5, "status": "completed", "created_at": "2026-01-05T00:00:00Z"},
  {"id": 5, "status": "completed", "created_at": "2026-01-05T00:00:00Z"}
]
EOF
[[ "$(selected_ids "$test_tmp/duplicate.json" 4 2)" == "1" ]] ||
	fail "duplicate runs must be counted and deleted only once"

# Fake gh: concatenated pages for listing and recorded DELETE requests.
mkdir -p "$test_tmp/bin"
cat >"$test_tmp/bin/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${GH_TEST_CALLS:?}"
if [[ "$*" == *" -X DELETE "* ]]; then
	id="${!#}"
	if [[ -n "${GH_TEST_DELETE_FAIL_ID:-}" && "$id" == *"/${GH_TEST_DELETE_FAIL_ID}" ]]; then
		exit 1
	fi
	exit 0
fi
if [[ "$*" == *"/actions/workflows/"*"/runs"* ]]; then
	[[ "${GH_TEST_LIST_FAIL:-0}" != 1 ]] || exit 1
	cat "${GH_TEST_RUNS_FILE:?}"
	exit 0
fi
echo "unexpected gh call: $*" >&2
exit 2
EOF
chmod +x "$test_tmp/bin/gh"

cat >"$test_tmp/runs.json" <<'EOF'
{"total_count": 6, "workflow_runs": [
  {"id": 400, "status": "in_progress", "created_at": "2026-12-29T10:05:00Z"},
  {"id": 399, "status": "completed", "created_at": "2026-12-29T10:04:00Z"},
  {"id": 398, "status": "completed", "created_at": "2026-12-29T10:03:00Z"},
  {"id": 397, "status": "completed", "created_at": "2026-12-29T10:02:00Z"},
  {"id": 396, "status": "completed", "created_at": "2026-12-29T10:01:00Z"}
]}
{"total_count": 6, "workflow_runs": [
  {"id": 395, "status": "completed", "created_at": "2026-12-29T10:00:00Z"}
]}
EOF
cat >"$test_tmp/bad-response.json" <<'EOF'
{"message": "unexpected"}
EOF

export PATH="$test_tmp/bin:$PATH"

calls="$test_tmp/dry.calls"
out="$test_tmp/dry.out"
GITHUB_RUN_ID=400 GH_TEST_RUNS_FILE="$test_tmp/runs.json" GH_TEST_CALLS="$calls" \
	prune_workflow_runs release.yml 4 0 >"$out" 2>&1
expect_contains "$out" "would delete workflow run 396" "newest retained run was selected for deletion"
expect_contains "$out" "would delete workflow run 395" "paginated run was selected for deletion"
expect_not_contains "$out" "workflow run 400" "current run must not be selected"
expect_not_contains "$out" "workflow run 399" "newest completed run must be retained"
expect_contains "$calls" "/actions/workflows/release.yml/runs?per_page=100" "workflow run listing endpoint"
expect_not_contains "$calls" "-X DELETE" "dry run must not delete runs"

calls="$test_tmp/apply.calls"
out="$test_tmp/apply.out"
GITHUB_RUN_ID=400 GH_TEST_RUNS_FILE="$test_tmp/runs.json" GH_TEST_CALLS="$calls" \
	prune_workflow_runs release.yml 4 1 >"$out" 2>&1
expect_contains "$out" "delete workflow run 396" "older run deletion"
expect_contains "$out" "delete workflow run 395" "second older run deletion"
expect_contains "$out" "deleted 2 workflow run(s)" "deletion summary"
expect_contains "$calls" "/actions/runs/396" "delete request for the newer old run"
expect_contains "$calls" "/actions/runs/395" "delete request for the oldest run"
expect_not_contains "$calls" "/actions/runs/400" "delete request for current run"
expect_not_contains "$calls" "/actions/runs/399" "delete request for retained run"

if ! GITHUB_RUN_ID=400 GH_TEST_LIST_FAIL=1 GH_TEST_RUNS_FILE="$test_tmp/runs.json" \
	GH_TEST_CALLS="$test_tmp/list-fail.calls" \
	prune_workflow_runs release.yml 4 1 >"$test_tmp/list-fail.out" 2>&1; then
	fail "listing failure must not fail release retention"
fi
expect_contains "$test_tmp/list-fail.out" "skipping action history retention" "list failure warning"
expect_not_contains "$test_tmp/list-fail.calls" "-X DELETE" "list failure must not delete runs"

if ! GITHUB_RUN_ID=400 GH_TEST_RUNS_FILE="$test_tmp/bad-response.json" \
	GH_TEST_CALLS="$test_tmp/bad-response.calls" \
	prune_workflow_runs release.yml 4 1 >"$test_tmp/bad-response.out" 2>&1; then
	fail "invalid API response must not fail release retention"
fi
expect_contains "$test_tmp/bad-response.out" "skipping action history retention" "invalid response handling"
expect_not_contains "$test_tmp/bad-response.calls" "-X DELETE" "invalid response must not delete runs"

if ! GITHUB_RUN_ID=400 GH_TEST_RUNS_FILE="$test_tmp/runs.json" GH_TEST_DELETE_FAIL_ID=396 \
	GH_TEST_CALLS="$test_tmp/delete-fail.calls" \
	prune_workflow_runs release.yml 4 1 >"$test_tmp/delete-fail.out" 2>&1; then
	fail "deletion failure must not fail release retention"
fi
expect_contains "$test_tmp/delete-fail.out" "could not delete workflow run 396" "delete failure warning"
expect_contains "$test_tmp/delete-fail.out" "delete workflow run 395" "cleanup must continue after a deletion failure"
expect_contains "$test_tmp/delete-fail.calls" "/actions/runs/395" "remaining deletion attempted"
expect_contains "$test_tmp/delete-fail.out" "deleted 1 workflow run(s), 1 failed" "partial deletion summary"

echo "release version and retention helpers: ok"
