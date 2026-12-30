#!/bin/sh
# Installs or upgrades Boatyard Bridge, which oversees several Boatyard
# instances. Any Linux with systemd or OpenRC (Alpine); no Docker needed.
#
#   curl -fsSL https://raw.githubusercontent.com/szydlovski/boatyard/main/scripts/install-bridge.sh | sudo sh
#
# (or wget -qO-). Running it again upgrades. Settings for a first install go
# before sh, and into the settings file:
#   … | sudo BRIDGE_URL=https://bridge.example.com sh
#
#   BRIDGE_VERSION=0.1.0           a specific version (default: the newest)
#   BRIDGE_BINARY=./boatyard-bridge  a binary you built or downloaded
#   BRIDGE_REPO=owner/name          a fork's releases
#
# What it sets up:
#   /usr/local/bin/boatyard-bridge   the app, one file; .prev is the last one
#   /etc/boatyard-bridge.env         settings
#   /var/lib/boatyard-bridge/        its data, and in update/ the version it
#                                   updated itself to, which runs instead
#   the service boatyard-bridge      run by a user of the same name
set -eu

NAME=boatyard-bridge
# One that was set up under the old name keeps its paths, user and service.
if [ -e /usr/local/bin/passify-bridge ] && [ ! -e /usr/local/bin/boatyard-bridge ]; then NAME=passify-bridge; fi
paths() { BIN=/usr/local/bin/$NAME; CONF=/etc/$NAME.env; DATA=/var/lib/$NAME; }
paths
REPO="${BRIDGE_REPO:-szydlovski/boatyard}"

