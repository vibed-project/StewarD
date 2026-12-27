#!/usr/bin/env bash
# helm-lint.sh — lint and render deploy/helm/steward with the kind values,
# with every option on and with a shared Gateway API Gateway, then check the
# Ingress and Gateway API switches. Uses the host helm, else a helm container.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${REPO_ROOT}"
CHART=deploy/helm/steward

if command -v helm >/dev/null; then
	helm() { command helm "$@"; }
else
	helm() { podman run --rm -v "${REPO_ROOT}:/src:Z" -w /src docker.io/alpine/helm:3.19.0 "$@"; }
fi

for values in "${CHART}/examples/kind-values.yaml" "${CHART}"/ci/*-values.yaml; do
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

fail() { echo "helm-lint: $*" >&2; exit 1; }
render() { helm template lint "${CHART}" "$@"; }
has() { grep -qx -- "$1" <<<"$2"; }

# Gateway API off by default: no HTTPRoute or Gateway.
out="$(render -f "${CHART}/examples/kind-values.yaml")"
has "kind: HTTPRoute" "${out}" && fail "gateway off: rendered an HTTPRoute"
has "kind: Gateway" "${out}" && fail "gateway off: rendered a Gateway"
has "kind: Ingress" "${out}" && fail "ingress off: rendered an Ingress"

# On, attached to a shared Gateway: the route, no Gateway of its own.
out="$(render -f "${CHART}/ci/gateway-values.yaml")"
has "kind: HTTPRoute" "${out}" || fail "gateway on: no HTTPRoute"
has "kind: Gateway" "${out}" && fail "gateway on: rendered a Gateway without create"
has "    - name: eg" "${out}" || fail "gateway on: parentRefs not rendered"
has '    - "steward.example.org"' "${out}" || fail "gateway on: hostname is not publicURL's host"
has "kind: Ingress" "${out}" && fail "gateway on: rendered an Ingress"

# The guard: enabled without parentRefs or create fails with a clear message.
if err="$(render -f "${CHART}/ci/gateway-values.yaml" --set gateway.parentRefs=null 2>&1)"; then
	fail "gateway without parentRefs should fail"
fi
grep -q "gateway.enabled needs gateway.parentRefs" <<<"${err}" || fail "gateway guard: unexpected error: ${err}"

# Create: a Gateway of the release's own, with an HTTPS listener, and the
# route attached to it; the Ingress still renders next to it.
out="$(render -f "${CHART}/ci/all-values.yaml")"
has "kind: Gateway" "${out}" || fail "gateway create: no Gateway"
has "  gatewayClassName: example" "${out}" || fail "gateway create: gatewayClassName not set"
has "      protocol: HTTPS" "${out}" || fail "gateway create: no HTTPS listener"
has "      port: 443" "${out}" || fail "gateway create: listener port is not 443"
has "      name: lint-steward" "${out}" || fail "gateway create: route not attached to the Gateway"
has "kind: Ingress" "${out}" || fail "ingress on: no Ingress"
if render -f "${CHART}/ci/all-values.yaml" --set gateway.create.gatewayClassName= >/dev/null 2>&1; then
	fail "gateway create without gatewayClassName should fail"
fi

# Encryption at rest: off by default, else the keys are mounted and named.
out="$(render -f "${CHART}/ci/gateway-values.yaml")"
grep -q "encryption" <<<"${out}" && fail "encryption off: rendered something for it"
out="$(render -f "${CHART}/ci/all-values.yaml")"
has "      key_file: /etc/steward/encryption/2026-12" "${out}" || fail "encryption on: key_file not set"
has "      - /etc/steward/encryption/2025-12" "${out}" || fail "encryption on: additional key not set"
has "            secretName: steward-encryption" "${out}" || fail "encryption on: Secret not mounted"
has '              - key: "2025-12"' "${out}" || fail "encryption on: additional key not mounted"
if render -f "${CHART}/ci/all-values.yaml" --set encryption.existingSecret= >/dev/null 2>&1; then
	fail "additional keys without a Secret should fail"
fi
# SPIFFE: off by default, else the mTLS port, the socket and the Keeper's ID.
out="$(render -f "${CHART}/ci/gateway-values.yaml")"
grep -qi "spiffe" <<<"${out}" && fail "spiffe off: rendered something for it"
out="$(render -f "${CHART}/ci/all-values.yaml")"
has "      trust_domain: example.org" "${out}" || fail "spiffe on: trust_domain not set"
has "      socket: unix:///spiffe-workload-api/spire-agent.sock" "${out}" || fail "spiffe on: socket not set"
has "      listen: :8444" "${out}" || fail "spiffe on: listen not set"
has "      spiffe_id: spiffe://example.org/hived/acme/keeper" "${out}" || fail "spiffe on: Keeper ID not set"
has "            driver: csi.spiffe.io" "${out}" || fail "spiffe on: CSI volume not mounted"
has "    - name: spiffe" "${out}" || fail "spiffe on: no Service port"
has "        - port: spiffe" "${out}" || fail "spiffe on: no NetworkPolicy ingress"
out="$(render -f "${CHART}/ci/all-values.yaml" --set spiffe.csiDriver=)"
has "            path: /run/spire/agent-sockets" "${out}" || fail "spiffe hostPath: not mounted"
if render -f "${CHART}/ci/all-values.yaml" --set spiffe.trustDomain= >/dev/null 2>&1; then
	fail "spiffe without trustDomain should fail"
fi
echo "helm-lint: ok"
