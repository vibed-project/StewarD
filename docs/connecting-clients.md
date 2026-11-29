# Connecting MCP clients

> **M2 in progress.** Since M2, each client needs a client key that the
> user approves: stdio clients create one on first start (see
> [ADR-0006](adr/ADR-0006-local-client-keys.md)); HTTP clients send
> `Authorization: Bearer stwd_...`, and `X-Steward-Agent` is only a
> label. The approval steps and this guide are updated when M2 is done.

Every client needs an **agent id**. It decides which `agent:<id>` entries
the client receives and labels its reads in the ledger. Pick one id per
agent and keep it stable: `claude-code`, `codex`, `cursor`,
`claude-desktop`. In M1 the id is self-reported and shown as unverified.

There are two ways to connect.

| | stdio (recommended) | Streamable HTTP |
|---|---|---|
| How | The client launches `stewardd mcp` | The client calls a running `stewardd serve` |
| Agent id | `--agent` flag | `X-Steward-Agent` header |
| Workspace | `--workspace` flag | `X-Steward-Workspace` header |
| Needs `serve` running | No (only for the UI) | Yes |

All processes share one database file, so stdio clients and the UI see
the same profile and ledger.

The client configuration formats below were current when this was
written; check your client's documentation if one has changed.

## Claude Code

```sh
claude mcp add steward -- stewardd mcp --agent claude-code
# with a workspace
claude mcp add steward -- stewardd mcp --agent claude-code --workspace kontor
# over HTTP instead
claude mcp add --transport http steward http://127.0.0.1:7474/mcp --header "X-Steward-Agent: claude-code"
```

## Codex CLI

`~/.codex/config.toml`:

```toml
[mcp_servers.steward]
command = "stewardd"
args = ["mcp", "--agent", "codex"]
```

## Claude Desktop

`~/Library/Application Support/Claude/claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "steward": {
      "command": "/Users/you/.local/bin/stewardd",
      "args": ["mcp", "--agent", "claude-desktop"]
    }
  }
}
```

Desktop apps often do not inherit your shell `PATH`; use the full path to
`stewardd`.

## Cursor

`~/.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "steward": { "command": "stewardd", "args": ["mcp", "--agent", "cursor"] }
  }
}
```

## Any other client, or a quick test

The MCP Inspector:

```sh
npx @modelcontextprotocol/inspector stewardd mcp --agent inspector
```

## What the agent sees

- Tool **`resolve(purpose)`**: returns the merged profile as structured
  data and as text grouped by category, boundaries first. The purpose is
  recorded, so ask agents to state it plainly ("write release notes").
- Resource **`steward://profile/resolved`**: the same view; reads are
  recorded with purpose `resource:read`.
- Server instructions ask the agent to call `resolve` at the start of a
  task and to treat boundaries as hard constraints. Whether a client
  follows server instructions is up to the client; you can also add
  "call steward's resolve tool first" to the client's own instructions.

## Using a different database

Pass `--db PATH` to every command (the clients' `mcp` entries and
`serve`) to keep a separate profile, for example for testing.
