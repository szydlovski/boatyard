#!/usr/bin/env bash
# scripts/install-bridge.sh on clean systems in containers: Alpine with
# OpenRC and Ubuntu with systemd. A first install, a crash, an upgrade that
# works and one that doesn't.
#
# Usage: scripts/e2e-bridge/install.sh <passify-bridge>
#
#   OPENRC_IMAGE, SYSTEMD_IMAGE   other images, which have their init system
#                                 already (nothing is installed in them)
#
# Needs Docker and leave to run privileged containers. Under a minute.
set -euo pipefail
[ $# -eq 1 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 2; }
BIN="$(realpath "$1")"
SCRIPT="$(cd "$(dirname "$0")/.." && pwd)/install-bridge.sh"

one() { # one INIT IMAGE PREPARE
  local init="$1" image="$2" prepare="$3" fails=0 token
  box="passify-bridge-install-$$-$1" # not local: the trap runs after this function
  in_() { docker exec -i "$box" sh -c "$1"; }
  check() { if in_ "$2" >/dev/null 2>&1; then echo "  ✓ $init: $1"; else echo "  ✗ $init: $1"; fails=1; fi; }
  answers='for i in 1 2 3 4 5 6 7 8 9 10; do BRIDGE_LISTEN=127.0.0.1:7301 passify-bridge health && exit 0; sleep 1; done; exit 1'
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
  docker cp -q "$BIN" "$box:/tmp/good"
  # Says its version, but never starts.
  in_ 'printf "#!/bin/sh\n[ \"\$1\" = version ] && echo 9.9.9 && exit\nexit 1\n" > /tmp/bad; chmod +x /tmp/bad'
  run() { docker exec -i -e BRIDGE_BINARY="$1" -e BRIDGE_LISTEN=127.0.0.1:7301 -e BRIDGE_URL=https://bridge.example.test "$box" sh -s < "$SCRIPT" 2>&1; }

  run /tmp/good | sed "s/^/    /; s/pbt_.*/pbt_…/"
  check "it runs" "$answers"
  check "as its own user" 'p=$(pidof passify-bridge); for x in $p; do [ "$(stat -c %U /proc/$x)" = passify-bridge ] && exit 0; done; exit 1'
  check "its data is its own" '[ "$(stat -c "%U %a" /var/lib/passify-bridge)" = "passify-bridge 700" ]'
  check "the settings are kept" 'grep -qx BRIDGE_URL=https://bridge.example.test /etc/passify-bridge.env'
  check "it starts with the machine" 'systemctl is-enabled passify-bridge || rc-update show default | grep passify-bridge'
  token="$(in_ 'cat /var/lib/passify-bridge/access-token')"
  in_ 'pkill -9 -x passify-bridge 2>/dev/null || kill -9 $(pidof passify-bridge)'; sleep 1
  check "it is back after a crash" "$answers"
  if run /tmp/good | grep -q "it was"; then echo "  ✓ $init: a second run upgrades"; else echo "  ✗ $init: a second run upgrades"; fails=1; fi
  check "with the same token" "[ \"\$(cat /var/lib/passify-bridge/access-token)\" = '$token' ]"
  if run /tmp/bad > "/tmp/$box.bad"; then echo "  ✗ $init: a version that doesn't start is refused"; fails=1; else
    if grep -q "Put .* back, which runs" "/tmp/$box.bad"; then echo "  ✓ $init: a version that doesn't start is swapped back"; else echo "  ✗ $init: a version that doesn't start is swapped back"; cat "/tmp/$box.bad"; fails=1; fi
  fi
  rm -f "/tmp/$box.bad"
  check "and the old one answers" "$answers"
  if [ $fails != 0 ]; then in_ 'journalctl -u passify-bridge -n 20 --no-pager 2>/dev/null || tail -n 20 /var/log/passify-bridge.log' || true; fi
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
