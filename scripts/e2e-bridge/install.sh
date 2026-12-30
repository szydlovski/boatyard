#!/usr/bin/env bash
# scripts/install-bridge.sh on clean systems in containers: Alpine with
# OpenRC and Ubuntu with systemd. A first install, a crash, an upgrade that
# works and one that doesn't, both by hand and by Bridge itself.
#
# Usage: scripts/e2e-bridge/install.sh <boatyard-bridge> <a later one>
#
# Both must be built as releases (-X main.version=1.2.3).
#
#   OPENRC_IMAGE, SYSTEMD_IMAGE   other images, which have their init system
#                                 already (nothing is installed in them)
#
# Needs Docker, leave to run privileged containers, curl, jq and python3.
# About a minute.
set -euo pipefail
[ $# -eq 2 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 2; }
BIN="$(realpath "$1")"; LATER="$(realpath "$2")"
WAS="$("$BIN" version)"; NEXT="$("$LATER" version)"; BROKEN=999.0.0
SCRIPT="$(cd "$(dirname "$0")/.." && pwd)/install-bridge.sh"

# A GitHub of our own: files at the addresses that Bridge asks for.
GITHUB="$(mktemp -d)"
go_arch() { case "$(uname -m)" in x86_64) echo amd64 ;; *) echo arm64 ;; esac; }
release() { # release VERSION FILE
  local file; file="boatyard-bridge-linux-$(go_arch)"
  mkdir -p "$GITHUB/repos/me/fork/git/matching-refs/tags" "$GITHUB/repos/me/fork/releases/tags" "$GITHUB/me/fork/releases/download/bridge-v$1"
  cp "$2" "$GITHUB/me/fork/releases/download/bridge-v$1/$file"
  (cd "$GITHUB/me/fork/releases/download/bridge-v$1" && sha256sum "$file" > "$file.sha256")
  echo "{\"body\": \"Notes\", \"assets\": [{\"name\": \"$file\"}, {\"name\": \"$file.sha256\"}]}" > "$GITHUB/repos/me/fork/releases/tags/bridge-v$1"
}
# Says its version, but never starts.
printf '#!/bin/sh\n[ "${1#--}" = version ] && echo %s && exit\nexit 1\n' "$BROKEN" > "$GITHUB/broken"; chmod +x "$GITHUB/broken"
release "$NEXT" "$LATER"
release "$BROKEN" "$GITHUB/broken"
GATEWAY="$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}')"
python3 - "$GITHUB" "$GATEWAY" "$NEXT" "$BROKEN" <<'PY' &
import http.server, json, os, sys
root, host, then, broken = sys.argv[1:]
class Files(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *a): super().__init__(*a, directory=root)
    def log_message(self, *a): pass
    def do_GET(self):
        # The broken one is out once a machine runs the one before it.
        if not self.path.endswith("/matching-refs/tags/bridge-v"): return super().do_GET()
        out = [then] + ([broken] if os.path.exists(f"{root}/broken-for-{self.client_address[0]}") else [])
        body = json.dumps([{"ref": "refs/tags/bridge-v" + v} for v in out]).encode()
        self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
s = http.server.ThreadingHTTPServer((host, 0), Files)
with open(root + "/port.new", "w") as f: f.write(str(s.server_port))
os.rename(root + "/port.new", root + "/port")
s.serve_forever()
PY
SERVER=$!
trap 'kill $SERVER 2>/dev/null || true; rm -rf "$GITHUB"' EXIT
until [ -s "$GITHUB/port" ]; do kill -0 $SERVER; sleep 0.1; done
GITHUB_URL="http://$GATEWAY:$(cat "$GITHUB/port")"

