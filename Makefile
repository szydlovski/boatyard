# Everyday commands. CI (.github/workflows/tests.yml) runs the same checks.
GO    ?= go
TOOLS := $(shell $(GO) env GOPATH)/bin

.PHONY: all build panel test race e2e cover fmt lint vuln tools acme try

all: lint test build

build:
	$(GO) build -o boatyard-server ./cmd/boatyard-server
	$(GO) build -o boatyard ./cmd/boatyard

# A server build to try on a real server before releasing it:
#   make try && boatyard --server <url> update --file dist/boatyard-server-linux-amd64
# Then release, and `boatyard update <version>` puts the released build back.
TRY_VERSION ?= $(shell git describe --tags --abbrev=0 --match 'v[0-9]*' | sed 's/^v//')-try.$(shell git rev-parse --short HEAD)
try: panel
	CGO_ENABLED=0 GOOS=linux GOARCH=$(or $(ARCH),amd64) $(GO) build -trimpath -tags embedpanel \
		-ldflags "-s -w -X main.version=$(TRY_VERSION) -X boatyard/internal/mcp.Version=$(TRY_VERSION)" \
		-o dist/boatyard-server-linux-$(or $(ARCH),amd64) ./cmd/boatyard-server

# The panel, embedded with -tags embedpanel (see release.yml).
panel:
	cd web && pnpm install --frozen-lockfile && pnpm run build

# Boatyard Bridge with its panel, for this machine or ARCH, in dist/.
.PHONY: bridge e2e-bridge
bridge:
	cd web && pnpm install --frozen-lockfile && pnpm run build:bridge
	CGO_ENABLED=0 GOOS=linux GOARCH=$(or $(ARCH),amd64) $(GO) build -trimpath -tags embedbridge \
		-ldflags "-s -w" -o dist/boatyard-bridge-linux-$(or $(ARCH),amd64) ./cmd/boatyard-bridge

# Installs it on clean systems, then has two real Boatyard servers in
# containers join it. About 7 minutes.
e2e-bridge: bridge panel
	CGO_ENABLED=0 $(GO) build -tags embedpanel -o dist/boatyard-server-fleet ./cmd/boatyard-server
	CGO_ENABLED=0 $(GO) build -o dist/boatyard-fleet ./cmd/boatyard
	for v in 0.0.1 99.0.0; do CGO_ENABLED=0 $(GO) build -trimpath -tags embedbridge -ldflags "-s -w -X main.version=$$v" -o dist/boatyard-bridge-$$v ./cmd/boatyard-bridge || exit 1; done
	scripts/e2e-bridge/install.sh dist/boatyard-bridge-0.0.1 dist/boatyard-bridge-99.0.0
	scripts/e2e-bridge/run.sh dist/boatyard-server-fleet dist/boatyard-fleet dist/boatyard-bridge-linux-amd64

test:
	$(GO) test ./...
	cd web && pnpm install --frozen-lockfile && pnpm test

race:
	$(GO) test -race ./...

# Against a real Docker: restore drills, the proxy's private admin socket,
# edge-network isolation, and the CLI and MCP. SHARD=2/5 runs one share.
# On a machine that runs Boatyard, or to run every one of them:
# scripts/e2e-docker/run.sh
e2e:
	scripts/e2e-docker/tests.sh

cover:
	$(GO) test -coverprofile=cover.out ./...
	$(GO) tool cover -func=cover.out | tail -1

fmt:
	gofmt -w cmd internal scripts

lint:
	@test -z "$$(gofmt -l cmd internal scripts)" || (gofmt -l cmd internal scripts; echo "run make fmt"; exit 1)
	$(GO) vet ./...
	$(TOOLS)/staticcheck ./...

vuln:
	$(TOOLS)/govulncheck ./...

tools:
	$(GO) install honnef.co/go/tools/cmd/staticcheck@latest
	$(GO) install golang.org/x/vuln/cmd/govulncheck@latest

# The wildcard certificate flow against Pebble, Let's Encrypt's test server.
acme:
	rm -rf /tmp/pebble && git clone -q --depth 1 https://github.com/letsencrypt/pebble /tmp/pebble
	cd /tmp/pebble && $(GO) build -o pebble ./cmd/pebble
	PEBBLE=/tmp/pebble/pebble PEBBLE_DIR=/tmp/pebble $(GO) test -count=1 -run TestObtainWithPebble -v ./internal/wildcard/

# Two real servers in containers on this machine: a cut link, killed daemons,
# the update from the last release (OLD, downloaded with gh), and moves with
# data. About 12 minutes.
OLD ?= 2.8.0
.PHONY: e2e-fleet
e2e-fleet: panel
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -tags embedpanel -ldflags "-X main.version=99.0.0" -o dist/boatyard-server-fleet ./cmd/boatyard-server
	CGO_ENABLED=0 $(GO) build -o dist/boatyard-fleet ./cmd/boatyard
	scripts/e2e-fleet/run.sh dist/boatyard-server-fleet dist/boatyard-fleet
	scripts/e2e-fleet/update.py dist/boatyard-server-fleet dist/boatyard-fleet --from $(OLD)
	scripts/e2e-fleet/move.sh dist/boatyard-server-fleet dist/boatyard-fleet
	scripts/e2e-fleet/apps.sh dist/boatyard-server-fleet dist/boatyard-fleet

# The panel in a real browser against a real Boatyard (web/e2e).
.PHONY: e2e-panel
e2e-panel: panel
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -tags embedpanel -ldflags "-X main.version=99.0.0" -o dist/boatyard-server-fleet ./cmd/boatyard-server
	web/e2e/run.sh dist/boatyard-server-fleet
