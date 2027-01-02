#!/usr/bin/env bash
# Runs every end-to-end test on both kinds of Docker (run.sh), several shares
# side by side on this one machine. It says how each share ended, and shows
# the whole output of those that failed.
#
# Usage: [SHARES=2] [AT_ONCE=4] scripts/e2e-docker/all.sh
#
# For a CI runner that stays: it first removes the containers a cancelled run
# left, so start it once at a time on a machine. Output goes to LOGS
# (default: a new folder).
set -euo pipefail
cd "$(dirname "$0")/../.."
SHARES="${SHARES:-2}"
AT_ONCE="${AT_ONCE:-4}"
LOGS="${LOGS:-$(mktemp -d)}"
LIMIT_GB=8 # a Docker's volume above this starts over
mkdir -p "$LOGS"

clean() { docker ps -aq --filter label=boatyard-e2e=1 | xargs -r docker rm -f -v >/dev/null; }
trap 'trap - TERM; kill 0' INT TERM
trap clean EXIT
clean

one() {
  local name="$1-$2" from=$SECONDS
  if DOCKER="$1" SHARD="$2/$SHARES" scripts/e2e-docker/run.sh > "$LOGS/$name.log" 2>&1; then
    echo "✓ $1 Docker, share $2/$SHARES: $(grep -c -- '^--- PASS' "$LOGS/$name.log") tests in $((SECONDS - from)) s"
  else
    echo "✗ $1 Docker, share $2/$SHARES failed after $((SECONDS - from)) s"
    touch "$LOGS/$name.failed"
  fi
}

# The least memory free while they run, as this machine has other work too.
( least=999999
  while sleep 3; do
    now="$(awk '/MemAvailable/ {print int($2 / 1024)}' /proc/meminfo)"
    if [ "$now" -lt "$least" ]; then least=$now; echo "$least" > "$LOGS/memory"; fi
  done ) &
watcher=$!

for share in $(seq "$SHARES"); do
  for kind in newest older; do
    while [ "$(jobs -rp | grep -vcx "$watcher")" -ge "$AT_ONCE" ]; do sleep 1; done
    one "$kind" "$share" &
  done
done
for job in $(jobs -p | grep -vx "$watcher"); do wait "$job"; done
kill "$watcher" 2>/dev/null || true

for failed in "$LOGS"/*.failed; do
  [ -e "$failed" ] || continue
  echo "::group::${failed##*/}"; cat "${failed%.failed}.log"; echo "::endgroup::"
done
echo "All of them: $SECONDS s; memory never below $(cat "$LOGS/memory") MB free"
docker system df -v --format '{{range .Volumes}}{{.Name}} {{.Size}}{{"\n"}}{{end}}' | grep '^boatyard-e2e' | while read -r volume size; do
  echo "$volume: $size"
  case "$size" in *GB) [ "${size%%[.G]*}" -lt "$LIMIT_GB" ] || docker volume rm "$volume" >/dev/null || true ;; esac
done
! ls "$LOGS"/*.failed >/dev/null 2>&1
