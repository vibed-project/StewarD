<p align="center"><img src="docs/img/steward.png" alt="StewarD logo" width="160"></p>

# StewarD

[![ci](https://github.com/vibed-project/StewarD/actions/workflows/ci.yml/badge.svg)](https://github.com/vibed-project/StewarD/actions/workflows/ci.yml)

StewarD is an open, user-owned profile and consent layer for AI agents.
You tell StewarD once how agents should talk to you, what you like, what
outcomes you expect and what agents must never do. Every agent that wants
this context asks StewarD for it, and StewarD records each read in an
append-only, hash-chained ledger, so you can always see which agent read
what, when, and for what purpose.

> **Status: pre-alpha, latest release 0.3.0.** M1 (local MVP), M2 (consent and identity) and
> M3 (proposals and typed contracts) are complete for one user on one
> machine: per-client keys you approve, grants per agent, typed
> expectations and boundaries, and agents that suggest changes you
> approve. M4 adds [shared mode](docs/guides/shared-mode.md): one StewarD for an
> organization, with Postgres, OIDC sign-in, org and team entries, hiveD
> agents and a Helm chart. M5 lets you
> [export, import and erase your data](docs/guides/export-your-data.md),
> and M7 adds [approval rules](docs/guides/approval-rules.md): small
> suggestions from an agent you choose are saved without asking, and you
> can undo them. In shared mode, M8 adds
> [encryption at rest](docs/guides/encryption-at-rest.md) and M9 lets a
> user be in several teams. Two options are off by default: a
> [SPIFFE mTLS listener](docs/guides/hived-agents.md#over-spiffe-mtls)
> for hiveD Keepers and a
> [central policy decision point](docs/guides/policy-decision-point.md).
> See [Limits](#limits).

## What it is, and what it is not

- **It is** the source of truth for what you author about yourself:
  style, preferences, expectations (definition of done), boundaries
  (hard constraints) and stable context, scoped to all your agents, one
  workspace or one agent.
- **It is not** an agent memory database (that is mindD), an agent
  runtime or control plane (that is hiveD), or a hosted service: you run
  it yourself, on your machine or for your organization.
- **It does not claim** to know how an entry influenced a model's output.
  It records what was delivered.

StewarD works on its own with any MCP client.

**Documentation:** [docs/](docs/intro.md), also on
[vibed.run](https://vibed.run/steward/): install and quickstart,
concepts, how-to guides (connecting clients, managing access, typed
expectations, suggestions, the ledger, shared mode, Kubernetes, hiveD),
reference (CLI, MCP tools, HTTP API, configuration) and the security
model.

## Quickstart

Download `stewardd` for your platform from the
[latest release](https://github.com/vibed-project/StewarD/releases)
([Install](docs/install.md) shows how to check it), or build it with
`make build` (needs podman; no host Go). Then:

```sh
cp stewardd ~/.local/bin/       # or anywhere on your PATH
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

Then connect your agents; see [docs/guides/connect-clients.md](docs/guides/connect-clients.md).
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

## Typed expectations and boundaries

An expectation or boundary can be free text, or have a form agents can
work with:

| Form | For | Example |
|---|---|---|
| Checklist | expectations | Done means: tests pass, docs updated |
| Forbidden actions | boundaries | `git.push:main`, `email.send` |
| Numeric limit | both | `pr.changed_lines` at most 400 lines |
| Custom JSON Schema | both | your own contract |

The text stays what agents read first. Typed boundaries under the same
key are compared across scopes and only the strictest is delivered, so a
stronger scope can never loosen one. Agents check their work against a
typed expectation with `check_outcome`; the ledger records which
expectation was checked and whether it passed, never the agent's result.
Details: [spec/templates.md](spec/templates.md).

## Suggestions from agents

An approved agent can suggest a new entry, a change or a deletion with
`propose_update`, for example after you corrected it twice. Nothing
changes until you decide in the **Suggestions** tab, which shows the
entry as it is, as the agent saw it, and as suggested. You can approve,
edit then approve, or reject. Approved entries get a new version marked
"proposed by" the agent.

For small things you can give an agent an **approval rule** (Agents
tab or `stewardd rules add`): its new or changed `style`, `preference`,
`context` or `expectation` entries are saved without asking you, by
default only in its own scope and at most 10 a day. Boundaries,
deletes and restricted entries always wait for you, and **Undo** puts
an entry back. Guide:
[docs/guides/approval-rules.md](docs/guides/approval-rules.md).
Details: [spec/proposals.md](spec/proposals.md).

## The ledger

Every read (tool call or resource read) appends one record: agent, client,
session, purpose, time, the decision (`delivered`, `pending` or
`denied`), the client key and grant used, and the `{id, version}` of
every entry delivered. Each `check_outcome` appends a check record with
the expectation's `{id, version}`, pass or fail, and the number of
problems.
Records form a SHA-256 hash chain, so changing, removing or reordering
records is detectable:

```sh
stewardd ledger verify
```

See [docs/guides/verify-ledger.md](docs/guides/verify-ledger.md) for keeping the head hash so that
removal of the newest records is detectable too.

## Commands

```
stewardd serve  [--db PATH] [--addr 127.0.0.1:7474]
stewardd serve  --config steward.yaml  # shared mode: see docs/guides/shared-mode.md
stewardd ui     [--db PATH] [--addr 127.0.0.1:7474] [--open]
stewardd mcp    --agent ID [--workspace ID] [--key-file PATH] [--db PATH]
stewardd mcp    --remote URL --key-file PATH [--workspace ID]   # shared StewarD
stewardd agents list [--json]
stewardd agents approve AGENT          # asks you to type the fingerprint
stewardd agents add AGENT              # key for an HTTP client, shown once
stewardd agents revoke AGENT [--key FINGERPRINT]
stewardd rules list [AGENT] | add AGENT --categories LIST | revoke AGENT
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
  Separate OS users, or [shared mode](docs/guides/shared-mode.md), give real
  separation. See [docs/operations/security.md](docs/operations/security.md).
- **One key file per agent name by default.** Two installs started with
  the same `--agent` share a key unless you give each its own
  `--key-file`.
- **Loopback only.** `serve` listens on loopback, needs the admin token
  for `/v1`, and rejects requests from web pages (cross-origin and
  DNS-rebinding checks).
- **StewarD does not enforce anything.** Boundaries and expectations
  are delivered to agents, and `check_outcome` checks what an agent
  reports about its own result. Whether the agent follows them, or
  reports honestly, is up to the agent.
- **Shared mode** serves one organization per deployment, and its
  operator can read every profile. Encryption at rest
  ([guide](docs/guides/encryption-at-rest.md))
  protects the database and its backups, not against the operator. The image is `ghcr.io/vibed-project/stewardd`.
- **One user per hiveD agent.** A bound hiveD agent reads the profile
  of the user who bound it. A Run whose `onBehalfOf` names someone else
  gets nothing; a Run without the claim reads the binding user's
  profile. Several users per agent are not built.
- **Approval rules trust the agent.** A rule saves an agent's small
  suggestions without asking you; what the agent read can steer them.
  Rules never cover boundaries, deletes or restricted entries, stay in
  the agent's own scope by default, and every change can be undone.

## Development

```sh
make check       # gofmt (cmd, internal, test), go vet, go test (podman golang:1.26), helm lint
make test-pg     # the Postgres driver against a throwaway Postgres in podman
make test-e2e    # builds stewardd, drives it with real MCP clients (local, then shared on Postgres)
make web         # rebuild the embedded UI (needs Node), then commit internal/webui/dist
make image       # the container image (podman)
make dist        # release archives for linux and darwin (amd64, arm64) and SHA256SUMS
make image-release  # the image for linux/amd64 and linux/arm64
make kind-smoke  # the Helm chart in a throwaway kind cluster with Postgres and Dex
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs `make check`,
the web UI build, `make test-pg` and `make test-e2e` on every pull request
and push to `main`. Read [AGENTS.md](AGENTS.md) before contributing. Decisions are in
[docs/adr/](docs/adr/), interfaces in [spec/](spec/).

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
Contributions are accepted under the [DCO](DCO).
