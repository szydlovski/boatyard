#!/usr/bin/env bash
# boatyard plan, apply and apps against a real Boatyard: new apps with a shared
# database, an adopted service that must not restart, a change, a failed deploy
# and its retry, a service let go, and a preview key.
#   scripts/e2e-fleet/apps.sh <boatyard-server> <boatyard>
# About 2 minutes. KEEP=1 leaves the server up.
set -euo pipefail
[ $# -eq 2 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 1; }
server="$(realpath "$1")" by="$(realpath "$2")"
cd "$(dirname "$0")"
export FLEET="${FLEET:-boatyard-apps}" FLEET_NODES=1
dir="$(mktemp -d)"
./fleet.sh down
[ -n "${KEEP:-}" ] || trap './fleet.sh down; rm -rf "$dir"' EXIT
./fleet.sh up "$server" nginx:alpine alpine:3 postgres:18-alpine dxflrs/garage:v2.6.0
eval "$(./fleet.sh env)"
export BOATYARD_CONFIG="$dir/config.json"
host="${BOATYARD_SERVER#*://}"
f="$dir/main.json"

step() { echo; echo "== $*"; }
die() { echo "FAIL: $*" >&2; exit 1; }
has() { grep -qF -- "$2" <<< "$1" || { echo "$1" >&2; die "expected: $2"; }; }
not() { ! grep -qF -- "$2" <<< "$1" || { echo "$1" >&2; die "didn't expect: $2"; }; }
# refused CMD…: it must fail; prints what it said
refused() { local out; if out="$("$@" 2>&1)"; then echo "$out" >&2; die "should have failed: $*"; fi; echo "$out"; }
box() { ./fleet.sh exec main docker "$@"; }
started() { box inspect -f '{{.Id}} {{.State.StartedAt}}' "$(box ps -q --filter "name=$1" | head -n 1)"; }
edit() { jq "$1" "$f" > "$f.new" && mv "$f.new" "$f"; }

step "a service made by hand, and one no file will name"
"$by" api POST /api/v1/projects --body '{"name":"acme"}' > /dev/null
for n in old other; do
  "$by" api POST /api/v1/services --body "$(jq -n --arg n "$n" '{project:"acme",environment:"production",name:$n,spec:{kind:"app",image:"nginx:alpine",env:{MODE:"x",API_TOKEN:"hand"}}}')" > /dev/null
  "$by" deploy "acme.production.$n" > /dev/null
done

step "export what runs"
"$by" apps export main old=acme.production.old --panel "$host" -o "$f"
not "$(cat "$f")" hand

step "it takes nothing over without --adopt"
out="$(refused "$by" plan "$f")"; has "$out" adopt
before="$(started acme-production-old)"
"$by" apply "$f" --adopt old --yes
[ "$before" = "$(started acme-production-old)" ] || die "adopting restarted it"
has "$("$by" plan "$f")" "Nothing to change"

step "new apps, with a shared database and a shared bucket"
# shellcheck disable=SC2016 # ${{…}} is Boatyard's
edit '.apps.shop = {project:"acme", inputs:{KEY:{generate:true}, PASTE:"from a person"}, services:{
  db:{database:{engine:"postgres",shared:true},backups:{hour:3}},
  files:{bucket:{shared:true}},
  web:{image:"nginx:alpine",env:{DATABASE_URL:"${{db.url}}",KEY:"${{env.KEY}}",S3:"${{files.endpoint}}"}},
  late:{image:"nginx:alpine",env:{PASTE:"${{env.PASTE}}"}}}}'
out="$("$by" plan "$f")"; echo "$out"
has "$out" "PASTE in acme.production needs a value"
number="$(grep -o 'Preview [0-9]*' <<< "$out" | cut -d' ' -f2)"
out="$("$by" apply "$f" --preview "$number" --yes)"; echo "$out"
has "$out" "Still waiting: acme.production.late"
web="$(box ps -q --filter name=acme-production-web)"
has "$(box exec "$web" env)" postgres
# The shared bucket really answers from inside the app's network.
box exec "$web" sh -c 'curl -s -o /dev/null "$S3"' || die "the bucket doesn't answer"

step "the same preview can't be applied twice, nor an outdated one"
refused "$by" apply "$f" --preview "$number" --yes > /dev/null
number="$("$by" plan "$f" --json | jq .number)"
edit '.apps.shop.services.web.env.MODE = "two"'
has "$(refused "$by" apply "$f" --preview "$number" --yes)" preview

step "the input is filled in: what waited deploys with the next apply"
"$by" vars set acme production PASTE=here > /dev/null
out="$("$by" apply "$f" --yes)"; echo "$out"
has "$out" "acme.production.late"; not "$out" waiting
has "$("$by" plan "$f")" "Nothing to change"

step "a service of the file can't be changed by hand; deploys and others can"
has "$(refused "$by" domains add acme.production.web x.example.com --port 80)" "apps file main"
"$by" domains add acme.production.other y.example.com --port 80 > /dev/null
"$by" deploy acme.production.web > /dev/null

step "a deploy that fails keeps the version before, and is tried again"
edit '.apps.shop.services.web.image = "nginx:no-such-tag-here"'
out="$(refused "$by" apply "$f" --yes)"; echo "$out"
has "$out" "not deployed: acme.production.web"
[ -n "$(box ps -q --filter name=acme-production-web)" ] || die "the version before is gone"
has "$("$by" plan "$f")" "not live yet"
edit '.apps.shop.services.web.image = "nginx:alpine"'
"$by" apply "$f" --yes

step "taken out of the file: keeps running, by hand again"
edit 'del(.apps.old)'
before="$(started acme-production-old)"
out="$("$by" apply "$f" --yes 2>&1)"; echo "$out"; has "$out" "keeps running"
[ "$before" = "$(started acme-production-old)" ] || die "letting go restarted it"
"$by" domains add acme.production.old z.example.com --port 80 > /dev/null
"$by" apps; "$by" apps history

step "a preview key previews this file, and nothing else"
key="$("$by" tokens create-preview CI main acme)"
edit '.apps.shop.services.web.env.MODE = "three"'
out="$(BOATYARD_TOKEN="$key" "$by" plan "$f" --markdown)"; echo "$out"; has "$out" "1 changed"
refused env BOATYARD_TOKEN="$key" "$by" apply "$f" --yes > /dev/null
refused env BOATYARD_TOKEN="$key" "$by" vars acme > /dev/null
refused env BOATYARD_TOKEN="$key" "$by" deploy acme.production.web > /dev/null

step "the server restarts in the middle of an apply"
edit '.apps.shop.services.web.env.MODE = "four"'
"$by" apply "$f" --yes --no-wait
./fleet.sh kill main
for _ in $(seq 60); do "$by" version > /dev/null 2>&1 && "$by" status > /dev/null 2>&1 && break; sleep 1; done
"$by" apply "$f" --yes || "$by" apply "$f" --yes
has "$("$by" plan "$f")" "Nothing to change"
has "$(box exec "$(box ps -q --filter name=acme-production-web)" env)" MODE=four
echo; echo "apps: all passed"
