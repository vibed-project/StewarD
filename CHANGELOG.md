# Changelog

Versions follow ADR-0018: while the major version is 0, the export
format, the ledger hash rule, the MCP tools and earlier databases stay
compatible; the REST API, `steward.yaml`, Helm values, CLI text and the
web UI may change in a minor version.

## Unreleased

Nothing yet.

## 0.3.0 — 2026-12-27

Shared mode can now store profiles encrypted, and a user can be in
several teams. Two options, both off by default, connect StewarD to the
rest of a platform: a SPIFFE mTLS listener for hiveD Keepers and a
central policy decision point. hiveD Run tokens must now be minted for
StewarD.

Install: `stewardd` for Linux and macOS (amd64, arm64) below, or the
image `ghcr.io/vibed-project/stewardd:0.3.0`. See docs/install.md.

Upgrading from 0.2.0: hiveD first. StewarD 0.3.0 accepts a hiveD Run
token only if its `aud` is the single string `steward`, and hiveD's
Keeper sends it from hiveD v0.5.0. Upgrade the Keeper to v0.5.0 before
or together with StewarD; an older Keeper's Runs get nothing. A token
with `onBehalfOf` must also carry `onBehalfOfIss`. Then back up and
replace the binary or image. The database migrates when 0.3.0 opens it
(SQLite schema 10, Postgres 12), and 0.2.0 refuses it afterwards.
`/v1/me` and the users list gain `team_ids`; `team_id` is deprecated
and is null for a user in several teams. A sign-in that was refused
with `ambiguous_team` now succeeds, as a member of all its teams.
Agents, grants, keys, ledgers and exports keep working. Encryption,
SPIFFE and the PDP stay off until you configure them.

Not yet: several organizations per deployment, several users per hiveD
agent (a binding is still one user's, and a Run on behalf of someone
else gets nothing), the HCP mapping.

### hiveD Run tokens

- **Breaking: hiveD run tokens need `aud: steward`.** StewarD now
  refuses a run token unless its `aud` claim is the single string
  `steward`, as hiveD's token contract requires. Tokens without `aud`
  (from Keepers before the claim), with a list, or minted for another
  service (`hived`, `vibed`, `mindd`, `routed`, `tool:<colony>/<tool>`)
  are unknown credentials. hiveD sends `aud` from v0.5.0: upgrade
  the Keeper before or together with StewarD.
  `onBehalfOf` now needs `onBehalfOfIss`, and both must match the bound
  user's OIDC subject and issuer; one without the other is refused.

### M8: encryption at rest

- **Encryption at rest in shared mode (M8, ADR-0020).** With
  `encryption.key_file` (Helm: `encryption.existingSecret`), entry
  values and schemas, suggestion drafts and reasons, and access request
  reasons are stored encrypted, with one data key per owner wrapped by
  the master key. The first start with a key encrypts what is already
  stored; the master key can be changed. Off by default, with a warning
  at start. Migration: Postgres 0010. New guide: *Encrypt profiles at
  rest*.

### Options: SPIFFE and a policy decision point

