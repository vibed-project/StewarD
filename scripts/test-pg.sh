#!/usr/bin/env bash
#
# test-pg.sh — run the Postgres store driver tests (ADR-0016) against a
# throwaway Postgres in podman. The server and its network are removed
# afterwards. Extra arguments go to `go test`; STEWARD_TEST_PKGS names the
# packages (default: the Postgres driver, proposals and cmd/stewardd).
#
# Usage: scripts/test-pg.sh [-run TestConformance]
#        STEWARD_TEST_PKGS=./test/e2e/ scripts/test-pg.sh -tags e2e -run TestM4
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PG_IMAGE="${STEWARD_PG_IMAGE:-docker.io/library/postgres:17-alpine}"
NAME="steward-test-pg-$$"
NETWORK="${NAME}"

cleanup() {
	podman rm -f "${NAME}" >/dev/null 2>&1 || true
	podman network rm -f "${NETWORK}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

podman network create "${NETWORK}" >/dev/null
podman run -d --rm --name "${NAME}" --network "${NETWORK}" \
	-e POSTGRES_USER=steward -e POSTGRES_PASSWORD=steward -e POSTGRES_DB=steward \
	"${PG_IMAGE}" >/dev/null

for _ in $(seq 1 60); do
	if podman exec "${NAME}" pg_isready -U steward -d steward -h 127.0.0.1 >/dev/null 2>&1; then
		break
	fi
	sleep 0.5
done
podman exec "${NAME}" pg_isready -U steward -d steward -h 127.0.0.1 >/dev/null

STEWARD_PODMAN_NETWORK="${NETWORK}" "${REPO_ROOT}/scripts/go-in-podman.sh" \
	env "STEWARD_TEST_DATABASE_URL=postgres://steward:steward@${NAME}:5432/steward?sslmode=disable" \
	go test -count=1 "$@" ${STEWARD_TEST_PKGS:-./internal/store/postgres/... ./internal/proposals/ ./cmd/stewardd/}
