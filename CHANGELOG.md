# Changelog

## Unreleased — M2 (consent and identity), in progress

- ADR-0006/0007/0008 and spec/access.md: client keys, grants, the
  delivered/pending/denied decision, access requests, admin token.
- Grant model and grant filter; merge can include restricted entries
  when a grant allows them.
- Store: client keys, immutable grants, access requests; ledger records
  gain `decision` and `key_id` (M1 records verify unchanged).
- Client key minting, private key files and key checks.
- Resolve enforces keys and grants: decision delivered/pending/denied
  in the view (`access`) and the ledger; stdio `stewardd mcp` creates a
  key file on first run and registers it as pending (`--key-file`);
  HTTP clients authenticate with `Authorization: Bearer`.
- MCP tool `request_access(categories, reason)`: records an access
  request for the user to decide; grants nothing.
- REST admin API: every `/v1` route needs the admin token (`serve`
  creates `admin.token`, 0600, next to the database; `POST /v1/session`
  exchanges it for the UI cookie). New routes to issue keys for HTTP
  clients, approve and revoke keys and agents, set and revoke grants,
  and approve or reject access requests; `/v1/agents` now reports keys,
  status, active grant, open request, reads and attempts.
- Web UI: login through a `#login=<token>` link (the token is exchanged
  for the cookie and removed from the address bar) or by pasting the
  token; an Agents page with new clients waiting for approval (key
  fingerprint to compare), a grant editor (boundaries fixed), access
  requests, grants, keys, revoking, and issuing keys for HTTP clients;
  the ledger shows each read's decision, key and grant.
- CLI: `stewardd ui` prints the login link (`--open` opens it);
  `stewardd agents list|approve|add|revoke`. `approve` and `add` refuse
  without a terminal and need the fingerprint or agent id typed in;
  revoking works anywhere.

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
