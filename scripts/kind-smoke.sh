#!/usr/bin/env bash
#
# kind-smoke.sh — install deploy/helm/steward into a throwaway kind cluster
# with Postgres and Dex, then sign in through Dex, write an entry, issue a
# key and resolve over /mcp, all with curl.
#
# Usage: IMAGE=localhost/stewardd:dev scripts/kind-smoke.sh   (make kind-smoke)
#   KEEP=1     keep the cluster afterwards
#   CLUSTER=…  cluster name (default steward-smoke)
#
# Needs kind, kubectl, helm, openssl, curl and podman on the host. The
# local ports 8443 and 5556 must be free: the public URL and Dex's issuer
# name them, so the port-forwards use the same numbers.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
IMAGE="${IMAGE:?set IMAGE, e.g. localhost/stewardd:dev (make kind-smoke builds it)}"
CLUSTER="${CLUSTER:-steward-smoke}"
NS=steward
DEX_IMAGE=ghcr.io/dexidp/dex:v2.45.0
PG_IMAGE=docker.io/library/postgres:17-alpine
WORK="$(mktemp -d)"
PIDS=()

log() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

cleanup() {
	for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
	if [[ "${KEEP:-}" != 1 ]]; then
		kind delete cluster --name "${CLUSTER}" >/dev/null 2>&1 || true
	else
		echo "kept cluster ${CLUSTER} (kubectl --context kind-${CLUSTER} -n ${NS} …)"
	fi
	rm -rf "${WORK}"
}
trap cleanup EXIT

K() { kubectl --context "kind-${CLUSTER}" -n "${NS}" "$@"; }

log "cluster ${CLUSTER}"
kind get clusters 2>/dev/null | grep -qx "${CLUSTER}" || kind create cluster --name "${CLUSTER}" --wait 120s
# A clean namespace each run: certificates and secrets are new every time.
kubectl --context "kind-${CLUSTER}" delete namespace "${NS}" --ignore-not-found --wait --timeout 120s >/dev/null
kubectl --context "kind-${CLUSTER}" create namespace "${NS}" >/dev/null

log "images"
for img in "${IMAGE}" "${DEX_IMAGE}" "${PG_IMAGE}"; do
	podman image exists "${img}" || podman pull -q "${img}" >/dev/null
	archive="${WORK}/$(echo "${img}" | tr '/:' '__').tar"
	podman save -q -o "${archive}" "${img}"
	kind load image-archive "${archive}" --name "${CLUSTER}"
done

log "certificates"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
	-subj "/CN=steward smoke CA" -keyout "${WORK}/ca.key" -out "${WORK}/ca.crt" 2>/dev/null
openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
	-subj "/CN=steward smoke" -keyout "${WORK}/tls.key" -out "${WORK}/tls.csr" 2>/dev/null
printf 'subjectAltName=DNS:dex.%s.svc,DNS:steward.local\nextendedKeyUsage=serverAuth\n' "${NS}" >"${WORK}/ext"
openssl x509 -req -in "${WORK}/tls.csr" -CA "${WORK}/ca.crt" -CAkey "${WORK}/ca.key" -CAcreateserial \
	-days 1 -extfile "${WORK}/ext" -out "${WORK}/tls.crt" 2>/dev/null

OIDC_SECRET="$(openssl rand -hex 24)"
PG_PASSWORD="$(openssl rand -hex 16)"
apply_secret() { K create "$@" --dry-run=client -o yaml | K apply -f - >/dev/null; }
apply_secret secret tls steward-tls --cert "${WORK}/tls.crt" --key "${WORK}/tls.key"
apply_secret secret tls dex-tls --cert "${WORK}/tls.crt" --key "${WORK}/tls.key"
apply_secret configmap smoke-ca --from-file=ca.crt="${WORK}/ca.crt"
apply_secret secret generic steward-oidc --from-literal=client-secret="${OIDC_SECRET}"
apply_secret secret generic steward-db \
	--from-literal=url="postgres://steward:${PG_PASSWORD}@postgres.${NS}.svc:5432/steward?sslmode=disable"
apply_secret secret generic postgres --from-literal=password="${PG_PASSWORD}"

