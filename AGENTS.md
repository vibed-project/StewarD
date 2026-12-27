# Working on StewarD

Read [README.md](README.md), then [docs/adr/](docs/adr/) and [spec/](spec/).
User-facing docs live in [docs/](docs/) (start at
[docs/intro.md](docs/intro.md)); they are mirrored into the vibed.run
website.
ADRs and spec are normative: if code and spec disagree, the code is wrong
or the spec must be changed in the same commit.

## Vocabulary (use exactly these words)

| Term | Meaning |
|---|---|
| Profile entry | One statement authored by the user. |
| Category | `style`, `preference`, `expectation`, `boundary`, `context`. |
| Scope | Where an entry applies: `org`, `team`, `user`, `workspace:<id>`, `agent:<id>`. |
| Resolve | Merging the entries an agent may see into one view, and recording it. |
| Access event | One ledger record of a resolve. |
| Ledger | Append-only, per-owner hash chain of access events. |
| Client key | An agent's credential; `pending`, `approved` or `revoked` (ADR-0006). |
| Grant | Permission for an agent to read categories in scopes; immutable (ADR-0007). |
| Decision | A resolve's outcome: `delivered`, `pending` or `denied`. |
| Access request | An agent asking for more categories; only the user turns it into a grant. |
| Proposal | An agent-suggested entry awaiting the user's decision (ADR-0011). |
| Template | A built-in typed entry kind: `checklist`, `forbidden_actions`, `numeric_limit` (spec/templates.md). |
| Check | A `check_outcome` call, recorded as a ledger record of kind `check`. |
| Owner | Whose data a row is: `local`, `user:<hash>`, `org` or `team:<id>` (ADR-0013). |
| Shared mode | The multi-user service with Postgres and OIDC sign-in (spec/shared-mode.md). |
| Binding | A hiveD agent registered by a user, a client key with origin `hived` (ADR-0015). |
| SPIFFE listener | Optional second listener: `/mcp` over mTLS for hiveD Keepers named by `trusted_issuers[].spiffe_id`; the peer comes from the handshake (ADR-0021). |

## Package map

| Package | Role |
|---|---|
| `cmd/stewardd` | CLI: serve, mcp, ui, agents, ledger verify |
| `internal/profile` | Entries, scopes, merge engine (pure) |
| `internal/contracts` | Typed entries: templates, custom schemas, checks, comparators (pure) |
| `internal/ledger` | Access events, hash chain, verify (pure) |
| `internal/grants` | Grants, scope patterns, grant filter (pure) |
| `internal/identity` | Caller, client keys, key files, authenticators (local and shared), hiveD run tokens (PASETO), user owner ids, roles from groups |
| `internal/auth` | Shared mode: OIDC login (code + PKCE), server-side sessions |
| `internal/oidcfake` | A fake OIDC provider for tests only |
| `internal/spiffe` | Optional SPIFFE listener: X.509-SVID from the Workload API, mTLS server config, peer from the handshake (ADR-0021) |
| `internal/spiffefake` | A fake SPIFFE Workload API and CA for tests only |
| `internal/config` | `serve --config` file: modes, shared-mode settings, secrets by reference |
| `internal/mcpremote` | `stewardd mcp --remote`: stdio-to-HTTP relay, no database |
| `internal/resolve` | Key and grant decision, merge, ledger append in one transaction; `request_access` |
| `internal/proposals` | Agent proposals: rules, approve with edit, stale and rebase, provenance |
| `internal/consent` | The user's decisions: approve/revoke keys, grants, requests; agent summaries |
| `internal/store`, `store/sqlite`, `store/postgres` | Repository interfaces, SQLite driver, Postgres driver (ADR-0016) |
| `internal/seal` | Encryption at rest: master keys, data keys per owner, sealed columns (ADR-0020) |
| `internal/store/storetest` | Conformance suite every store driver runs (ADR-0016) |
| `internal/store/postgres/pgtest` | A throwaway schema per Postgres test (`make test-pg`) |
| `internal/mcpserver` | MCP tool and resource |
| `internal/api` | REST API: local mode behind the admin token with the loopback guard; shared mode behind OIDC sessions with role checks and the public-URL guard |
| `internal/webui` | Embedded UI (built from `web/`) |
| `test/e2e` | End-to-end test against the built binary |
| `deploy/helm/steward` | Helm chart for shared mode (one org per release); `Containerfile` builds the image |

## Milestones

