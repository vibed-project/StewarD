---
sidebar_position: 8
title: Deploying shared mode
---

# Deploying shared mode

How to run a [shared StewarD](shared-mode.md) on Kubernetes with the
Helm chart. One release serves one organization. You provide Postgres
and an OIDC provider; the chart deploys StewarD only.

## The image

There is no published image yet. Build it from the repository with
podman:

```sh
make image   # tags localhost/stewardd:<version>, the git version
podman push localhost/stewardd:<version> registry.example.org/stewardd:<version>
```

The image
([`Containerfile`](https://github.com/vibed-project/StewarD/blob/main/Containerfile))
holds a static `stewardd` on distroless, runs as UID 65532, and needs no
writable path. The web UI is built in.

## Before you install

1. **Postgres.** A database and a user that may create tables in it.
   StewarD applies its migrations at startup.
2. **OIDC client.** Register a confidential client with the redirect
   URI `<publicURL>/v1/auth/callback`. StewarD reads the user's groups
   from the ID token (claim `groups` by default). If the provider sends
   them only for a `groups` scope, as Dex and Okta do, set
   `oidc.extraScopes: [groups]`.
3. **Secrets.** Create them in the release's namespace; the chart only
   references them:

   ```sh
   kubectl create secret generic steward-db \
     --from-literal=url='postgres://steward:…@postgres.example.org:5432/steward?sslmode=require'
   kubectl create secret generic steward-oidc --from-literal=client-secret='…'
   ```

## Install

A minimal `values.yaml`:

```yaml
image:
  repository: registry.example.org/stewardd
  tag: "<version>"
publicURL: https://steward.example.org
database:
  existingSecret: steward-db        # key "url"
oidc:
  issuer: https://idp.example.org/realms/acme
  clientID: steward
  existingSecret: steward-oidc      # key "client-secret"
  allowedGroups: [steward-users]
roles:
  orgAdmin: [steward-admins]
  teams:
    platform:
      members: [team-platform]
      admins: [team-platform-leads]
ingress:
  enabled: true
  className: nginx
  tlsSecret: steward-tls
```

```sh
helm install steward deploy/helm/steward -n steward -f values.yaml
```

The chart turns these values into the configuration file described in
[Shared mode](shared-mode.md#configuration). Rendering fails if a
required value is missing or `publicURL` is not `https://host[:port]`.
All values, with comments:
[`values.yaml`](https://github.com/vibed-project/StewarD/blob/main/deploy/helm/steward/values.yaml).

| Value | What it does |
|---|---|
| `publicURL` | The URL people and agents use. Requests for another host are refused, and the ingress uses its host. |
| `database.existingSecret`, `database.key` | Secret and key holding the Postgres URL. |
| `oidc.*` | Issuer, client id, the client secret's Secret, groups claim, allowed groups, extra scopes. |
| `roles.orgAdmin`, `roles.teams` | Groups that make org admins and team members or admins. |
| `trustedIssuers` | hiveD Keepers whose run tokens are accepted: `hive` and `keys` (`kid`, `publicKeyHex`). |
| `ingress.*` | An Ingress for `publicURL`'s host, with an optional TLS Secret. |
| `tls.existingSecret` | Let the pod serve TLS itself from a `kubernetes.io/tls` Secret, instead of an ingress. |
| `extraCA.configMap` | A ConfigMap of CA certificates to trust, for an OIDC provider with a private CA. |
| `networkPolicy.*` | See below. |
| `replicaCount`, `resources`, `nodeSelector`, … | As usual. Sessions live in Postgres, so several replicas work. |

## What the chart sets up

- A Deployment whose pod runs as non-root with a read-only root file
  system, no capabilities, the RuntimeDefault seccomp profile and no
  service account token.
- Probes: `/healthz` for startup and liveness, `/readyz` (database
  reachable) for readiness. StewarD exits at startup if migrations or
  OIDC discovery fail, so a ready pod has both.
- A Service, and the Ingress if enabled.
- A NetworkPolicy (on by default): only the HTTP port is reachable, and
  outbound traffic is limited to DNS and the TCP ports in
  `networkPolicy.egressPorts` (443 and 5432 by default). Narrow it with
  `networkPolicy.ingressFrom` (for example your ingress controller's
  namespace) and `networkPolicy.egressTo`. Your network plugin must
  enforce NetworkPolicies. Many plugins, kind's among them, start
  filtering a new pod's traffic only about a second after it starts,
  and connections opened before are not filtered afterwards; stewardd
  opens its database and issuer connections at startup and keeps them.

A changed configuration rolls the pods.

## Upgrades

Install the new image tag with `helm upgrade`. Migrations run when the
new pods start; they are forward only, so take a database backup first.

## Trying it on kind

`make kind-smoke` builds the image and installs the chart in a
throwaway [kind](https://kind.sigs.k8s.io/) cluster, next to Postgres
and Dex. It signs in through Dex, writes an entry, issues a key and
resolves over `/mcp`, all with `curl`. It then checks the NetworkPolicy
from a probe pod: Postgres and Dex reachable, the Kubernetes API not. `KEEP=1 make kind-smoke` keeps
the cluster afterwards. Its values are a working example:
[`examples/kind-values.yaml`](https://github.com/vibed-project/StewarD/blob/main/deploy/helm/steward/examples/kind-values.yaml).
