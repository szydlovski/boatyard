#!/usr/bin/env bash
# Boatyard Bridge with two real Boatyard servers (see ../e2e-fleet/fleet.sh):
# both join it, report, and one lets it send its alerts. Then the network of
# one is cut and restored, and Bridge itself is stopped while something fails.
#
# Usage: scripts/e2e-bridge/run.sh <boatyard-server> <boatyard CLI> <boatyard-bridge>
#
#   KEEP=1     leave everything running afterwards
#   PORT       Bridge's port on this machine (default 7373; the next one gets
#              the webhooks)
#
# Needs Docker, leave to run privileged containers, curl, jq and python3.
# About seven minutes: silence counts after two, and so does an alert that
# Bridge doesn't take.
set -euo pipefail

[ $# -eq 3 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 2; }
BIN="$(realpath "$1")"; CLI="$(realpath "$2")"; BRIDGE="$(realpath "$3")"
FLEETSH="$(cd "$(dirname "$0")/../e2e-fleet" && pwd)/fleet.sh"
PORT="${PORT:-7373}"; HOOKS=$((PORT + 1))
WORK="$(mktemp -d)"
START=$SECONDS
FAILED=()
PIDS=()
BRIDGE_PID=""

step() { printf '\n\033[1m▸ %s\033[0m  (%ds)\n' "$*" "$((SECONDS - START))"; }
check() {
  local what="$1"; shift
  if "$@"; then echo "  ✓ $what ($((SECONDS - START))s)"; else echo "  ✗ $what"; FAILED+=("$what"); fi
}
within() {
  local until=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do [ $SECONDS -lt $until ] || return 1; sleep 1; done
}
fleet() { local f="$1"; shift; FLEET="boatyard-bridge-$$-$f" FLEET_NODES=1 "$FLEETSH" "$@"; }
main() { echo "boatyard-bridge-$$-$1-main"; }
# at INSTANCE cmd…: run the CLI or curl against one of the two.
at() { local i="$1"; shift; ( eval "$(fleet "$i" env)"; BOATYARD_CONFIG="$WORK/cli-$i.json" "$@" ); }
put() { at "$1" sh -c 'curl -fsS -o /dev/null -X PUT -H "Authorization: Bearer $BOATYARD_TOKEN" -H "Content-Type: application/json" -d "$2" "$BOATYARD_SERVER/api/v1$1"' - "$2" "$3"; }
cleanup() {
  local code=$?
  [ ${#FAILED[@]} -eq 0 ] || code=1
  echo; echo "Webhooks:"; sed 's/^/  /' "$WORK/hooks" 2>/dev/null || true
  if [ $code -ne 0 ]; then
    echo "── Bridge's log ──"; tail -20 "$WORK/bridge.log" 2>/dev/null || true
    for i in a b; do echo "── $i's log ──"; fleet $i logs main 2>/dev/null | tail -20 || true; done
  fi
  if [ "${KEEP:-}" = 1 ]; then echo "Kept: Bridge on port $PORT (pid $BRIDGE_PID), its data in $WORK/data, containers $(main a) and $(main b)"
  else
    [ -z "$BRIDGE_PID" ] || kill "$BRIDGE_PID" 2>/dev/null || true
    for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
    fleet a down; fleet b down
    rm -rf "$WORK"
  fi
  if [ $code -eq 0 ]; then printf '\n✓ Bridge test passed in %ds\n' "$((SECONDS - START))"
  else printf '\n✗ Failed after %ds\n' "$((SECONDS - START))"; [ ${#FAILED[@]} -eq 0 ] || printf '  - %s\n' "${FAILED[@]}"; fi
  exit $code
}
trap cleanup EXIT

step "Starting two Boatyard servers, Bridge, and something that hears webhooks"
fleet a up "$BIN" nginx:alpine & UP=$!
fleet b up "$BIN" nginx:alpine
wait $UP
# This machine, as the servers see it.
HOST="$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' "boatyard-bridge-$$-a")"
HOST_B="$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' "boatyard-bridge-$$-b")"
cat > "$WORK/hooks.py" <<'PY'
import http.server, json, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        m = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        with open(sys.argv[2], "a") as f: f.write(f'{self.path[1:]} | {m.get("instance")} | {m["kind"]} | {m["title"]}\n')
        self.send_response(204); self.end_headers()
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1])), H).serve_forever()
PY
touch "$WORK/hooks"
python3 "$WORK/hooks.py" "$HOOKS" "$WORK/hooks" & PIDS+=($!)
bridge() { BRIDGE_DATA="$WORK/data" BRIDGE_LISTEN="0.0.0.0:$PORT" "$BRIDGE" >> "$WORK/bridge.log" 2>&1 & BRIDGE_PID=$!; }
bridge
TOKEN="$(BRIDGE_DATA="$WORK/data" within 10 test -s "$WORK/data/access-token" && cat "$WORK/data/access-token")"
B() { curl -fsS --noproxy '*' --max-time 10 -X "$1" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' ${3:+-d "$3"} "http://127.0.0.1:$PORT/api/v1$2"; }
within 10 B GET /overview
B PUT /system/alerts "{\"webhookUrl\":\"http://127.0.0.1:$HOOKS/bridge\"}" >/dev/null
put a /system/alerts "{\"webhookUrl\":\"http://$HOST:$HOOKS/a\"}"
put b /system/alerts "{\"webhookUrl\":\"http://$HOST_B:$HOOKS/b\"}"
put a /appearance '{"name":"Alpha","theme":"graphite","density":100,"radius":100}'
put b /appearance '{"name":"Beta","theme":"graphite","density":100,"radius":100}'
heard() { grep -qF "$1" "$WORK/hooks"; }
state() { B GET /overview | jq -e --arg n "$1" --arg s "$2" '.instances[] | select(.name == $n and .state == $s)'; }
seen() { B GET /services | jq -e --arg n "$1" --arg i "$2" --arg s "$3" '.[] | select(.name == $n and .instanceName == $i and .state == $s)'; }

step "Joining"
code() { B POST /join-codes "{\"url\":\"http://$1:$PORT\"}" | jq -r .code; }
for i in a b; do
  mkdir "$WORK/$i"
  cat > "$WORK/$i/boatyard.json" <<JSON
{ "name": "demo", "services": { "web-$i": { "image": "nginx:alpine", "domains": [{ "host": "$i.demo.test", "port": 80, "https": false }] } } }
JSON
done
C="$(code "$HOST")"
check "Alpha joins with a code" at a "$CLI" bridge join "$C" --yes
twice() { ! at b "$CLI" bridge join "$C" --yes >/dev/null 2>&1; }
check "the code doesn't work again" twice
check "Beta joins with its own" at b "$CLI" bridge join "$(code "$HOST_B")" --yes
check "Alpha has reported" within 30 state Alpha ok
check "Beta has reported" within 30 state Beta ok
at a "$CLI" up "$WORK/a" --project demo --env production > "$WORK/up-a.log" 2>&1 & UP=$!
at b "$CLI" up "$WORK/b" --project demo --env production > "$WORK/up-b.log" 2>&1 || cat "$WORK/up-b.log"
wait $UP || cat "$WORK/up-a.log"
check "a service on Alpha shows up" within 45 seen web-a Alpha running
check "a service on Beta shows up" within 45 seen web-b Beta running

# fail INSTANCE: a deploy that can't work.
fail() {
  sed -i 's/nginx:alpine/registry.invalid\/nothing:1/' "$WORK/$1/boatyard.json"
  at "$1" "$CLI" up "$WORK/$1" --project demo --env production > "$WORK/fail-$1.log" 2>&1 || true
}
step "Alerts through Bridge, for Alpha only"
at a "$CLI" bridge alerts on
fail a & UP=$!; fail b; wait $UP
check "Bridge sends Alpha's failed deploy" within 40 heard "bridge | Alpha | operation_failed"
check "Beta sends its own" within 40 heard "b | Beta | operation_failed"
sleep 40 # another report, so Bridge has heard of Beta's
check "Alpha doesn't send it too" bash -c "! grep -q '^a | ' '$WORK/hooks'"
check "Bridge doesn't send Beta's" bash -c "! grep -q '^bridge | Beta | operation_failed' '$WORK/hooks'"
lists_both() { [ "$(B GET /alerts | jq '[.alerts[] | select(.kind == "operation_failed")] | length')" = 2 ]; }
check "Bridge lists both" lists_both

step "Cutting Beta's network"
docker exec "$(main b)" sh -c "iptables -I OUTPUT -d $HOST_B -j DROP && iptables -I INPUT -s $HOST_B -p tcp --sport $PORT -j DROP"
check "Bridge says that Beta is quiet" within 160 heard "bridge | Boatyard Bridge | instance_quiet | Beta is quiet"
docker exec "$(main b)" sh -c "iptables -D OUTPUT -d $HOST_B -j DROP && iptables -D INPUT -s $HOST_B -p tcp --sport $PORT -j DROP"
check "and that it is back" within 90 heard "bridge | Boatyard Bridge | instance_back | Beta reports again"
check "each of them once" bash -c "[ \$(grep -c 'instance_quiet' '$WORK/hooks') = 1 ] && [ \$(grep -c 'instance_back' '$WORK/hooks') = 1 ]"

step "Stopping Bridge while a deploy on Alpha fails"
kill "$BRIDGE_PID"; wait "$BRIDGE_PID" || true
sed -i 's/nothing:1/nothing:2/' "$WORK/a/boatyard.json"
at a "$CLI" up "$WORK/a" --project demo --env production > "$WORK/fail2.log" 2>&1 || true
check "Alpha sends it itself after two minutes" within 170 heard "a | Alpha | operation_failed"
bridge
# A failed deploy with the old version still running is a warning, so the
# instance stays "ok"; the new failure is in what needs attention.
told() { B GET /overview | jq -e '.instances[] | select(.name == "Alpha" and .state == "ok") | .attention[] | select(.kind == "failed" and (.message | contains("nothing:2")))'; }
check "Bridge has Alpha's report again, with the failure" within 60 told
sleep 10
check "nobody is told twice" bash -c "[ \$(grep -c 'Alpha | operation_failed' '$WORK/hooks') = 2 ]"
check "a restart of Bridge isn't silence" bash -c "! grep -q 'instances_quiet\|Alpha is quiet' '$WORK/hooks'"

step "Leaving"
at b "$CLI" bridge leave --yes
only_alpha() { [ "$(B GET /overview | jq -c '[.instances[].name]')" = '["Alpha"]' ]; }
check "Beta is gone from Bridge" only_alpha
