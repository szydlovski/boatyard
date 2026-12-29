#!/usr/bin/env bash
# Whether this very commit has passed every test already, for ci.yml and
# release.yml: adds tested=true or tested=false to $GITHUB_OUTPUT.
#
# What counts is a finished, green run of one of those two workflows on the
# same commit, started by a push or by hand in this repository. A pull
# request's run doesn't: it tests a merge, and a fork can change what it runs.
# When GitHub can't say, the tests run.
#
# Needs GH_TOKEN with leave to read Actions, GITHUB_REPOSITORY and GITHUB_SHA.
set -euo pipefail
found=""
for workflow in ci.yml release.yml; do
  found="$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/$workflow/runs?head_sha=$GITHUB_SHA&status=success&per_page=100" |
    jq -r --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" '
      [.workflow_runs[] | select(.head_sha == $sha and .conclusion == "success"
        and (.event == "push" or .event == "workflow_dispatch")
        and .head_repository.full_name == $repo) | .html_url][0] // empty')" || found=""
  [ -z "$found" ] || break
done
if [ -n "$found" ]; then
  echo "tested=true" >> "$GITHUB_OUTPUT"
  echo "This commit has passed every test already, so they don't run again: $found" | tee -a "$GITHUB_STEP_SUMMARY"
else
  echo "tested=false" >> "$GITHUB_OUTPUT"
  echo "No green run of this commit yet: the tests run." | tee -a "$GITHUB_STEP_SUMMARY"
fi