die() { echo "✗ $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die "Run this as root (sudo)."
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "Boatyard Bridge runs on amd64 and arm64 Linux, not $(uname -m)." ;;
esac
if [ -d /run/systemd/system ]; then INIT=systemd
elif command -v openrc-run >/dev/null 2>&1; then INIT=openrc
else die "Neither systemd nor OpenRC runs here."; fi

fetch() { # fetch URL: to stdout
  if command -v curl >/dev/null 2>&1; then curl -fsSL --retry 3 "$1"; else wget -qO- "$1"; fi
}

# ---- the new binary, checked, before anything changes ----
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
trap 'exit 1' INT TERM HUP
if [ -n "${BRIDGE_BINARY:-}" ]; then
  cp "$BRIDGE_BINARY" "$TMP/bin"
else
  VERSION="${BRIDGE_VERSION:-}"; VERSION="${VERSION#v}"
  if [ -z "$VERSION" ]; then
    # Bridge's releases sit among Boatyard's, as bridge-v…, and "latest" is
    # always a Boatyard.
    fetch "https://api.github.com/repos/$REPO/releases?per_page=100" > "$TMP/releases" || die "Couldn't ask GitHub for the newest version."
    VERSION="$(grep -o '"tag_name": *"bridge-v[0-9.]*"' "$TMP/releases" | sed 's/.*bridge-v//; s/"//' | sort -t. -k1,1n -k2,2n -k3,3n | tail -n 1)"
    [ -n "$VERSION" ] || die "No release of Boatyard Bridge found in $REPO."
  fi
  # Every release carries it under both names, but the first one, 0.1.0, only
  # as passify-bridge. That one updates itself only when installed as such.
  BASE="https://github.com/$REPO/releases/download/bridge-v$VERSION"
  if [ "$NAME" = boatyard-bridge ] && [ ! -e "$BIN" ] && ! fetch "$BASE/$NAME-linux-$ARCH.sha256" >/dev/null 2>&1; then
    NAME=passify-bridge
    paths
  fi
  URL="$BASE/$NAME-linux-$ARCH"
  echo "▸ Downloading Boatyard Bridge $VERSION ($ARCH)"
  fetch "$URL" > "$TMP/bin" || die "Couldn't download $URL"
  WANT="$(fetch "$URL.sha256" | cut -d' ' -f1)" || true
  GOT="$(sha256sum "$TMP/bin" | cut -d' ' -f1)"
  [ -n "$WANT" ] && [ "$WANT" = "$GOT" ] || die "The download doesn't match its checksum; nothing was changed."
fi
chmod 0755 "$TMP/bin"
NEW="$("$TMP/bin" version)" || die "The new binary doesn't run here; nothing was changed."

# ---- user, data, settings ----
if ! id "$NAME" >/dev/null 2>&1; then
  if command -v useradd >/dev/null 2>&1; then
    useradd --system --user-group --home-dir "$DATA" --no-create-home --shell /usr/sbin/nologin "$NAME"
  else
    addgroup -S "$NAME"
    adduser -S -D -H -h "$DATA" -s /sbin/nologin -G "$NAME" "$NAME"
  fi
fi
mkdir -p "$DATA"
chown "$NAME:$NAME" "$DATA"
chmod 0700 "$DATA"

if [ ! -f "$CONF" ]; then
  setting() { # setting KEY VALUE EXAMPLE
    if [ -n "$2" ]; then echo "$1=$2"; else echo "#$1=$3"; fi
  }
  {
    echo "# Boatyard Bridge's settings: KEY=value, without spaces. Restart it after a change."
    echo "BRIDGE_DATA=$DATA"
    echo
    echo "# Where it listens. Leave 127.0.0.1 when a proxy or tunnel on this machine"
    echo "# answers for it; use [::]:8443 or so to be reached directly."
    echo "BRIDGE_LISTEN=${BRIDGE_LISTEN:-127.0.0.1:7272}"
    echo
    echo "# The address you open and the instances report to."
    setting BRIDGE_URL "${BRIDGE_URL:-}" https://bridge.example.com
    echo
    echo "# To serve https itself. The user $NAME must be able to read both files."
    setting BRIDGE_TLS_CERT "${BRIDGE_TLS_CERT:-}" /etc/$NAME/cert.pem
    setting BRIDGE_TLS_KEY "${BRIDGE_TLS_KEY:-}" /etc/$NAME/key.pem
    echo
    echo "# Proxies whose word on a visitor's address counts, with commas."
    setting BRIDGE_TRUSTED_PROXIES "${BRIDGE_TRUSTED_PROXIES:-}" 127.0.0.1
    echo
    echo "# Where updates come from, if not from szydlovski/boatyard."
    setting BRIDGE_REPO "${BRIDGE_REPO:-}" owner/name
  } > "$TMP/conf"
  install -m 0644 "$TMP/conf" "$CONF"
fi

# ---- service ----
if [ "$INIT" = systemd ]; then
  cat > /etc/systemd/system/$NAME.service <<UNIT
[Unit]
Description=Boatyard Bridge
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=0

[Service]
User=$NAME
EnvironmentFile=$CONF
ExecStart=$BIN
Restart=always
RestartSec=2
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=$DATA
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable -q $NAME
  restart() { systemctl restart $NAME; }
  LOGS="journalctl -u $NAME"
else
  cat > /etc/init.d/$NAME <<UNIT
#!/sbin/openrc-run
name="Boatyard Bridge"
supervisor=supervise-daemon
command=$BIN
command_user=$NAME:$NAME
directory=$DATA
output_log=/var/log/$NAME.log
error_log=/var/log/$NAME.log
respawn_delay=2
respawn_max=0

set -a
. $CONF
set +a

depend() {
	need net
	after firewall
}

start_pre() {
	checkpath -f -o $NAME:$NAME -m 0640 /var/log/$NAME.log
}
UNIT
  chmod 0755 /etc/init.d/$NAME
  rc-update -q add $NAME default
  restart() { rc-service -q $NAME restart; }
  LOGS="tail /var/log/$NAME.log"
fi

answers() { # within 15 seconds
  n=0
  until (set -a; . "$CONF"; set +a; "$BIN" health) >/dev/null 2>&1; do
    n=$((n + 1)); [ $n -lt 15 ] || return 1
    sleep 1
  done
}
# put FILE: the binary is replaced in one step, never written over.
put() { install -m 0755 "$1" "$BIN.new" && mv -f "$BIN.new" "$BIN"; }

# What Bridge updated itself to runs instead of $BIN, so it steps aside.
MOVED=""
OLD=""
if [ -x "$BIN" ]; then
  OLD="$(sed -n 's/.*"current": *"\([^"]*\)".*/\1/p' "$DATA/update/state.json" 2>/dev/null || true)"
  [ -n "$OLD" ] || OLD="$("$BIN" version || echo unknown)"
  cp -p "$BIN" "$BIN.prev"
fi
if [ -d "$DATA/update" ]; then
  rm -rf "$DATA/update.old"
  mv "$DATA/update" "$DATA/update.old"
  MOVED=1
fi
echo "▸ Starting Boatyard Bridge $NEW"
mkdir -p "$(dirname "$BIN")"
put "$TMP/bin"
restart || true
if ! answers; then
  echo "✗ It doesn't answer. Its log:" >&2
  if [ "$INIT" = systemd ]; then journalctl -u $NAME -n 10 --no-pager -o cat >&2 || true
  else tail -n 10 /var/log/$NAME.log >&2 || true; fi
  if [ -n "$OLD" ]; then
    put "$BIN.prev"
    if [ -n "$MOVED" ]; then rm -rf "$DATA/update"; mv "$DATA/update.old" "$DATA/update"; fi
    restart || true
    if answers; then die "Put $OLD back, which runs."; fi
    die "Put $OLD back, but it doesn't answer either. See $CONF and: $LOGS"
  fi
  die "Correct $CONF and run this again."
fi
rm -rf "$DATA/update.old"

echo
if [ -n "$OLD" ]; then
  echo "✓ Boatyard Bridge $NEW runs (it was $OLD)."
else
  echo "✓ Boatyard Bridge $NEW runs."
  echo
  echo "  Settings      $CONF (then restart the service $NAME)"
  echo "  Sign in with  $(cat "$DATA/access-token")"
  echo "                kept in $DATA/access-token"
fi