M1–M9 are complete; the latest release is 0.3.0. M9, several teams per
user (ADR-0023), ended with 0.3.0: `identity.RoleConfig.Map` returns every
team, `store.User.TeamIDs` is stored in `user_teams` (SQLite 0010,
Postgres 0012; `users.team_id` is written only for exactly one team and
goes in a later release), `resolve.Owners` reads every team, and
`profile.Merge` delivers same-key entries of different teams side by
side with `Conflict` (`leaders`). Views carry `team_id` and `conflict`;
the web UI marks conflicts (`teamConflicts` in `ProfileView.tsx`). M10,
several orgs per deployment, is planned. M8, which ended with 0.3.0, is
encryption at rest in shared mode, decided in ADR-0020 and specified in
[spec/encryption.md](spec/encryption.md). `internal/seal` has the keys
and the sealed format; the Postgres driver seals entry, suggestion and
access request content (`encryption.go`, migration 0010) when opened
with `Options.Keys`. A new column with content goes through
`sealColumn` and `tx.open`, and into `TestNoContentInTheDatabase`. `Store.EncryptStored` encrypts
rows stored before and rewraps data keys, at start and every 10 minutes
(`housekeeping` in `cmd/stewardd`). The guide is
`docs/guides/encryption-at-rest.md`. M6 (CI and the first
release, 0.1.0, ADR-0018) added CI on every PR, the release workflow,
compatibility rules for 0.x, verification of imported ledgers and their import
records, and the refusal of a newer database. M7 added
approval rules for agent suggestions and undo, decided in ADR-0019 and
specified in [spec/proposals.md](spec/proposals.md#approval-rules).
Rules are stored (`internal/rules`, store `RuleReader`/`RuleWriter`,
migrations SQLite 0008 and Postgres 0009, `stewardd rules`,
`/v1/rules`) and applied when an agent proposes
(`proposals.Service.Propose`, in the propose transaction; the write
runs in a `store.Tx.Savepoint` so a failed write leaves the proposal
pending). Undo is `proposals.Service.Undo` and
`POST /v1/proposals/{id}/undo`; the web UI edits rules on the Agents
tab (`web/src/RuleEditor.tsx`) and offers Undo in Suggestions and on
the entry. It ended with 0.2.0, the first release with a signed tag
and signed checksums. M5:
export, import, forget and erase are decided in ADR-0017 and specified
in [spec/export.md](spec/export.md). Export (`internal/export`,
`stewardd export`, `POST /v1/export`), offline verification
(`ledger verify --file`), forgetting an entry (`internal/erase`,
`stewardd forget`, `DELETE ...?forget=true`) and erasing an account in
shared mode (`erase.EraseAccount`, Postgres `steward_erase_owner`,
migration 0007, Postgres only) and import (`internal/importer`,
`stewardd import`, `POST /v1/import`; SQLite migration 0007, Postgres
0008; spaces via `importer.ImportSpace`, `POST /v1/org/import`) are
implemented. The mindD profile lane is specified in
`spec/mindd-profile-lane.md` (mindD implements it). hiveD sends
`onBehalfOf` and `onBehalfOfIss` from v0.5.0; StewarD only checks that
they name the bound user (`identity` authenticator). Several users per
hiveD agent (ADR-0015 amended) has no milestone. M4 added, per ADR-0013..0016 and
[spec/shared-mode.md](spec/shared-mode.md): a Postgres driver behind
`internal/store`, OIDC sign-in with server-side sessions, org and team
entries edited by admins and read by members, keys issued per user,
`stewardd mcp --remote`, hiveD run tokens through user bindings, and a
Helm chart. Local mode does not change.

Out of scope in M4: several orgs per deployment, several teams per
user, SPIFFE, export/import/delete, family adapters, encryption at
rest, HCP mapping beyond a stub. Do not add
placeholder packages or tools that return "not implemented".

Options from vibeD ADR-0003 (identity and authorization across the
stack), each off by default; the default path must not change and must
make no authorization call. A central policy decision point (issue #27,
ADR-0022, spec/access.md): `internal/authz` (AuthZEN request shape,
`Decider`, the `PDP` client), asked by `resolve.Service.Policy` after
merge for delivered reads only, recorded in the optional ledger field
`withheld` (SQLite 0009, Postgres 0011), configured by `pdp` in shared
mode. A PDP only removes; a denied boundary or any failure denies the
read.

## Documentation

Every PR that adds or changes user-visible behaviour (a `feat`, or a
`fix` that changes how something is used, configured, deployed or what
it outputs) updates the website docs in `docs/` in the same PR. If no
docs change is needed, say why in the PR description.

- **Structure.** `docs/` follows four kinds of page: Get started
  (`intro`, `install`, `quickstart`), `concepts/` (what things are and
  why), `guides/` (one task each, with copy-pasteable steps and the
  output to expect) and `reference/` (every command, flag, tool, route
  and key), plus `operations/`. Put a new page in the folder whose kind
  it is.
- **Sidebar.** [website/sidebars.ts](website/sidebars.ts) is the
  sidebar on vibed.run, which vendors it. Add every new page there, or
  it will not be in the navigation. ADRs in `docs/adr/` stay out of the
  sidebar; `reference/design-decisions.md` links to them.
- **Front matter and links.** Pages keep Docusaurus front matter
  (`title`, `sidebar_position`; `_category_.json` per folder), link to
  each other with relative paths, and link to `spec/`, `docs/adr/` and
  other files outside the user docs with full GitHub URLs. Explain
  behaviour in the docs instead of pointing readers at ADR numbers.
- **Examples.** Show real commands, requests and output from a build of
  `main` (run `stewardd` against a throwaway `--db` or
  `XDG_DATA_HOME`), and keep ids consistent within a page. Document only
  what `main` does; mark unfinished milestones as preview.

## Rules

- Builds and tests run via `make` (podman golang:1.26, `GOWORK=off`).
- CI (`.github/workflows/ci.yml`) runs the same targets on every PR and
  push to `main`: `make check`, `make web` with a check that the
  committed `internal/webui/dist` is current, `make test-pg` and
  `make test-e2e`. Keep it green; a new make target that guards
  correctness goes into it.
- Releases (ADR-0018): `.github/workflows/release.yml` builds `make dist`
  and `make image-release` on PRs that touch the release files and
  publishes nothing; a pushed tag `vX.Y.Z` publishes the archives,
  SHA256SUMS and SBOM on a GitHub release and the cosign-signed image on
  ghcr.io. `scripts/release-check.sh` must pass first: a CHANGELOG
  section `## X.Y.Z`, chart `appVersion` X.Y.Z, image repository
  `ghcr.io/vibed-project/stewardd`, the tag on main, and the tag signed
  (`git tag -s`) by a key in `.github/release-signers.asc`. The workflow
  signs the image, `SHA256SUMS` and the SBOM with cosign keyless. Never
  push a tag without the maintainer's explicit go.
- Everything is signed: commits with `git commit -S -s` (GPG signature
  and DCO sign-off), tags with `git tag -s`. If signing fails, stop;
  never fall back to unsigned.
- UI: sources in `web/`, built with `make web` into `internal/webui/dist`,
  which is committed and embedded. After changing `web/`, run `make web`
  and commit the new `dist` in the same commit. Type-check with
  `make web-check`. Never branch on `Response.statusText`.
- Merge rules and boundary handling: table-driven tests, always.
- Ledger changes: tests for chain integrity and tamper detection.
- `make test-pg` runs the Postgres driver, the conformance suite and the
  shared-mode `serve` smoke test against a throwaway Postgres in podman;
  run it after any store or shared-mode change.
- `make test-e2e` builds `stewardd` and drives it with real stdio and
  HTTP MCP clients: the M1, M2, M3 and M7 done criteria in local mode
  (`test-e2e-local`), then the M4, M5, M7, M8 and M9 criteria in shared mode against a
  throwaway Postgres in podman with the fake OIDC issuer
  (`test-e2e-shared`). Run it before calling a change done. It sets
  XDG_CONFIG_HOME so key files never touch the real user's configuration.
- `make check` includes `make helm-lint`. After changing the chart, the
  `Containerfile` or startup, run `make kind-smoke` (image, kind cluster
  with Postgres and Dex, the last release installed first, sign-in, an
  MCP resolve, a NetworkPolicy probe, then the upgrade to the new image
  with encryption at rest; `KEEP=1` keeps the cluster, `FROM=` skips the
  last release). It needs the local ports 8443 and 5556.
- Every API change (MCP, REST, schema) updates `/spec` in the same commit.
- Compatibility (ADR-0018): the export format `steward-export/1`, the
  ledger hash rule, the MCP tools and resolved view (additions only)
  and opening any earlier 0.x database are stable within 0.x; changing
  them needs a new ADR. Migrations only go forward; never edit a
  released migration, add a new one. REST, `steward.yaml`, Helm values,
  CLI text and the UI may change with a CHANGELOG note.
- Self-reported agent names are displayed, never used for authorization;
  authorization uses the client key (or a bound hiveD run token) and the
  active grant only.
- Store changes go into both drivers and `internal/store/storetest` in
  the same commit (ADR-0016).
- No telemetry. Local mode makes no outbound network calls; shared mode
  connects only to its database and the configured OIDC issuer
  (ADR-0014), with `spiffe` to the local Workload API socket
  (ADR-0021), and with `pdp` to the configured policy decision point
  (ADR-0022). The SPIFFE peer ID is set by the mTLS listener only
  (`mcpserver.MTLSCaller`); never decide access from a request header.
- Small commits, conventional commit titles (`feat(ledger): ...`).
- The repo is public at github.com/vibed-project/StewarD. Push only with
  the maintainer's go, never force-push `main`, and do not register
  anything externally (MCP registry, package names) without a go.
