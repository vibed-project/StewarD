# Shared mode

Normative sources:
[ADR-0013](../docs/adr/ADR-0013-shared-mode-tenancy-and-owners.md) (tenancy, owners, roles),
[ADR-0014](../docs/adr/ADR-0014-shared-mode-identity-and-sessions.md) (sessions, agent credentials),
[ADR-0015](../docs/adr/ADR-0015-hived-run-tokens.md) (hiveD run tokens),
[ADR-0016](../docs/adr/ADR-0016-postgres-driver.md) (Postgres),
[ADR-0023](../docs/adr/ADR-0023-several-teams-per-user.md) (several teams per user, M9). Status: M4; several teams per user: M9, being implemented.

## Configuration

`stewardd serve --config steward.yaml`. Unknown keys are an error, and
so is `--addr` together with `--config`, or `--db` in shared mode. A
secret's value is read from the named variable or file and never
logged; a database error does not quote the URL.

```yaml
mode: shared                      # local (default) | shared
listen: ":7474"
public_url: https://steward.example.org   # Host check, OIDC redirect, cookies
tls:                              # optional; omit when an ingress terminates TLS
  cert_file: /etc/steward/tls.crt
  key_file: /etc/steward/tls.key
database:
  url_env: STEWARD_DATABASE_URL   # exactly one of url_env, url_file
  # url_file: /run/secrets/database-url
oidc:
  issuer: https://idp.example.org/realms/acme
  client_id: steward
  client_secret_file: /run/secrets/oidc-client-secret
  groups_claim: groups            # default "groups"
  allowed_groups: [steward-users] # optional; empty means any user of the issuer
  extra_scopes: [groups]          # optional; requested besides openid and profile
roles:
  org_admin: [steward-admins]     # groups whose members are org admins
  teams:                          # team id → groups
    platform:
      members: [team-platform]
      admins: [team-platform-leads]
trusted_issuers:                  # optional (ADR-0015)
  - hive: acme
    spiffe_id: spiffe://example.org/hived/acme/keeper  # optional (ADR-0021)
    keys:
      - kid: k1
        public_key_hex: "…64 hex characters…"
spiffe:                           # optional (ADR-0021); off without it
  trust_domain: example.org
  socket: unix:///run/spire/agent-sockets/spire-agent.sock  # default: $SPIFFE_ENDPOINT_SOCKET
  listen: ":7475"                 # the mTLS listener; must differ from listen
```

