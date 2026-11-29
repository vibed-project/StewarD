# StewarD specification

Normative description of StewarD's data and interfaces. Code follows this
directory; every change to an interface changes this directory in the same
commit.

| File | Covers | Status |
|---|---|---|
| [profile.schema.json](profile.schema.json) | `ProfileEntry` JSON shape (API, MCP, export) | M1 draft |
| [merge-rules.md](merge-rules.md) | How a resolve merges entries | M2 draft |
| [access.md](access.md) | Client keys, grants, resolve decision, access requests, admin token | M2 draft |
| [templates.md](templates.md) | Typed entries: templates, custom schemas, checks, comparators | M3 draft |
| [proposals.md](proposals.md) | Agent proposals and their approval | M3 draft |
| [ledger.md](ledger.md) | `AccessEvent`, hash chain, verification | M2 draft |
| [mcp.md](mcp.md) | MCP resources and tools | M2 draft |
| [resolved-view.schema.json](resolved-view.schema.json) | Resolve output (MCP, REST) | M2 draft |
| [hcp-mapping.md](hcp-mapping.md) | Human Context Protocol alignment | Stub |
| [openapi.yaml](openapi.yaml) | REST API | M2 draft |
