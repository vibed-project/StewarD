#!/usr/bin/env bash
# helm-lint.sh — lint and render deploy/helm/steward with the kind values
# and with every option on. Uses the host helm, else a helm container.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${REPO_ROOT}"
CHART=deploy/helm/steward

if command -v helm >/dev/null; then
	helm() { command helm "$@"; }
else
	helm() { podman run --rm -v "${REPO_ROOT}:/src:Z" -w /src docker.io/alpine/helm:3.19.0 "$@"; }
fi

for values in "${CHART}/examples/kind-values.yaml" "${CHART}/ci/all-values.yaml"; do
	helm lint --strict "${CHART}" -f "${values}"
	helm template lint "${CHART}" -f "${values}" >/dev/null
done

# Required values and the public URL rule must fail the render.
if helm template lint "${CHART}" >/dev/null 2>&1; then
	echo "helm-lint: rendering without publicURL should fail" >&2
	exit 1
fi
if helm template lint "${CHART}" -f "${CHART}/ci/all-values.yaml" --set publicURL=http://steward.example.org >/dev/null 2>&1; then
	echo "helm-lint: an http publicURL should fail" >&2
	exit 1
fi
echo "helm-lint: ok"
