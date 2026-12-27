# MCP surface

Tools: `resolve`, `request_access` (M2), `propose_update` and
`check_outcome` (M3). Only implemented tools are registered.

## Server

- Implementation name `steward`, title `StewarD`. The server
  instructions tell the agent:
  - to call `resolve` at the start of a task;
  - to treat boundaries as hard constraints;
  - when the decision is `pending` or `denied`, to tell the user to
    approve the shown fingerprint in StewarD, and not to retry in a loop;
  - to suggest lasting changes with `propose_update` (the user decides);
  - to check results against typed expectations with `check_outcome`
    before reporting a task done.
- Transports: stdio (`stewardd mcp`) and streamable HTTP
  (`stewardd serve`, path `/mcp`).
- `stewardd mcp --remote <url> --key-file <path> [--workspace <id>]`
  (M4) is a stdio-to-HTTP proxy for clients that only speak stdio. It
  sends every MCP message, in order, to `<url>/mcp` (or to `<url>` if it
  has a path) with the key file's key as the bearer and the workspace as
  `X-Steward-Workspace`, opens no database and never creates a key. The
  URL must be https (http only for localhost); `--agent` and `--db` are
  refused, since the key decides the agent. The tools and their results
  are those of the remote service. If the service cannot be reached or
  refuses the request, a request gets a JSON-RPC error (-32603) saying
  why, and the reason is also written to stderr.
- In shared mode ([shared-mode.md](shared-mode.md)) `/mcp` is served on
  the public URL. The Host check uses that URL instead of loopback.
- Streamable HTTP rejects cross-origin browser requests (Go
  `http.CrossOriginProtection`). It keeps the SDK's localhost
  DNS-rebinding protection, so a web page cannot call a local StewarD.

## Caller (M2, ADR-0006, [access.md](access.md))

| | stdio | streamable HTTP |
|---|---|---|
| credential | key file (`--key-file`, default per agent), minted on first run in local mode | `Authorization: Bearer stwd_...`, or in shared mode a hiveD run token (`v4.public.…`, access.md) |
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
    key fingerprint and the access event id (in shared mode, a read with
    no key or an unknown key is recorded nowhere, and the header says so);
  - for `delivered`: the entries, grouped by category in delivery order,
    each with its scope (a team entry also names its team: `[team
    platform]`), id and version. An entry in a conflict between teams
    gets a line naming the other entries
    ([merge-rules.md](merge-rules.md#several-teams)). A typed entry gets a second
    line with its form: `form: template <name>, data <json>` or
    `form: custom JSON Schema <json>`, and for expectations a note that
    `check_outcome` can check it. A closing line points to
    `propose_update` and `check_outcome`;
  - otherwise: the `access.message`, which names the fingerprint and
    tells the user to run `stewardd ui` and approve it.

Each call writes one access event with the given purpose, whatever the
decision, except in shared mode without a known key, where there is no
owner to record it for (access.md). Invalid input is returned as a tool error (`isError: true`)
and records nothing. For every tool, a failure that is not about the
request is a tool error with a general message; the details are in
StewarD's log.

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

## Tool `propose_update`

Input:

```json
{
  "kind": "create | update | delete",
  "target_entry_id": "string, update/delete",
  "target_version": "integer >= 1, update/delete: the version you saw",
  "entry": { "scope": "...", "category": "...", "key": "...", "value": { "text": "...", "data": {} }, "schema": null, "sensitivity": "normal" },
  "reason": "string, 1..512 characters, required"
}
```

Annotations: `readOnlyHint: false`, `destructiveHint: false`,
`idempotentHint: false` and `openWorldHint: false`.

- Rules and statuses: [proposals.md](proposals.md). The caller needs an
  approved key and an active grant.
- Stores a proposal for the user. It writes no entry unless one of the
  user's approval rules approves it at once ([proposals.md](proposals.md#approval-rules)).
- `structuredContent`: `{ "proposal_id", "status", "message" }` with
  `status` `pending` or `approved`; when approved, also `entry_id` and
  `version` of the written entry. The text content repeats the message
  and the proposal id.
- Refusals are tool errors, store nothing and reveal no entry content.
  A target the caller cannot see gets the same error as one that does
  not exist.

## Tool `check_outcome`

Input:

```json
{ "expectation_id": "string", "result": {} }
```

Annotations: `readOnlyHint: true` (the only write is the user's audit
record), `openWorldHint: false`.

- The expectation must be typed and visible under the caller's grant
  (approved key, active grant). Otherwise: a tool error, nothing recorded.
- `result` is any JSON value, at most 64 KiB. A result that is not the
  shape the template expects is a tool error, nothing recorded.
- An entry without a check rule (a free-text expectation, or a visible
  boundary): `{ "outcome": "not_checkable", "message" }`, nothing recorded.
- Otherwise: `{ "outcome": "pass" | "fail", "errors": [...], "error_count", "expectation": {"id", "version"}, "access_event_id", "message" }`,
  and one `check` record in the ledger ([ledger.md](ledger.md)).
  `errors` is present on `fail` only.
- The text content says `PASS` or `FAIL`, lists the errors and names
  the access event.
- Rules per template: [templates.md](templates.md).

## Resource `steward://profile/resolved`

MIME type `application/json`. Its contents are the resolved view, with
the same schema and the same decision. Every read writes one access
event with `purpose = "resource:read"`.
