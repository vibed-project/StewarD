# StewarD

StewarD is an open, user-owned profile and consent layer for AI agents.
You tell StewarD once how agents should talk to you, what you like, what
outcomes you expect and what agents must never do. Every agent that wants
this context asks StewarD for it, and StewarD records each read in an
append-only, hash-chained ledger, so you can always see which agent read
what, when, and for what purpose.

> **Status: pre-alpha.** M1 (local MVP) is complete: single user, single
> machine, self-reported agent identity; see [Limits of M1](#limits-of-m1).
> M2 (client keys, grants, consent) is being built on `main`. Resolve
> already enforces it: a new client gets nothing until it is approved.
> Approving works in the UI and through the REST API. The UI login link
> comes from `stewardd ui`, which lands with the CLI in the next commit;
> until then paste the token from `admin.token` (next to the database).

## What it is, and what it is not

- **It is** the source of truth for what you author about yourself:
  style, preferences, expectations (definition of done), boundaries
  (hard constraints) and stable context, scoped to all your agents, one
  workspace or one agent.
- **It is not** an agent memory database (that is mindD), an agent
  runtime or control plane (that is hiveD), or a hosted service.
- **It does not claim** to know how an entry influenced a model's output.
  It records what was delivered.

StewarD works on its own with any MCP client.

## Quickstart

```sh
make build                      # builds bin/stewardd (needs podman; no host Go)
cp bin/stewardd ~/.local/bin/   # or anywhere on your PATH
stewardd serve                  # UI, REST API and MCP on http://127.0.0.1:7474
```

Open <http://127.0.0.1:7474>, add a few entries, for example:

| Category | Applies to | Text |
|---|---|---|
| boundary | All my agents | Never push to main. Open a pull request instead. |
| style | All my agents | Short answers. Lead with the result. |
| style | One agent: `codex` | Detailed reviews with file and line references. |
| expectation | All my agents | Done means tests pass and docs are updated. |

Then connect your agents; see [docs/connecting-clients.md](docs/connecting-clients.md).
The short version for Claude Code:

```sh
claude mcp add steward -- stewardd mcp --agent claude-code
```

Each agent calls the `resolve` tool with a purpose and receives the
entries that apply to it. The **Who read what** tab shows every read,
with the exact entry versions delivered.

## How entries merge

Scopes, weakest to strongest: `org` → `team` → `user` → `workspace:<id>`
→ `agent:<id>`. For entries with the same category and key, the stronger
scope wins. **Boundaries never get overridden**: a stronger scope can add
boundaries but never remove a weaker one. Entries without a key never
collide. `restricted` entries are never delivered in M1. The full rules
are in [spec/merge-rules.md](spec/merge-rules.md).

## The ledger

Every read (tool call or resource read) appends one record: agent, client,
session, purpose, time and the `{id, version}` of every entry delivered.
Records form a SHA-256 hash chain, so changing, removing or reordering
records is detectable:

```sh
stewardd ledger verify
```

See [docs/ledger.md](docs/ledger.md) for keeping the head hash so that
removal of the newest records is detectable too.

## Commands

```
stewardd serve  [--db PATH] [--addr 127.0.0.1:7474]
stewardd mcp    --agent ID [--workspace ID] [--db PATH]
stewardd ledger verify [--db PATH] [--head-seq N --head-hash HEX] [--json]
stewardd version
```

The database defaults to `~/Library/Application Support/steward/steward.db`
on macOS and `$XDG_DATA_HOME/steward/steward.db` (or
`~/.local/share/steward/steward.db`) elsewhere. It is created readable by
you only.

## Limits of M1

- **Agent identity is self-reported.** The agent id comes from the
  client's configuration (`--agent`) or a header. The ledger records it
  as unverified, and nothing grants access based on it. Verified client
  keys and per-agent consent arrive in M2.
- **No grants yet.** Any connected agent receives all non-restricted
  entries for its scopes. Restricted entries are never delivered.
- **Local only.** `serve` listens on loopback only and has no login; it
  rejects requests from web pages (cross-origin and DNS-rebinding
  checks). Any process running as you can use it, just as it could read
  the database file.
- **Free text only.** Typed expectations and boundaries, proposals from
  agents, export and delete come in later milestones.

## Development

```sh
make check      # gofmt, go vet, go test (podman golang:1.26)
make test-e2e   # builds stewardd, drives it with real stdio MCP clients
make web        # rebuild the embedded UI (needs Node), then commit internal/webui/dist
```

Read [AGENTS.md](AGENTS.md) before contributing. Decisions are in
[docs/adr/](docs/adr/), interfaces in [spec/](spec/).

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
Contributions are accepted under the [DCO](DCO).
