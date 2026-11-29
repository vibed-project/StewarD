# Working on StewarD

Read [README.md](README.md), then [docs/adr/](docs/adr/) and [spec/](spec/).
User-facing docs: [docs/connecting-clients.md](docs/connecting-clients.md),
[docs/ledger.md](docs/ledger.md).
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
| Proposal | An agent-suggested entry awaiting the user's decision (M3). |

## Package map

| Package | Role |
|---|---|
| `cmd/stewardd` | CLI: serve, mcp, ui, agents, ledger verify |
| `internal/profile` | Entries, scopes, merge engine (pure) |
| `internal/ledger` | Access events, hash chain, verify (pure) |
| `internal/grants` | Grants, scope patterns, grant filter (pure) |
| `internal/identity` | Caller, client keys, key files, key check |
| `internal/resolve` | Key and grant decision, merge, ledger append in one transaction; `request_access` |
| `internal/consent` | The user's decisions: approve/revoke keys, grants, requests; agent summaries |
| `internal/store`, `store/sqlite` | Repository interfaces, SQLite driver |
| `internal/mcpserver` | MCP tool and resource |
| `internal/api` | REST API, admin token, and the loopback/CSRF guard |
| `internal/webui` | Embedded UI (built from `web/`) |
| `test/e2e` | End-to-end test against the built binary |

## Current milestone: M2 (consent and identity)

M1 is done (entries, merge engine, SQLite store, ledger, MCP `resolve`
and resource, REST, minimal UI). M2 adds, per ADR-0006/0007/0008 and
[spec/access.md](spec/access.md): client keys (minted on first stdio
connect, issued for HTTP), grants with the boundary and public rules,
the resolve decision (`delivered`/`pending`/`denied`) in the ledger,
`request_access`, the admin token for `/v1` and the UI, and
`stewardd agents` CLI commands. Done when a new agent gets nothing until
the user approves it, and revoking stops the next resolve.

Out of scope until the milestone moves: proposals, JSON Schema
validation, `check_outcome`, Postgres, OIDC, org/team editing, Helm,
export/delete, family adapters, encryption at rest, HCP mapping beyond a
stub. Do not add placeholder packages or tools that return "not
implemented".

## Rules

- Builds and tests run via `make` (podman golang:1.26, `GOWORK=off`).
- UI: sources in `web/`, built with `make web` into `internal/webui/dist`,
  which is committed and embedded. After changing `web/`, run `make web`
  and commit the new `dist` in the same commit. Type-check with
  `make web-check`. Never branch on `Response.statusText`.
- Merge rules and boundary handling: table-driven tests, always.
- Ledger changes: tests for chain integrity and tamper detection.
- `make test-e2e` builds `stewardd` and drives it with real stdio MCP
  subprocesses (the M1 done criterion); run it before calling a change done.
- Every API change (MCP, REST, schema) updates `/spec` in the same commit.
- Self-reported agent names are displayed, never used for authorization;
  authorization uses the client key and the active grant only.
- No telemetry, no outbound network calls.
- Small commits, conventional commit titles (`feat(ledger): ...`).
- The repo is public at github.com/vibed-project/StewarD. Push only with
  the maintainer's go, never force-push `main`, and do not register
  anything externally (MCP registry, package names) without a go.