log "postgres and dex"
# A throwaway user: the bcrypt hash is of the password "smoke-password".
K apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ConfigMap
metadata: {name: dex}
data:
  config.yaml: |
    issuer: https://dex.${NS}.svc:5556/dex
    storage: {type: memory}
    web:
      https: 0.0.0.0:5556
      tlsCert: /etc/dex/tls/tls.crt
      tlsKey: /etc/dex/tls/tls.key
    oauth2: {skipApprovalScreen: true}
    staticClients:
      - id: steward
        name: StewarD
        secret: ${OIDC_SECRET}
        redirectURIs: [https://steward.local:8443/v1/auth/callback]
    enablePasswordDB: true
    staticPasswords:
      - email: ada@example.org
        username: ada
        userID: 6a3d8a0e-4d0c-4a43-9a5e-0f7b3c1f2b11
        hash: "\$2a\$10\$1/HbaiEVc684AY4g5vouU.zmuhgEdlNC7wVK/wDWR.HE/CW1ePCrS"
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: dex}
spec:
  selector: {matchLabels: {app: dex}}
  template:
    metadata: {labels: {app: dex}}
    spec:
      containers:
        - name: dex
          image: ${DEX_IMAGE}
          imagePullPolicy: Never
          args: [dex, serve, /etc/dex/config/config.yaml]
          ports: [{name: https, containerPort: 5556}]
          readinessProbe:
            httpGet: {path: /dex/healthz, port: https, scheme: HTTPS}
          volumeMounts:
            - {name: config, mountPath: /etc/dex/config}
            - {name: tls, mountPath: /etc/dex/tls}
      volumes:
        - {name: config, configMap: {name: dex}}
        - {name: tls, secret: {secretName: dex-tls}}
---
apiVersion: v1
kind: Service
metadata: {name: dex}
spec:
  selector: {app: dex}
  ports: [{name: https, port: 5556, targetPort: https}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: postgres}
spec:
  selector: {matchLabels: {app: postgres}}
  template:
    metadata: {labels: {app: postgres}}
    spec:
      containers:
        - name: postgres
          image: ${PG_IMAGE}
          imagePullPolicy: Never
          env:
            - {name: POSTGRES_USER, value: steward}
            - {name: POSTGRES_DB, value: steward}
            - name: POSTGRES_PASSWORD
              valueFrom: {secretKeyRef: {name: postgres, key: password}}
          ports: [{name: pg, containerPort: 5432}]
          readinessProbe:
            exec: {command: [pg_isready, -U, steward]}
---
apiVersion: v1
kind: Service
metadata: {name: postgres}
spec:
  selector: {app: postgres}
  ports: [{name: pg, port: 5432, targetPort: pg}]
EOF
K rollout status deploy/dex --timeout 120s
K rollout status deploy/postgres --timeout 120s

log "helm install"
repo="${IMAGE%:*}"
tag="${IMAGE##*:}"
helm --kube-context "kind-${CLUSTER}" upgrade --install steward "${REPO_ROOT}/deploy/helm/steward" -n "${NS}" \
	-f "${REPO_ROOT}/deploy/helm/steward/examples/kind-values.yaml" \
	--set image.repository="${repo}" --set image.tag="${tag}" --wait --timeout 180s ||
	{ K logs deploy/steward --tail 50 || true; fail "helm install"; }

log "port-forwards"
# kubectl itself in the background (not the K function), so $! is its pid.
kubectl --context "kind-${CLUSTER}" -n "${NS}" port-forward svc/steward 8443:8443 >"${WORK}/pf-steward.log" 2>&1 &
PIDS+=($!)
kubectl --context "kind-${CLUSTER}" -n "${NS}" port-forward svc/dex 5556:5556 >"${WORK}/pf-dex.log" 2>&1 &
PIDS+=($!)

JAR="${WORK}/cookies"
c() {
	curl -sS --cacert "${WORK}/ca.crt" -c "${JAR}" -b "${JAR}" \
		--resolve steward.local:8443:127.0.0.1 --resolve "dex.${NS}.svc:5556:127.0.0.1" "$@"
}
S=https://steward.local:8443
for _ in $(seq 1 30); do
	c -o /dev/null "${S}/healthz" 2>/dev/null && c -o /dev/null "https://dex.${NS}.svc:5556/dex/healthz" 2>/dev/null && break
	sleep 1
done

expect() { # name want got
	[[ "$3" == "$2" ]] || fail "$1: got ${3}, want ${2}"
	echo "ok  $1"
}

log "checks"
expect "healthz" 200 "$(c -o /dev/null -w '%{http_code}' "${S}/healthz")"
expect "readyz (database)" 200 "$(c -o /dev/null -w '%{http_code}' "${S}/readyz")"
expect "/v1/me without a session" 401 "$(c -o /dev/null -w '%{http_code}' "${S}/v1/me")"
expect "mode header" shared "$(c -o /dev/null -D - "${S}/v1/me" | tr -d '\r' | awk -F': ' 'tolower($1)=="x-steward-mode"{print $2}')"
expect "another host" 403 "$(c -o /dev/null -w '%{http_code}' -H 'Host: other.example' "${S}/v1/me")"

