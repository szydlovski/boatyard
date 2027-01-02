#!/usr/bin/env bash
# Runs the end-to-end tests against a Docker server of their own, in a
# throwaway container. They need a machine without a Boatyard: on one that
# runs it they skip, so they never touch its proxy or databases.
#
# Usage: [DOCKER=older] [SHARD=2/5] scripts/e2e-docker/run.sh [test name regexp]
#
# DOCKER says which one, since the two find different things:
#   newest  (default) the newest Docker, as root. Here the tests may not
#           skip: a skipped test fails the run.
#   older   Docker 28, which has the older image store, as an ordinary user;
#           what only root can do runs as root afterwards.
# SHARD runs one share of the tests (tests.sh). all.sh runs everything.
#
# Needs Docker and leave to run a privileged container. Pulled images and
# Go's caches stay in volumes named boatyard-e2e-*; everything else is gone
# afterwards. MEMORY caps the container with all it runs (default 2g).
set -euo pipefail
cd "$(dirname "$0")/../.."
KIND="${DOCKER:-newest}"; unset DOCKER
SHARD="${SHARD:-1/1}"
case "$KIND" in
  newest) DIND=29-dind AS=(-u root) ;;
  older) DIND=28-dind AS=(-u tester -e HOME=/home/tester -e GOCACHE=/home/tester/go/build) ;;
  *) echo "DOCKER is $KIND, not newest or older" >&2; exit 1 ;;
esac
GO_VERSION="$(awk '$1 == "go" {print $2}' go.mod)"
IMAGE="boatyard-e2e:$KIND"
NAME="boatyard-e2e-$KIND-$$"
STORE="boatyard-e2e-docker-$KIND-${SHARD%/*}"
LOG="$(mktemp)"
trap 'docker rm -f -v "$NAME" >/dev/null 2>&1 || true; rm -f "$LOG"' EXIT
# One at a time, as runs side by side build the same image. The one it
# replaces would stay for good.
(
  flock 9
  old="$(docker images -q "$IMAGE")"
  docker build -q --pull --build-arg GO_VERSION="$GO_VERSION" --build-arg DIND="$DIND" -t "$IMAGE" scripts/e2e-docker >/dev/null
  [ -z "$old" ] || [ "$old" = "$(docker images -q "$IMAGE")" ] || docker rmi "$old" >/dev/null 2>&1 || true
) 9>"/tmp/boatyard-e2e-$(id -u).lock"
# One run at a time: the tests' own Docker keeps its data in one volume.
if [ -n "$(docker ps -q --filter volume="$STORE")" ]; then
  echo "another end-to-end run is using the $STORE volume" >&2
  exit 1
fi
docker run -d --privileged --name "$NAME" --label boatyard-e2e=1 --memory "${MEMORY:-2g}" --tmpfs /tmp:exec,mode=1777 \
  -v "$STORE":/var/lib/docker \
  -v boatyard-e2e-go:/root/go -e GOCACHE=/root/go/build -v boatyard-e2e-go-user:/home/tester/go \
  -e DOCKER_TLS_CERTDIR= -e SHARD="$SHARD" "$IMAGE" --registry-mirror=https://mirror.gcr.io >/dev/null
for _ in $(seq 60); do docker exec "$NAME" docker info >/dev/null 2>&1 && break; sleep 1; done
# What an interrupted run left behind; images stay.
docker exec "$NAME" sh -c 'docker ps -aq | xargs -r docker rm -f -v; docker volume ls -q | xargs -r docker volume rm -f; docker network prune -f' >/dev/null
git ls-files -z --cached --others --exclude-standard -- go.mod go.sum ':(glob)*.go' CHANGELOG.md cmd internal web/*.go scripts examples |
  tar --null -T - -cf - | docker exec -i "$NAME" sh -c 'mkdir -p /src && tar -C /src -xf - && chown -R tester /src /home/tester/go && git config --system safe.directory "*"'
docker exec "$NAME" docker info --format "$KIND Docker {{.ServerVersion}}, image store {{.Driver}}"
docker exec "${AS[@]}" "$NAME" /src/scripts/e2e-docker/tests.sh "$@" | tee "$LOG"
if [ "$KIND" = older ] && [ "${SHARD%/*}" = 1 ] && [ $# = 0 ]; then
  docker exec -e SHARD=1/1 "$NAME" /src/scripts/e2e-docker/tests.sh '^TestE2ETailscale$' | tee "$LOG"
  grep -q '^--- PASS: TestE2ETailscale' "$LOG"
fi
if [ "$KIND" = newest ] && grep -- '--- SKIP' "$LOG" > "$LOG.skipped"; then
  { echo "These tests did not run:"; cat "$LOG.skipped"; } >&2
  rm -f "$LOG.skipped"
  exit 1
fi
rm -f "$LOG.skipped"
# Images the tests built, and what building them left.
docker exec "$NAME" sh -c 'docker image prune -f; docker builder prune -af' >/dev/null
