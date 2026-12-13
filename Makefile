GO := ./scripts/go-in-podman.sh go

MODULE     := github.com/vibed-project/StewarD
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --verify -q HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS    := -s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT) \
	-X $(MODULE)/internal/version.BuildDate=$(BUILD_DATE)

# Host OS/arch for `make build`; the container cross-compiles a static binary.
GOOS   ?= $(shell uname -s | tr A-Z a-z)
GOARCH ?= $(shell uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')

.PHONY: build build-linux test test-race vet fmt-check check clean
build:
	./scripts/go-in-podman.sh env GOOS=$(GOOS) GOARCH=$(GOARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o bin/stewardd ./cmd/stewardd

build-linux:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/stewardd-linux ./cmd/stewardd

test:
	$(GO) test ./... -count=1

test-race:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...

fmt-check:
	./scripts/go-in-podman.sh sh -c 'test -z "$$(gofmt -l cmd internal test)" || { gofmt -l cmd internal test; exit 1; }'

check: fmt-check vet test helm-lint

clean:
	rm -rf bin

# Rebuild the embedded UI (needs Node); commit internal/webui/dist afterwards.
.PHONY: web web-check
web:
	cd web && npm ci --no-audit --no-fund && npm run build

web-check:
	cd web && npm run typecheck

# Postgres store driver against a throwaway Postgres in podman (ADR-0016).
.PHONY: test-pg
test-pg:
	./scripts/test-pg.sh -v

# End-to-end: builds stewardd and drives it with real stdio and HTTP MCP
# clients. Local mode (M1–M3) runs first; shared mode (M4) then runs
# against a throwaway Postgres in podman.
.PHONY: test-e2e test-e2e-local test-e2e-shared
test-e2e: test-e2e-local test-e2e-shared

test-e2e-local:
	$(GO) test -tags e2e -count=1 -v ./test/e2e/

test-e2e-shared:
	STEWARD_TEST_PKGS=./test/e2e/ ./scripts/test-pg.sh -tags e2e -run 'TestM4|TestM5' -v

# Container image (podman) and the Helm chart (ADR-0016, deploy/helm/steward).
IMAGE ?= localhost/stewardd:$(VERSION)
.PHONY: image helm-lint kind-smoke
image:
	podman build -f Containerfile -t $(IMAGE) \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) .

helm-lint:
	./scripts/helm-lint.sh

# Builds the image and runs the chart in a throwaway kind cluster with
# Postgres and Dex; KEEP=1 keeps the cluster.
kind-smoke: image
	IMAGE=$(IMAGE) ./scripts/kind-smoke.sh