# Sign in: StewarD → Dex's password form → POST → callback → session cookie.
form="$(c -L -o /dev/null -w '%{url_effective}' "${S}/v1/auth/login")"
[[ "${form}" == "https://dex.${NS}.svc:5556/dex/auth/local/login"* ]] || fail "login did not reach Dex's form: ${form}"
echo "ok  login redirects to Dex"
landed="$(c -L -o /dev/null -w '%{url_effective} %{http_code}' \
	--data-urlencode login=ada@example.org --data-urlencode password=smoke-password "${form}")"
expect "sign-in lands on the UI" "${S}/ 200" "${landed}"
me="$(c "${S}/v1/me")"
[[ "${me}" == *'"name":"ada"'* ]] || fail "/v1/me after sign-in: ${me}"
echo "ok  signed in as ada"

json() { c -H 'Content-Type: application/json' "$@"; }
expect "create an entry" 201 "$(json -o /dev/null -w '%{http_code}' -X POST "${S}/v1/entries" \
	-d '{"scope":"user","category":"style","key":"tone","value":{"text":"Smoke test: answer tersely."}}')"
key="$(json -X POST "${S}/v1/agents" -d '{"agent_id":"smoke"}' | sed -n 's/.*"key":"\([^"]*\)".*/\1/p')"
[[ -n "${key}" ]] || fail "no key issued"
echo "ok  key issued"

# MCP over streamable HTTP with the key.
mcp() { # body [session]
	c -D "${WORK}/mcp-headers" -H "Authorization: Bearer ${key}" -H 'Content-Type: application/json' \
		-H 'Accept: application/json, text/event-stream' ${2:+-H "Mcp-Session-Id: $2"} \
		${3:+-H "Mcp-Protocol-Version: $3"} -X POST "${S}/mcp" -d "$1"
}
init="$(mcp '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"kind-smoke","version":"0"}}}')"
sid="$(tr -d '\r' <"${WORK}/mcp-headers" | awk -F': ' 'tolower($1)=="mcp-session-id"{print $2}')"
pv="$(sed -n 's/.*"protocolVersion":"\([^"]*\)".*/\1/p' <<<"${init}")"
[[ -n "${sid}" && -n "${pv}" ]] || fail "MCP initialize: ${init}"
mcp '{"jsonrpc":"2.0","method":"notifications/initialized"}' "${sid}" "${pv}" >/dev/null
out="$(mcp '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"resolve","arguments":{"purpose":"kind smoke"}}}' "${sid}" "${pv}")"
[[ "${out}" == *"Smoke test: answer tersely."* ]] || fail "resolve over /mcp: ${out}"
echo "ok  resolve over /mcp delivers the entry"
events="$(c "${S}/v1/ledger")"
[[ "${events}" == *'"purpose":"kind smoke"'* ]] || fail "ledger: ${events}"
echo "ok  the read is in ada's ledger"

log "network policy"
# A probe pod with stewardd's labels, so the chart's NetworkPolicy selects
# it. It never becomes ready, so the Service sends it nothing. It waits
# first: the policy engine starts filtering a new pod about a second
# after it starts, and connections opened before are not filtered.
K apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: netpol-probe
  labels: {app.kubernetes.io/name: steward, app.kubernetes.io/instance: steward}
spec:
  restartPolicy: Never
  containers:
    - name: probe
      image: ${PG_IMAGE}
      imagePullPolicy: Never
      readinessProbe:
        exec: {command: ["false"]}
      command:
        - sh
        - -c
        - |
          sleep 5
          try() { if nc -z -w 3 "\$1" "\$2"; then echo "\$3 open"; else echo "\$3 closed"; fi; }
          try postgres.${NS}.svc 5432 postgres
          try dex.${NS}.svc 5556 dex
          try kubernetes.default.svc 443 kube-api
EOF
K wait --for=jsonpath='{.status.phase}'=Succeeded pod/netpol-probe --timeout 90s >/dev/null ||
	{ K logs netpol-probe || true; fail "network policy probe did not finish"; }
probe="$(K logs netpol-probe)"
for want in "postgres open" "dex open" "kube-api closed"; do
	grep -qx "${want}" <<<"${probe}" || fail "network policy: want '${want}', got: ${probe//$'\n'/; }"
	echo "ok  ${want}"
done
K delete pod netpol-probe --wait=false >/dev/null

log "kind smoke passed"
