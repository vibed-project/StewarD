# Changelog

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