- **SPIFFE workload identity, optional (#26, ADR-0021).** With a
  `spiffe` block (Helm: `spiffe.enabled`), `serve` gets an X.509-SVID
  from the SPIFFE Workload API and opens a second listener that serves
  `/mcp` over mTLS to hiveD Keepers named by `trusted_issuers[].spiffe_id`
  (Helm: `spiffeID`). A hive with a SPIFFE ID is then accepted only
  there, still with its run token. Off by default; nothing changes
  without it.
- **Option: a central policy decision point (#27, ADR-0022).** With
  `pdp.url`, a read asks your PDP through the OpenID AuthZEN API, once
  per category and scope, before an agent receives entries. It can
  withhold what the grant allows, never add anything; a withheld
  boundary or no answer within `pdp.timeout` delivers nothing. The view
  and the ledger gain an optional `withheld` field (absent without a
  PDP, so earlier hashes are unchanged), and **Who read what** shows it.
  Off by default: without `pdp`, StewarD makes no authorization call.
  Migrations: SQLite 0009, Postgres 0011. New guide: *Ask a central
  policy decision point*.

### M9: several teams per user

- **Several teams per user (M9, ADR-0023).** A sign-in whose groups map
  to more than one team now succeeds, where it was refused with
  `ambiguous_team`, and a group may map to several teams. Agents get the
  entries of all the user's teams. If two teams set the same key and the
  user has none, both are delivered, each with `team_id` and with the
  other in a new `conflict` field. `/v1/me` and the users list gain
  `team_ids`; `team_id` is null for a user in several teams and is
  deprecated. Migrations: SQLite 0010, Postgres 0012. In the web UI,
  team entries name their team, entries in a conflict are marked, and
  **Settle with my own entry** starts the entry that resolves it.

### Errors

- **Internal failures are logged and not shown to agents.** An MCP tool
  that fails for a reason that is not about the request now returns a
  general error instead of StewarD's own error text, and the REST API
  logs what is behind a 500. `serve` in shared mode now says when the
  database was upgraded by a newer `stewardd`.

## 0.2.0 — 2026-12-15

Approval rules: you can let one agent keep its own small preferences up
to date without asking you each time, and undo anything it saved that
way. Without a rule, nothing changes: every suggestion waits for you.
This is also the first release whose tag and checksums are signed.

Install: `stewardd` for Linux and macOS (amd64, arm64) below, or the
image `ghcr.io/vibed-project/stewardd:0.2.0`. See docs/install.md.

Upgrading from 0.1.0: back up first, then replace the binary or image.
The database migrates when 0.2.0 opens it (SQLite schema 8, Postgres 9),
and 0.1.0 refuses it afterwards. Agents, grants, keys, ledgers and
exports keep working; no configuration changes.

Not yet: several users per hiveD agent (waits for hiveD's `onBehalfOf`
claim), the HCP mapping, encryption at rest.

### M7: approval rules

ADR-0019, spec/proposals.md, docs/guides/approval-rules.md.

- **One rule per agent.** A rule says which of an agent's suggestions
  are approved without asking: creating and/or updating entries; style,
  preference, context or expectation; in the agent's own scope (the
  default), any workspace or, after a warning, your whole profile. It
  has a daily cap (10 by default, 50 at most) and an optional expiry.
  Boundaries, deletes and restricted entries always wait for you.
- **Applied when the agent suggests.** A covered suggestion is approved
  in the same transaction, and `propose_update` returns
  `status: "approved"` with the new fields `entry_id` and `version`.
  Beyond the cap, or when the write fails (for example a duplicate
  key), the suggestion waits for you as before.
- **Undo.** Undoing a change restores the previous content as a new
  version of your own; undoing a new entry deletes it. Undone approvals
  still count toward the cap. An entry that changed since is left alone.
- **Web UI.** Agents shows and edits each agent's rule. Suggestions
  lists what rules approved in the last 7 days, with Undo, and entries
  a rule wrote say so.
- **CLI.** `stewardd rules list|add|revoke`; `add` needs you at a
  terminal.
- **REST.** `GET/POST /v1/rules`, `DELETE /v1/rules/{id}` and
  `POST /v1/proposals/{id}/undo`. Proposals gain `decided_by` (`user`
  or `rule:<id>`) and the status `undone`.
- **Revoking an agent** also revokes its rule. In shared mode, erasing
  an account deletes its rules.
- **Migrations.** SQLite 0008 (rebuilds `proposals`), Postgres 0009.

### Signed releases

- A release tag must be signed by a key in
  `.github/release-signers.asc`, and the release workflow signs
  `SHA256SUMS` and the SBOM with cosign keyless, next to the image it
  already signed. docs/install.md shows how to verify them.

## 0.1.0 — 2026-12-13

The first release. StewarD keeps one profile per user (how agents
should work for you, what you expect, what they must never do), gives
it only to agents you approved, and records every read in a hash-chained
ledger you can verify. It runs on your machine (local mode, SQLite) or
as a shared service for an organization (Postgres, OIDC sign-in, Helm
chart), and your data goes with you: export, import, forget, erase.

Install: `stewardd` for Linux and macOS (amd64, arm64) below, or the
image `ghcr.io/vibed-project/stewardd:0.1.0`. See docs/install.md.

Not yet: several users per hiveD agent (waits for hiveD's `onBehalfOf`
claim), automatic approval rules, the HCP mapping, encryption at rest.

### M6: CI and a first release

Releases and what they keep: ADR-0018, docs/operations/data.md.

- **CI.** GitHub Actions runs `make check`, the web UI build (and that
  the committed copy is current), `make test-pg` and `make test-e2e` on
  every pull request and push to `main`. `make check` now also checks
  gofmt in `test/`.
- **Imported ledgers are verified with yours.** `stewardd ledger verify`
  on the database now checks every imported ledger too, and all
  verification (database, `--file`, `GET /v1/ledger/verify`, the
  imported ledgers table) checks that each import record names exactly
  one imported ledger and each imported ledger is named once
  (spec/export.md, step 3, which was not implemented). A ledger swapped
  for another valid chain, removed or added now breaks verification.
  `--json` gains an `imported` list.
- **An older stewardd refuses a newer database.** Both drivers stop
  with an error naming the schema versions when the database was
  migrated further than the binary knows, instead of opening it.
- **Compatibility rules for 0.x** (ADR-0018). Stable: the export
  format, the ledger hash rule, the MCP tools, and databases of earlier
  versions. May change in a minor release: the REST API, `steward.yaml`,
  Helm values, CLI text and the web UI.
- **Release workflow.** A tag `vX.Y.Z` builds `stewardd` for linux and
  darwin (amd64, arm64) as reproducible archives with SHA256SUMS and an
  SBOM, and the image for linux/amd64 and linux/arm64, signed with
  cosign keyless; `make dist` and `make image-release` build the same
  locally. The Containerfile cross-compiles instead of emulating.
- **Install from a release.** docs/install.md downloads and checks the
  archive; the Helm chart defaults to `ghcr.io/vibed-project/stewardd`
  at its `appVersion`; the Kubernetes and upgrade guides follow.

### M5: your data

Take your data with you, or remove it for good. ADR-0017, spec/export.md,
docs/guides/export-your-data.md, docs/guides/move-to-shared.md.

Moved to M6: several users per hiveD agent (one binding per user,
chosen by the run token's `onBehalfOf` claim), which waits for hiveD to
agree on the claim. Until then a hiveD agent, including a mindD-backed
one, reads for the one user who bound it. The HCP mapping stays a stub.

- **Gateway API in the Helm chart.** `gateway.enabled` renders an
  `HTTPRoute` (`gateway.networking.k8s.io/v1`) for `publicURL`'s host,
  attached to `gateway.parentRefs` or to a Gateway the chart creates
  (`gateway.create.gatewayClassName`, optional `tlsSecret`). It works
  with any conformant implementation; the deploy guide uses Envoy
  Gateway. Off by default; the Ingress does not change. The docs, CI
  values and examples no longer use the retired ingress-nginx
  controller, and `networkPolicy.ingressFrom` is documented as
  matching whichever controller forwards to StewarD.

- **Export.** `stewardd export [--out FILE]`, `POST /v1/export` and
  **Export all my data** in the web UI write one `steward-export/1`
  JSON file: every entry version, keys without hashes, grants,
  requests, suggestions and the ledger. Org and team admins export
  their spaces (`POST /v1/org/export`, `POST /v1/teams/{team}/export`).
- **Offline verification.** `stewardd ledger verify --file` checks every
  chain in an export without a server or database.
- **Owner records in the ledger.** An export appends a record with
  `agent_id: "@owner"` and `kind: "export"`. `GET /v1/ledger?kind=export`
  lists them; `kind=check` now lists only checks. The agent list leaves
  them out. Earlier records keep their hashes.
- **Forget an entry.** **Forget** in the web UI, `stewardd forget ID`
  (terminal only) and `DELETE /v1/entries/{id}?version=N&forget=true`
  remove an entry, live or deleted, with every version and the
  suggestions about it. The ledger keeps its references and gains a
  `forget` record. SQLite now runs with `secure_delete` and empties its
  write-ahead log afterwards. Org and team admins forget space entries
  the same way, without a ledger record.
- **Import.** **Import an export…** in the web UI, `stewardd import
  FILE` and `POST /v1/import` bring an export into an empty profile:
  every entry version with ids and timestamps kept, and the file's
  ledgers, kept read-only as imported ledgers
  (`GET /v1/ledger/imported`). A new `import` record carries
  `import_head`, linking the new chain to the old head. Every ledger
  must verify and every version must be valid first; keys, grants,
  requests and suggestions are not imported. In shared mode, org and
  team entries in the file are skipped. Exports now include imported
  ledgers. Migrations: SQLite 0007, Postgres 0008 (`import_head`
  column, `imported_ledgers` table; erasing an account removes them).
- **Move from local to shared mode.** Org and team admins import the
  `org` or `team` entries of any export into their empty space
  (**Import an export…** on the tab, `POST /v1/org/import`,
  `POST /v1/teams/{team}/import`); restricted ones refuse the file,
  and nothing is recorded. New guide: *Move from local to shared mode*.
- **Erase an account (shared mode).** **Erase my account…** in the
  web UI or `POST /v1/me/erase` removes everything of the signed-in
  user, ledger included, and signs them out. Org admins erase a
  disabled user on **Users** or with `POST /v1/users/{owner_id}/erase`;
  that user stays disabled, named "erased". Both need the owner id in
  the body. Postgres migration 0007 adds the `erasures` table and
  `steward_erase_owner`, the only path the ledger and grant triggers
  let a delete through.
- **mindD profile lane, specified.** `spec/mindd-profile-lane.md`: how
  mindD reads a user's profile with the forwarded hiveD run token and
  maps entries to `PROFILE` items (boundaries kept apart, nothing
  stored in mindD, one ledger record per read). No StewarD code
  changes; mindD implements it.
- **Migration 0006** (both drivers) allows the new record kinds; on
  SQLite it rebuilds the ledger table with its rows, hashes and
  append-only triggers.

### M4: shared service

One StewarD serves an organization: people sign in through OIDC, each
keeps their own profile, agents and ledger, and admins maintain org and
team entries. Local mode does not change. ADR-0013/0014/0015/0016,
spec/shared-mode.md, docs/guides/shared-mode.md, docs/guides/deploy-kubernetes.md.

- **Shared mode.** `stewardd serve --config steward.yaml` with
  `mode: shared`: Postgres, an OIDC provider, a public URL that every
  request must address, and secrets read from files or environment.
  `/healthz` and `/readyz` in both modes.
- **Sign-in and roles.** Authorization code flow with PKCE and
  server-side sessions. Org admin, team member and team admin come from
  the provider's groups; one team per user. `oidc.extra_scopes` asks
  for more scopes, such as `groups` for Dex and Okta. Org admins can
  disable and enable users.
- **Org and team entries.** Edited by their admins under
  `/v1/org/entries` and `/v1/teams/{id}/entries`; every member's agents
  receive the org's and their team's entries with their own, merged as
  usual. `org` and `team` entries cannot be restricted.
- **Keys per user.** Users issue keys for their agents; there is no key
  creation on first connect. `stewardd mcp --remote URL --key-file PATH`
  relays a stdio client to a shared StewarD.
- **hiveD agents.** With `trusted_issuers`, hiveD run tokens (PASETO
  v4.public) are accepted for agents a user has bound on the Agents page
  (`POST /v1/agents/hived`). An `onBehalfOf` claim, if present, must
  name the bound user.
- **Postgres driver** with the same conformance suite as SQLite.
  SQLite gains migration 0005 (a rebuilt `client_keys`); existing
  databases upgrade in place.
- **UI.** Sign-in, Organization, Team and Users tabs, org and team
  entries shown read-only in your profile, and a form to bind hiveD
  agents.
- **Deployment.** A distroless container image (`make image`) and the
  Helm chart `deploy/helm/steward`, with a NetworkPolicy and a
  hardened pod; `make kind-smoke` runs it in kind with Postgres and Dex.

#### Fixed

- **`propose_update` without `sensitivity`.** A suggestion that left out
  `sensitivity` was refused as "unknown sensitivity", although the tool's
  schema marks it optional. It now defaults to `normal` for a new entry
  and to the entry's current sensitivity for an update.

### M3: proposals and typed contracts

An agent proposal appears as a diff, and approval creates a versioned
entry with provenance. ADR-0009/0010/0011/0012, spec/templates.md,
spec/proposals.md.

- **Typed entries.** Expectations and boundaries can carry a schema:
  built-in templates `checklist`, `forbidden_actions` and
  `numeric_limit`, or a custom JSON Schema (draft 2020-12, 16 KiB, local
  `$ref` only). `value.text` stays required; `value.data` is validated on
  every write.
- **Boundary comparators.** Typed boundaries with the same key and
  template are compared across scopes; only the strictest is delivered,
  the others are listed in `tightened`. Incomparable boundaries are all
  delivered, as before.
- **`check_outcome(expectation_id, result)`** MCP tool: pass or fail
  with readable errors. One `check` record per check in the ledger, with
  outcome and error count, never the result. Free-text expectations are
  `not_checkable` and not recorded. M1/M2 records verify unchanged.
- **`propose_update`** MCP tool: an approved agent suggests creating,
  changing or deleting an entry it can see; at most 20 waiting per agent.
  Proposing writes nothing.
- **REST.** `/v1/proposals` (list, detail with base and current, approve
  with optional edit and `rebase`, reject; 409 `stale` when the entry
  changed), `/v1/ledger?kind=read|check`, `checks` and
  `pending_proposals` per agent. A user write sets `source` to `user`;
  approving sets `agent_proposal:<agent>`.
- **`resolve` text** lists entry ids and versions and the form of typed
  entries, so agents can propose and check.
- **UI.** Typed editor, a Suggestions tab with a field-by-field diff
  (three columns when the entry changed since), check records and a
  reads/checks filter in the ledger.

### M2: consent and identity

A new agent gets nothing until you approve it, and revoking stops its
next read. ADR-0006/0007/0008, spec/access.md, docs/operations/security.md.

- **Client keys.** `stewardd mcp` creates a key file on first start
  (`--key-file` to choose it) and registers the key as waiting; HTTP
  clients use a key you issue, sent as `Authorization: Bearer`. Only
  key hashes are stored; you compare a short fingerprint to approve.
- **Grants.** One per agent: categories, scopes, restricted entries and
  expiry. Boundaries are always delivered to approved agents; public
  entries go to approved agents regardless of category; unapproved
  agents get nothing. Grants are immutable; changing one replaces it.
- **Decisions in every read.** `resolve` and the resource return
  `access.decision` (`delivered`, `pending` or `denied`) and a message
  saying what the user has to do; the ledger records the decision, key
  and grant for every read, refused ones included. M1 records verify
  unchanged.
- **`request_access(categories, reason)`** MCP tool: the agent asks, you
  decide; it grants nothing by itself.
- **Admin token.** The REST API needs it; `stewardd ui` prints a link
  that logs the UI in. New REST routes for agents, keys, grants and
  access requests.
- **UI.** Login, an Agents page (approvals with fingerprints, grant
  editor, requests, revoking, HTTP keys) and decisions in the ledger.
- **CLI.** `stewardd ui`, `stewardd agents list|approve|add|revoke`;
  approving needs you at a terminal.
- Writes within one process are queued, so a revocation is never starved
  by concurrent reads.

### M1: local MVP

- Profile entries in five categories (style, preference, expectation,
  boundary, context) with user, workspace and agent scopes; org and team
  are modelled and merged but not editable locally.
- Merge engine: strongest scope wins per (category, key); boundaries are
  additive and can never be overridden; restricted entries are never
  delivered.
- SQLite store (pure Go) with entry versions, optimistic concurrency and
  safe sharing between several local processes.
- Access ledger: one SHA-256 hash chain per owner over RFC 8785 canonical
  JSON, append-only, verifiable with `stewardd ledger verify`, optionally
  against a recorded head.
- MCP server: `resolve(purpose)` tool and `steward://profile/resolved`
  resource over stdio and streamable HTTP; every read recorded.
- REST API (`/v1`) for entries, ledger and agents; spec/openapi.yaml.
- Web UI: profile editor and "who read what" timeline, embedded in the
  binary.
- `stewardd serve | mcp | ledger verify | version`; loopback only, no
  telemetry, database readable by the user only.
- ADR-0001 to 0005; spec for profile, merge rules, ledger, MCP, REST.
