# StewarD

StewarD is an open, user-owned profile and consent layer for AI agents.
You tell StewarD once how agents should talk to you, what you like, what
outcomes you expect and what agents must never do. Every agent that wants
this context asks StewarD for it, and StewarD records each read in an
append-only, hash-chained ledger, so you can always see which agent read
what, when, and for what purpose.

> **Status: pre-alpha.** M1 (local MVP) and M2 (consent and identity)
> are complete: single user, single machine, per-client keys you approve,
> grants per agent. See [Limits](#limits).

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
stewardd ui                     # in another terminal: prints the link that logs you in
```

Open the link `stewardd ui` printed, and add a few entries, for example:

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

**A new agent gets nothing until you approve it.** On its first start
the client creates its own key and tells you its fingerprint (in its
StewarD answer). Open the **Agents** tab, check that the fingerprint
matches, and approve it, choosing what it may read. From then on the
agent calls `resolve` with a purpose and receives the entries you
granted. The **Who read what** tab shows every read, including refused
ones, with the exact entry versions delivered. Revoking an agent or its
grant takes effect on its very next read.

## How entries merge

Scopes, weakest to strongest: `org` → `team` → `user` → `workspace:<id>`
→ `agent:<id>`. For entries with the same category and key, the stronger
scope wins. **Boundaries never get overridden**: a stronger scope can add
boundaries but never remove a weaker one. Entries without a key never
collide. The full rules are in [spec/merge-rules.md](spec/merge-rules.md).

## Grants

Each approved agent has one grant: which categories it may read, from
which scopes, whether it also gets entries you marked `restricted`, and
optionally until when. Two rules always hold:

- **Boundaries are always delivered** to an approved agent, so it knows
  your hard constraints.
- **Entries marked `public`** go to every approved agent, whatever
  categories its grant lists. Agents you have not approved get nothing,
  not even public entries.

Agents can ask for more with the `request_access` tool; the request
waits in the Agents tab until you allow or decline it. Details:
[spec/access.md](spec/access.md), [ADR-0007](docs/adr/ADR-0007-grants-and-consent.md).

## The ledger

Every read (tool call or resource read) appends one record: agent, client,
session, purpose, time, the decision (`delivered`, `pending` or
`denied`), the client key and grant used, and the `{id, version}` of
every entry delivered.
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
stewardd ui     [--db PATH] [--addr 127.0.0.1:7474] [--open]
stewardd mcp    --agent ID [--workspace ID] [--key-file PATH] [--db PATH]
stewardd agents list [--json]
stewardd agents approve AGENT          # asks you to type the fingerprint
stewardd agents add AGENT              # key for an HTTP client, shown once
stewardd agents revoke AGENT [--key FINGERPRINT]
stewardd ledger verify [--db PATH] [--head-seq N --head-hash HEX] [--json]
stewardd version
```

The database defaults to `~/Library/Application Support/steward/steward.db`
on macOS and `$XDG_DATA_HOME/steward/steward.db` (or
`~/.local/share/steward/steward.db`) elsewhere. The admin token for the
UI and REST API (`admin.token`) sits next to it; client keys are in
`~/Library/Application Support/steward/keys/` (macOS) or
`$XDG_CONFIG_HOME/steward/keys/`. All of them are readable by you only.

## Limits

- **Local mode trusts your user account.** Keys, grants and the admin
  token stop new clients from reading silently, stop a second client
  from borrowing an approved agent's name, and stop agents from approving
  themselves through the API or the CLI. They do not stop code running
  as you that reads the key files, the token or the database directly.
  Separate OS users, or the shared service (M4), give real separation.
  See [docs/security-model.md](docs/security-model.md).
- **One key file per agent name by default.** Two installs started with
  the same `--agent` share a key unless you give each its own
  `--key-file`.
- **Loopback only.** `serve` listens on loopback, needs the admin token
  for `/v1`, and rejects requests from web pages (cross-origin and
  DNS-rebinding checks).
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
