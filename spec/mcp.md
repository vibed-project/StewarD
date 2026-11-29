# MCP surface

M1 registers exactly the items below. Tools planned for later milestones
(`propose_update`, `check_outcome`, `request_access`) are not registered
until they are implemented.

## Server

- Name `steward`, transports stdio (`stewardd mcp`) and streamable HTTP
  (`stewardd serve`, path `/mcp`).
- Caller identity (M1, unverified): stdio `--agent`, `--workspace` flags;
  HTTP headers `X-Steward-Agent`, `X-Steward-Workspace`. A request without
  an agent id is rejected.

## Tool `resolve`

Input:

```json
{ "purpose": "string, 1..256 chars, required" }
```

Output: the resolved view from [merge-rules.md](merge-rules.md) as
structured content, plus a text rendering grouped by category. Writes one
access event with the given purpose.

## Resource `steward://profile/resolved`

MIME type `application/json`. Same resolved view as the tool. Every read
writes one access event with `purpose = "resource:read"`.
