#!/usr/bin/env bash
# Runs the end-to-end tests, or one share of them, against the Docker here.
# run.sh gives them a Docker of their own; tests.yml spreads the shares over
# several machines.
#
# Usage: [SHARD=2/5] scripts/e2e-docker/tests.sh [test name regexp]
#
# Every test is in exactly one share. seconds.txt says how long each takes,
# only so that the shares end at about the same time: a test that isn't in it
# runs all the same.
set -euo pipefail
cd "$(dirname "$0")/../.."
RUN="${1:-^(TestDrill|TestE2E|TestClients)}"
SHARD="${SHARD:-1/1}"
if ! [[ "$SHARD" =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || [ "${BASH_REMATCH[1]}" -gt "${BASH_REMATCH[2]}" ]; then
  echo "SHARD is $SHARD, not such as 2/5" >&2
  exit 1
fi
N="${BASH_REMATCH[1]}" OF="${BASH_REMATCH[2]}"
PACKAGES=(./internal/engine/ ./internal/e2e/)

all="$(go test -list "$RUN" "${PACKAGES[@]}")"
all="$(grep '^Test' <<<"$all" | sort -u)" || { echo "No test is called $RUN" >&2; exit 1; }
# The longest first, each to the share with the least to do so far.
mine="$(awk 'NR == FNR { if ($1 !~ /^#/) s[$1] = $2; next } { print (($1 in s) ? s[$1] : 20), $1 }' \
    scripts/e2e-docker/seconds.txt - <<<"$all" | sort -k1,1nr -k2,2 |
  awk -v n="$N" -v of="$OF" '
    { best = 1; for (i = 2; i <= of; i++) if (load[i] + 0 < load[best] + 0) best = i
      load[best] += $1; if (best == n) print $2 }')"
[ -n "$mine" ] || { echo "Nothing to do for share $SHARD"; exit 0; }
echo "Share $SHARD: $(wc -l <<<"$mine") of $(wc -l <<<"$all") tests"
BOATYARD_E2E_DOCKER=1 go test -p 1 -count=1 -timeout 40m -v -run "^($(paste -sd'|' <<<"$mine"))\$" "${PACKAGES[@]}"
