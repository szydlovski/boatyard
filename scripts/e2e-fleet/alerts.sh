#!/usr/bin/env bash
# Alerts about another server, on two real ones (see fleet.sh): node2 fills
# its disk, is busy, has a container that keeps restarting, and then goes
# quiet. The main server must say so each time, naming node2, and keep quiet
# about its own disk. It also checks that the main server gets CPU and memory
# of the service on node2.
#
# Usage: scripts/e2e-fleet/alerts.sh <boatyard-server> <boatyard CLI>
#
#   KEEP=1     leave the servers running afterwards (fleet.sh env, fleet.sh down)
#   FLEET      name prefix (default boatyard-alerts-<pid>)
#
# Needs root (each server gets a disk of its own). Up to nine minutes: disks
# and CPU are checked every five minutes, and silence counts after two.
set -euo pipefail

[ $# -eq 2 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 2; }
BIN="$(realpath "$1")"
CLI="$(realpath "$2")"
HERE="$(cd "$(dirname "$0")" && pwd)"
export FLEET="${FLEET:-boatyard-alerts-$$}" FLEET_DISK=3000
WORK="$(mktemp -d)"
export BOATYARD_CONFIG="$WORK/cli.json"
START=$SECONDS
FAILED=()

fleet() { "$HERE/fleet.sh" "$@"; }
step() { printf '\n\033[1m▸ %s\033[0m  (%ds)\n' "$*" "$((SECONDS - START))"; }
check() {
  local what="$1"; shift
  if "$@"; then echo "  ✓ $what ($((SECONDS - START))s)"; else echo "  ✗ $what"; FAILED+=("$what"); fi
}
within() {
  local until=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do [ $SECONDS -lt $until ] || return 1; sleep 1; done
}
cleanup() {
  local code=$?
  [ ${#FAILED[@]} -eq 0 ] || code=1
  echo; echo "Alerts:"; get /system/alerts 2>/dev/null | jq -r '.recent[] | "  \(.at[11:19]) \(.kind): \(.title) | \(.message)"' || true
  if [ $code -ne 0 ]; then
    echo; echo "── main's log ──"; fleet logs main 2>/dev/null | tail -30 || true
    echo "── node2's log ──"; fleet logs node2 2>/dev/null | tail -20 || true
  fi
  if [ "${KEEP:-}" = 1 ]; then echo "Kept: FLEET=$FLEET $HERE/fleet.sh env|down"; else fleet down; fi
  rm -rf "$WORK"
  if [ $code -eq 0 ]; then printf '\n✓ Alerts test passed in %ds\n' "$((SECONDS - START))"
  else printf '\n✗ Failed after %ds\n' "$((SECONDS - START))"; [ ${#FAILED[@]} -eq 0 ] || printf '  - %s\n' "${FAILED[@]}"; fi
  exit $code
}
trap cleanup EXIT

step "Starting two servers"
fleet up "$BIN" nginx:alpine
eval "$(fleet env)"
BOOTED=$SECONDS

get() { curl -fsS --max-time 10 -H "Authorization: Bearer $BOATYARD_TOKEN" "$BOATYARD_SERVER/api/v1$1"; }
# told KIND TEXT: an alert of that kind has TEXT in its title or message.
told() { get /system/alerts | jq -e --arg k "$1" --arg t "$2" '.recent[] | select(.kind == $k and ((.title + " " + .message) | contains($t)))' >/dev/null; }
silent() { ! told "$1" "$2"; }
used() { get "/servers/$NODE_ID/metrics?range=1h" | jq -e --arg s "$SVC" '.latest.services[$s].memory > 0'; }

NODE_ID="$(get /servers | jq -r '.[] | select(.name == "node2") | .id')"

step "A service on node2"
mkdir "$WORK/st"
cat > "$WORK/st/boatyard.json" <<'JSON'
{ "name": "watch", "services": { "web": { "server": "node2", "image": "nginx:alpine",
  "domains": [{ "host": "web.watch.test", "port": 80, "https": false }] } } }
JSON
"$CLI" up "$WORK/st" --project watch --env production > "$WORK/up.log" 2>&1 || { cat "$WORK/up.log"; exit 1; }
SVC="$(get /services | jq -r '.[] | select(.name == "web") | .id')"
check "its memory reaches the main server" within 60 used

step "Filling node2's disk and keeping it busy"
curl -fsS -o /dev/null -X PUT -H "Authorization: Bearer $BOATYARD_TOKEN" -H 'Content-Type: application/json' \
  -d '{"cpuPercent":20}' "$BOATYARD_SERVER/api/v1/system/alerts"
fleet exec node2 sh -c 'fallocate -l $(( ($(df -k /var/lib/docker | tail -1 | awk "{print \$4}") - 60000) * 1024 )) /var/lib/docker/ballast'
for _ in $(seq "$(nproc)"); do docker exec -d "$NODE" timeout 330 sh -c 'while :; do :; done'; done

step "A container that keeps restarting"
C="$(fleet exec node2 docker ps -q --filter "label=dev.boatyard.service=$SVC")"
fleet exec node2 docker exec "$C" sh -c 'printf "#!/bin/sh\nexit 1\n" > /docker-entrypoint.sh; kill 1' || true
check "restarts are told" within 90 told container_restarting "keeps restarting"
check "with the server's name" told container_restarting "on node2"

check "the full disk is told, naming node2" within 330 told disk_low "Disk almost full on node2"
check "the busy CPU is told, naming node2" within 330 told cpu_high "on node2"
check "nothing about the main server's disk" silent disk_low "Disk almost full:"

step "node2 goes quiet (alerts start three minutes after a start)"
while [ $((SECONDS - BOOTED)) -lt 60 ]; do sleep 1; done
fleet cut all
check "its silence is told without having asked for it" within 260 told server_offline "node2 is offline"
fleet heal
check "and its return" within 120 told server_online "node2 is back"