one() { # one INIT IMAGE PREPARE
  local init="$1" image="$2" prepare="$3" fails=0 token
  box="boatyard-bridge-install-$$-$1" # not local: the trap runs after this function
  in_() { docker exec -i "$box" sh -c "$1"; }
  check() { if in_ "$2" >/dev/null 2>&1; then echo "  ✓ $init: $1"; else echo "  ✗ $init: $1"; fails=1; fi; }
  answers='for i in 1 2 3 4 5 6 7 8 9 10; do BRIDGE_LISTEN=127.0.0.1:7301 boatyard-bridge health && exit 0; sleep 1; done; exit 1'
  trap 'docker rm -f -v "$box" >/dev/null 2>&1 || true; docker rmi "$box" >/dev/null 2>&1 || true' EXIT

  if [ "$init" = systemd ]; then
    if [ -n "$prepare" ]; then
      docker build -q -t "$box" - >/dev/null <<DOCKER
FROM $image
RUN $prepare
DOCKER
      image="$box"
    fi
    docker run -d --privileged --cgroupns private --tmpfs /run --name "$box" "$image" /sbin/init >/dev/null
    in_ 'for i in $(seq 30); do [ -d /run/systemd/system ] && systemctl list-units >/dev/null 2>&1 && exit 0; sleep 0.5; done; exit 1'
  else
    docker run -d --privileged --init --name "$box" "$image" sleep 3600 >/dev/null
    [ -z "$prepare" ] || in_ "$prepare" >/dev/null
    # --init reaps what has stopped; without it OpenRC waits for it forever.
    # Docker set the network up, and OpenRC is told that it has booted.
    in_ 'echo "rc_provide=\"net\"" >> /etc/rc.conf; mkdir -p /run/openrc; touch /run/openrc/softlevel'
  fi
  docker cp -q "$BIN" "$box:/opt/good"
  docker cp -q "$GITHUB/broken" "$box:/opt/bad"
  run() { docker exec -i -e BRIDGE_BINARY="$1" -e BRIDGE_LISTEN=0.0.0.0:7301 -e BRIDGE_URL=https://bridge.example.test "$box" sh -s < "$SCRIPT" 2>&1; }

  run /opt/good | sed "s/^/    /; s/pbt_.*/pbt_…/"
  check "it runs" "$answers"
  check "as its own user" 'p=$(pidof boatyard-bridge); for x in $p; do [ "$(stat -c %U /proc/$x)" = boatyard-bridge ] && exit 0; done; exit 1'
  check "its data is its own" '[ "$(stat -c "%U %a" /var/lib/boatyard-bridge)" = "boatyard-bridge 700" ]'
  check "the settings are kept" 'grep -qx BRIDGE_URL=https://bridge.example.test /etc/boatyard-bridge.env'
  check "it starts with the machine" 'systemctl is-enabled boatyard-bridge || rc-update show default | grep boatyard-bridge'
  token="$(in_ 'cat /var/lib/boatyard-bridge/access-token')"
  in_ 'pkill -9 -x boatyard-bridge 2>/dev/null || kill -9 $(pidof boatyard-bridge)'; sleep 1
  check "it is back after a crash" "$answers"
  in_ "printf 'BRIDGE_REPO=me/fork\nBRIDGE_GITHUB=$GITHUB_URL\n' >> /etc/boatyard-bridge.env"
  if run /opt/good | grep -q "it was"; then echo "  ✓ $init: a second run upgrades"; else echo "  ✗ $init: a second run upgrades"; fails=1; fi
  check "with the same token" "[ \"\$(cat /var/lib/boatyard-bridge/access-token)\" = '$token' ]"
  if run /opt/bad > "/tmp/$box.bad"; then echo "  ✗ $init: a version that doesn't start is refused"; fails=1; else
    if grep -q "Put .* back, which runs" "/tmp/$box.bad"; then echo "  ✓ $init: a version that doesn't start is swapped back"; else echo "  ✗ $init: a version that doesn't start is swapped back"; cat "/tmp/$box.bad"; fails=1; fi
  fi
  rm -f "/tmp/$box.bad"
  check "and the old one answers" "$answers"

  # Bridge updates itself, as its Update button does.
  local ip; ip="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$box")"
  api() { curl -fsS -m 20 --noproxy '*' -H "Authorization: Bearer $token" -H 'Content-Type: application/json' "http://$ip:7301/api/v1$1" "${@:2}" 2>/dev/null; }
  becomes() { for _ in $(seq 40); do [ "$(api "$1" | jq -r "$2")" != "$3" ] || return 0; sleep 0.5; done; return 1; }
  now() { if becomes "$2" "$3" "$4"; then echo "  ✓ $init: $1"; else echo "  ✗ $init: $1: $(api "$2")"; fails=1; fi; }
  now "it finds the later release" "/system/update?check=now" .latest "$NEXT"
  api /system/update -d "{\"version\": \"$NEXT\"}" >/dev/null || true
  now "and updates itself" /system .version "$NEXT"
  now "which it takes for done" "/system/update?check=no" .cannot null
  in_ 'pkill -9 -x boatyard-bridge 2>/dev/null || kill -9 $(pidof boatyard-bridge)'; sleep 1
  now "it is still that one after a crash" /system .version "$NEXT"
  touch "$GITHUB/broken-for-$ip"
  now "it finds one that doesn't start" "/system/update?check=now" .latest "$BROKEN"
  api /system/update -d "{\"version\": \"$BROKEN\"}" >/dev/null || true
  now "which fails" "/system/update?check=no" .failed.version "$BROKEN"
  now "and the one before it is back" /system .version "$NEXT"
  if (run /opt/bad || true) | grep -q "Put $NEXT back, which runs"; then echo "  ✓ $init: failing by hand brings the same one back"; else echo "  ✗ $init: failing by hand brings the same one back"; fails=1; fi
  now "with that version" /system .version "$NEXT"
  if run /opt/good | grep -q "$WAS runs (it was $NEXT)"; then echo "  ✓ $init: installing by hand goes before that"; else echo "  ✗ $init: installing by hand goes before that"; fails=1; fi
  now "with the version that was asked for" /system .version "$WAS"
  if [ $fails != 0 ]; then in_ 'journalctl -u boatyard-bridge -n 20 --no-pager 2>/dev/null || tail -n 20 /var/log/boatyard-bridge.log' || true; fi
  return $fails
}

# Each in a shell of its own, at the same time.
(one openrc "${OPENRC_IMAGE:-alpine:3}" "$([ -n "${OPENRC_IMAGE:-}" ] || echo 'apk add --no-cache openrc')") & A=$!
(one systemd "${SYSTEMD_IMAGE:-ubuntu:24.04}" "$([ -n "${SYSTEMD_IMAGE:-}" ] || echo 'apt-get update -qq && apt-get install -y -qq systemd systemd-sysv procps')") & B=$!
code=0
wait $A || code=1
wait $B || code=1
[ $code = 0 ] && echo "✓ Installing works" || echo "✗ Installing failed"
exit $code
