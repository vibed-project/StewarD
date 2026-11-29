# MCP surface

M1 registers exactly the items below. Tools planned for later milestones
(`propose_update`, `check_outcome`, `request_access`) are not registered
until they are implemented.

## Server

- Implementation name `steward`, title `StewarD`. Server instructions tell
  the agent to call `resolve` at the start of a task and to treat
  boundaries as hard constraints.
- Transports: stdio (`stewardd mcp`) and streamable HTTP (`stewardd serve`,
  path `/mcp`).
- Streamable HTTP rejects cross-origin browser requests (Go
  `http.CrossOriginProtection`) and keeps the SDK's localhost DNS-rebinding
  protection, so a web page cannot call a local StewarD.

## Caller (M1, self-reported, ADR-0005)

| | stdio | streamable HTTP |
|---|---|---|
| agent id (required) | `--agent` flag | `X-Steward-Agent` header |
| workspace id | `--workspace` flag | `X-Steward-Workspace` header |
| client | `clientInfo.name` from `initialize` | same |
| session id | generated once per process (ULID) | MCP session id |

A request without a valid agent id fails and records nothing.
`identity_verified` is always `false`.

## Tool `resolve`

Input:

```json
{ "purpose": "string, 1..256 characters, not blank, required" }
```

Annotations: `readOnlyHint: true` (the only write is the user's own audit
record), `openWorldHint: false`.

Output:

- `structuredContent`: the resolved view, validated against
  [resolved-view.schema.json](resolved-view.schema.json).
- `content`: one text block, entries grouped by category in delivery order
  with their scope, headed by the agent id, whether identity is verified,
  and the access event id.

Writes one access event with the given purpose. Invalid input is returned
as a tool error (`isError: true`) and records nothing.

## Resource `steward://profile/resolved`

MIME type `application/json`. Contents: the resolved view (same schema).
Every read writes one access event with `purpose = "resource:read"`.
