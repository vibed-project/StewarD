# Changelog

## Unreleased — M2 (consent and identity)

A new agent gets nothing until you approve it, and revoking stops its
next read. ADR-0006/0007/0008, spec/access.md, docs/security-model.md.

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

## Unreleased — M1 (local MVP)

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
