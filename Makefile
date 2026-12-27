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
	rm -rf bin dist

# Release archives (ADR-0018): stewardd for each platform with LICENSE and
# README, packed reproducibly (sorted, fixed owner and mtime from the
# commit), and SHA256SUMS. VERSION comes from the tag.
DIST_VERSION  = $(VERSION:v%=%)
DIST_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
COMMIT_EPOCH  ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
.PHONY: dist
dist:
	rm -rf dist && mkdir -p dist
	set -e; for p in $(DIST_PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; name=stewardd_$(DIST_VERSION)_$${os}_$${arch}; \
		mkdir -p dist/$$name; \
		./scripts/go-in-podman.sh env GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$$name/stewardd ./cmd/stewardd; \
		cp LICENSE README.md dist/$$name/; \
		tar --sort=name --mtime=@$(COMMIT_EPOCH) --owner=0 --group=0 --numeric-owner -C dist -cf - $$name | gzip -n > dist/$$name.tar.gz; \
		rm -rf dist/$$name; \
	done
	cd dist && sha256sum *.tar.gz > SHA256SUMS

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
# clients. Local mode (M1–M3, M7) runs first; shared mode (M4, M5, M7, M8)
# then runs against a throwaway Postgres in podman.
.PHONY: test-e2e test-e2e-local test-e2e-shared
test-e2e: test-e2e-local test-e2e-shared

test-e2e-local:
	$(GO) test -tags e2e -count=1 -v ./test/e2e/

test-e2e-shared:
	STEWARD_TEST_PKGS=./test/e2e/ ./scripts/test-pg.sh -tags e2e -run 'TestM4|TestM5|TestM7Shared|TestM8|TestM9|TestSPIFFE|TestPDPShared' -v

# Container image (podman) and the Helm chart (ADR-0016, deploy/helm/steward).
IMAGE ?= localhost/stewardd:$(VERSION)
.PHONY: image image-release helm-lint kind-smoke
image:
	podman build -f Containerfile -t $(IMAGE) \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) .

# Both release platforms in one manifest list (ADR-0018); the release
# workflow pushes it. Not pushed from here.
image-release:
	-podman manifest rm $(IMAGE) >/dev/null 2>&1
	podman build -f Containerfile --platform linux/amd64,linux/arm64 --manifest $(IMAGE) \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) .

helm-lint:
	./scripts/helm-lint.sh

# Builds the image and runs the chart in a throwaway kind cluster with
# Postgres and Dex; KEEP=1 keeps the cluster.
kind-smoke: image
	IMAGE=$(IMAGE) ./scripts/kind-smoke.sh
