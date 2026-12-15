# StewarD specification

Normative description of StewarD's data and interfaces. Code follows this
directory; every change to an interface changes this directory in the same
commit.

Stable within 0.x ([ADR-0018](../docs/adr/ADR-0018-releases-and-compatibility.md)):
the export format, the ledger hash rule and the MCP surface (additions
only), and databases of any earlier 0.x version. `openapi.yaml` stays a
draft and may change in a minor release.

| File | Covers | Status |
|---|---|---|
| [profile.schema.json](profile.schema.json) | `ProfileEntry` JSON shape (API, MCP, export) | M3 |
| [merge-rules.md](merge-rules.md) | How a resolve merges entries | M4 |
| [access.md](access.md) | Client keys, grants, resolve decision, access requests, admin token, hiveD run tokens | M4 |
| [shared-mode.md](shared-mode.md) | Shared service: configuration, owners, users, login, sessions, roles | M4 |
| [templates.md](templates.md) | Typed entries: templates, custom schemas, checks, comparators | M3 |
| [proposals.md](proposals.md) | Agent proposals, their approval, approval rules and undo | M3; rules and undo M7 |
| [ledger.md](ledger.md) | `AccessEvent`, hash chain, verification, owner events | M3; owner events `export`, `forget` M5 |
| [encryption.md](encryption.md) | Encryption at rest in shared mode: what, keys, start-up, rotation | M8: in progress (Postgres driver only) |
| [export.md](export.md), [export.schema.json](export.schema.json) | Export document, offline verification, import, forget, erase | M5: export, verification, import, forget and erase implemented |
| [mcp.md](mcp.md) | MCP resources and tools | M4 |
| [resolved-view.schema.json](resolved-view.schema.json) | Resolve output (MCP, REST) | M3 |
| [mindd-profile-lane.md](mindd-profile-lane.md) | How mindD's profile lane reads profiles and maps them to `PROFILE` items | M5: specified (mindD implements it) |
| [hcp-mapping.md](hcp-mapping.md) | Human Context Protocol alignment | Stub |
| [openapi.yaml](openapi.yaml) | REST API | M4 (draft) |