- `spiffe` and `trusted_issuers[].spiffe_id` are specified in
  [access.md](access.md#spiffe-option-adr-0021); `spiffe` with `mode: local` is
  an error.

- `encryption` (optional: the master key for encryption at rest) is
  specified in [encryption.md](encryption.md); with `mode: local` it is
  an error.
- Team ids match `profile.ValidID`.
- A group may map to several teams (M9; before, to at most one).
- A team admin is also a member of that team.
- `mode: local` ignores everything else except `listen` (which must be a
  loopback address); `--db` and the admin token work as before.

## Owners

| Owner id | Holds |
|---|---|
| `local` | everything, local mode only |
| `user:<32 hex>` | one user's entries in `user`, `workspace:<id>`, `agent:<id>` scope; keys, grants, requests, proposals, ledger |
| `org` | `org` entries |
| `team:<team id>` | that team's `team` entries |

`user:` + first 32 lower-hex characters of
SHA-256(`iss` + `"\n"` + `sub`), with `iss` exactly as in the ID token.

The store refuses an entry whose scope does not belong to its owner
kind (400 `invalid`). `org` and `team` entries must not be `restricted`.

## User record

| Field | Type | Notes |
|---|---|---|
| owner_id | string | primary key |
| issuer, subject | string | from the ID token |
| name | string | `name` claim, else `preferred_username`, else the subject; at most 128 characters; display only |
| team_ids | array of team ids, sorted | from the last login; empty for none (M9) |
| team_id | string or null | the team when `team_ids` has exactly one, else null. Deprecated since M9 |
| roles | array | `org_admin`, `team_admin:<id>`; from the last login |
| disabled | boolean | set by an org admin |
| created_at, last_login_at | RFC 3339 | |

## Login

1. `GET /v1/auth/login` stores a login state (`state`, `nonce`, PKCE
   verifier, 10 minutes) and redirects to the IdP.
2. `GET /v1/auth/callback` checks `state`, exchanges the code, verifies
   the ID token (signature, `iss`, `aud`, `exp`, `nonce`) and reads the
   groups claim: a list of strings, or one string.
3. Refusals (403, shown on a login error page):

   | Code | When |
   |---|---|
   | `not_allowed` | `allowed_groups` is set and the user is in none of them |
   | `disabled` | the user is disabled |

   A refused login changes nothing that is stored. Until M9, a login
   whose groups mapped to more than one team was refused
   (`ambiguous_team`); since M9 the user is a member of all of them.
4. Otherwise the user record is created or updated (teams, roles, name,
   `last_login_at`), a session is created and the browser is sent to
   `/`.

## Session

- Cookie `steward_session=<43 base64url characters>; HttpOnly; Secure;
  SameSite=Lax; Path=/`. Stored as SHA-256.
- Ends 2 hours after the last request or 12 hours after login, whichever
  comes first, and when the user is disabled.
- `DELETE /v1/session` ends it. Every `/v1` route except
  `/v1/auth/login` and `/v1/auth/callback` needs a session: otherwise
  401 `unauthorized`.

## Permissions

| Route group | member | team admin (of that team) | org admin |
|---|---|---|---|
| `/v1/me` | yes | yes | yes |
| own entries, agents, keys, grants, requests, proposals, approval rules, ledger (the M3 and M7 routes) | yes | yes | yes |
| `GET /v1/org/entries…` | yes | yes | yes |
| writes to `/v1/org/entries…` | no | no | yes |
| `GET /v1/teams/{id}/entries…` | own teams | own teams | any team |
| writes to `/v1/teams/{id}/entries…` | no | that team | no |
| `/v1/users…` | no | no | yes |

- Forbidden: 403 `forbidden`.
- The M3 routes always act on the signed-in user's own owner. No route
  takes an owner id.
- An org admin is not a team admin unless the mapping says so.
- The teams under `/v1/teams/{id}` are those of the role mapping; any
  other id is 404 `not_found`.
- An org admin cannot disable themself (409 `conflict`). Disabling a
  user ends their sessions at once.
- Erasing an account (a user's own, or a disabled user's by an org
  admin) is specified in [export.md](export.md#erase-shared-mode-only).

## Web UI

The UI reads `GET /v1/me` and the `X-Steward-Mode` header to choose
between the admin-token login (local) and "Sign in" through
`/v1/auth/login` (shared). In shared mode it shows:

- My profile: the user's own entries, with the org's and each of their
  teams' entries read-only beside them, under the team's name, and who
  sets those. Entries in a conflict are marked.
- Suggestions, Agents, Who read what: as in local mode, for the user's
  own agents and ledger. Keys are issued here; there are no pending keys.
- Organization: org entries, editable by org admins.
- Team: one of the user's teams, chosen when there are several,
  editable by its admins; org admins choose any team to read.
- Users (org admins): the user list, disable and enable, and erase for
  disabled users (shown as "erased" afterwards).
- Who read what: "Erase my account", with a typed confirmation.



For an agent of user `u`, the candidate entries are the non-deleted
entries of `u`, of `org` and of `team:<id>` for each id in
`u.team_ids`. The grant
filter (access.md) and merge (merge-rules.md) then run unchanged. A
disabled user's agents are `denied`. From each owner only its own scope
kinds are read (user: user, workspace, agent; org: org; team: team), the
same rule the store enforces on writes.

`check_outcome` may name an org or team expectation the agent can see.
`propose_update` may only target the user's own entries: an org or team
entry is reported as not visible, and org or team scope cannot be
proposed. `request_access` stores the request under the key's owner.

## Health

`GET /healthz` (process up) and `GET /readyz` (database reachable)
answer 200 `ok` or 503 `not ready`, with no body that names internals.
They need no session and are exempt from the Host check. Migrations and
OIDC discovery run before the server listens: if either fails,
`stewardd serve` exits with an error, so a serving process has both.
Both modes serve them.

## Housekeeping

Every 10 minutes expired sessions and login states are deleted, and with
encryption configured the pass of [encryption.md](encryption.md) runs.

## Deployment

The image (`Containerfile`, `make image`) is a static `stewardd` on
distroless, running as UID 65532 and needing no writable path; its
default command is `serve --config /etc/steward/config.yaml`.

The Helm chart `deploy/helm/steward` deploys one release per org with
external Postgres and an external issuer:

- It renders the configuration above into a ConfigMap from values
  (`publicURL`, `oidc`, `roles`, `trustedIssuers`). The database URL
  and the OIDC client secret come from existing Secrets
  (`database.existingSecret`, `oidc.existingSecret`), never from values;
  so do the optional master keys (`encryption.existingSecret`).
- `publicURL` must be `https://host[:port]`; rendering fails otherwise.
  An optional Gateway API HTTPRoute (`gateway`, attached to the
  `gateway.parentRefs` Gateways or to a Gateway the chart creates with
  `gateway.create`) and an optional Ingress use its host. Rendering
  fails if `gateway.enabled` has neither parentRefs nor create.
- TLS is terminated by the Gateway or the ingress, or by the pod from a
  `kubernetes.io/tls` Secret (`tls.existingSecret`).
- `extraCA.configMap` adds CA certificates to trust, for an issuer with
  a private CA (`SSL_CERT_DIR`).
- The pod runs non-root with a read-only root filesystem, no
  capabilities, the RuntimeDefault seccomp profile and no service
  account token. Probes use `/healthz` (startup, liveness) and
  `/readyz` (readiness).
- A NetworkPolicy (on by default) admits the HTTP port only and allows
  egress to DNS and the TCP ports in `networkPolicy.egressPorts`
  (default 443 and 5432), optionally limited to `egressTo` peers.

`make helm-lint` (part of `make check`) lints and renders the chart.
`make kind-smoke` installs it in a kind cluster with Postgres and Dex
and signs in, writes an entry, issues a key and resolves over `/mcp`,
then checks from a pod the policy selects that only the allowed ports
are reachable. It installs the last release first and ends with the
upgrade to the new image with encryption at rest.
