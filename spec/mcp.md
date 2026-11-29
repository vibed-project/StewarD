# MCP surface

Only implemented tools are registered. `propose_update` and
`check_outcome` arrive in M3.

## Server

- Implementation name `steward`, title `StewarD`. The server
  instructions tell the agent:
  - to call `resolve` at the start of a task;
  - to treat boundaries as hard constraints;
  - when the decision is `pending` or `denied`, to tell the user to
    approve the shown fingerprint in StewarD, and not to retry in a loop.
- Transports: stdio (`stewardd mcp`) and streamable HTTP
  (`stewardd serve`, path `/mcp`).
- Streamable HTTP rejects cross-origin browser requests (Go
  `http.CrossOriginProtection`). It keeps the SDK's localhost
  DNS-rebinding protection, so a web page cannot call a local StewarD.

## Caller (M2, ADR-0006, [access.md](access.md))

| | stdio | streamable HTTP |
|---|---|---|
| credential | key file (`--key-file`, default per agent), minted on first run | `Authorization: Bearer stwd_...` |
| agent id | `--agent` flag; must match the key's agent | the key's agent (`X-Steward-Agent` is ignored) |
| workspace id | `--workspace` flag | `X-Steward-Workspace` header |
| client | `clientInfo.name` from `initialize` | same |
| session id | generated once per process (ULID) | MCP session id |

- A request without a valid credential is not an error. It gets a
  `denied` decision and is recorded.
- A malformed agent or workspace id is an error and records nothing.
- Over HTTP without a key, the event's `agent_id` is the
  `X-Steward-Agent` value if it is valid, otherwise `unknown`.

## Tool `resolve`

Input:

```json
{ "purpose": "string, 1..256 characters, not blank, required" }
```

Annotations: `readOnlyHint: true` (the only write is the user's own audit
record) and `openWorldHint: false`.

Output:

- `structuredContent`: the resolved view, validated against
  [resolved-view.schema.json](resolved-view.schema.json).
  - `access.decision` is `delivered`, `pending` or `denied`.
  - `entries` is empty unless the decision is `delivered`.
- `content`: one text block, with:
  - a header: agent id, whether identity is verified, the decision, the
    key fingerprint and the access event id;
  - for `delivered`: the entries, grouped by category in delivery order,
    each with its scope;
  - otherwise: the `access.message`, which names the fingerprint and
    tells the user to run `stewardd ui` and approve it.

Each call writes one access event with the given purpose, whatever the
decision. Invalid input is returned as a tool error (`isError: true`)
and records nothing.

## Tool `request_access`

Input:

```json
{
  "categories": ["style | preference | expectation | boundary | context", "... 1..5, no duplicates"],
  "reason": "string, 1..256 characters, not blank, required"
}
```

Annotations: `readOnlyHint: false`, `destructiveHint: false`,
`idempotentHint: false` and `openWorldHint: false`.

- Records an access request, which supersedes the agent's open one.
- Grants nothing. The user approves or rejects the request in StewarD.
- `structuredContent`: `{ "request_id", "status": "open", "message" }`.
- The caller needs a key of its own agent that is `pending` or
  `approved`. Otherwise, and for invalid input, the tool returns a tool
  error and records nothing.
- Categories are stored in delivery order.

## Resource `steward://profile/resolved`

MIME type `application/json`. Its contents are the resolved view, with
the same schema and the same decision. Every read writes one access
event with `purpose = "resource:read"`.
