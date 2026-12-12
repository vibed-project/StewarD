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
	./scripts/go-in-podman.sh sh -c 'test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; exit 1; }'

check: fmt-check vet test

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

# End-to-end: builds stewardd and drives it with real stdio MCP subprocesses.
.PHONY: test-e2e
test-e2e:
	$(GO) test -tags e2e -count=1 -v ./test/e2e/
