#!/usr/bin/env bash
# Whether this very commit has passed every test already, for tests.yml:
# adds tested=true or tested=false to $GITHUB_OUTPUT.
#
# What counts is a finished, green run of ci.yml or release.yml on the same
# commit, started by a push or by hand in this repository. A pull request's
# run doesn't: it tests a merge. When GitHub can't say, the tests run.
#
# Needs GH_TOKEN with leave to read Actions, GITHUB_REPOSITORY, GITHUB_SHA
# and GITHUB_RUN_ID.
set -euo pipefail
runs() {
  curl -fsS -H "Authorization: Bearer $GH_TOKEN" -H "Accept: application/vnd.github+json" \
    "${GITHUB_API_URL:-https://api.github.com}/repos/$GITHUB_REPOSITORY/actions/workflows/$1/runs?head_sha=$GITHUB_SHA&per_page=100" |
    jq -c --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" --arg me "${GITHUB_RUN_ID:-}" '
      .workflow_runs[] | select(.head_sha == $sha and (.id | tostring) != $me
        and (.event == "push" or .event == "workflow_dispatch")
        and .head_repository.full_name == $repo) | {status, conclusion, html_url}'
}
found=""
# The run before this one on the same runner may have ended a moment ago,
# with GitHub not calling it finished yet: then ask again for a little while.
for _ in 1 2 3 4; do
  all="$(runs ci.yml && runs release.yml)" || { all=""; break; }
  found="$(jq -rs '[.[] | select(.conclusion == "success") | .html_url][0] // empty' <<<"$all")"
  [ -z "$found" ] && jq -es 'any(.[]; .status == "in_progress")' <<<"$all" >/dev/null || break
  sleep 5
done
if [ -n "$found" ]; then
  echo "tested=true" >> "$GITHUB_OUTPUT"
  echo "This commit has passed every test already, so they don't run again: $found" | tee -a "$GITHUB_STEP_SUMMARY"
else
  echo "tested=false" >> "$GITHUB_OUTPUT"
  echo "No green run of this commit yet: the tests run." | tee -a "$GITHUB_STEP_SUMMARY"
fi
