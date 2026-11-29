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
| Grant | Permission for an agent to read categories in scopes (M2). |
| Proposal | An agent-suggested entry awaiting the user's decision (M3). |

## Package map

| Package | Role |
|---|---|
| `cmd/stewardd` | CLI: serve, mcp, ledger verify |
| `internal/profile` | Entries, scopes, merge engine (pure) |
| `internal/ledger` | Access events, hash chain, verify (pure) |
| `internal/identity` | Caller (unverified in M1) |
| `internal/resolve` | Merge + ledger append in one transaction |
| `internal/store`, `store/sqlite` | Repository interfaces, SQLite driver |
| `internal/mcpserver` | MCP tool and resource |
| `internal/api` | REST API and the loopback/CSRF guard |
| `internal/webui` | Embedded UI (built from `web/`) |
| `test/e2e` | End-to-end test against the built binary |

## Current milestone: M1 (local MVP)

In scope: entries with categories and user/workspace/agent scopes; the merge
engine (all five scope levels, boundary rule); SQLite store; the ledger with
hash chain and `stewardd ledger verify`; MCP `resolve` tool and
`steward://profile/resolved` resource over stdio and streamable HTTP; REST
entries CRUD and `GET /v1/ledger`; a minimal web UI (edit entries, view ledger).

Out of scope until the milestone moves: grants and consent, client keys,
proposals, JSON Schema validation, `check_outcome`, `request_access`,
Postgres, OIDC, org/team editing, Helm, export/delete, family adapters,
HCP mapping beyond a stub. Do not add placeholder packages or tools that
return "not implemented".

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
- Self-reported agent names are displayed, never used for authorization.
- No telemetry, no outbound network calls.
- Small commits, conventional commit titles (`feat(ledger): ...`).
- This repo is local-only until the maintainer says otherwise: do not create
  a remote, push, or register anything externally.
