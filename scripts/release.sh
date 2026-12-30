#!/usr/bin/env bash
# Builds a release: the panel, then one Linux binary with the panel inside.
#   scripts/release.sh [version] [arch]   → dist/boatyard-server-linux-<arch>
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${1:-$(date -u +%Y.%m.%d-%H%M)}"
ARCH="${2:-amd64}"
( cd web && npm run build --silent )
mkdir -p dist
OUT="dist/boatyard-server-linux-$ARCH"
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -tags embedpanel \
  -ldflags "-s -w -X main.version=$VERSION" -o "$OUT" ./cmd/boatyard-server
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath \
  -ldflags "-s -w" -o "dist/boatyard-mcp-linux-$ARCH" ./cmd/boatyard-mcp
sha256sum "$OUT" | tee "$OUT.sha256"
echo "Built $OUT ($VERSION)"
