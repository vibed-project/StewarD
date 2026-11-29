# StewarD

StewarD is an open, user-owned profile and consent layer for AI agents.
You tell StewarD once how agents should talk to you, what you like, what
outcomes you expect and what agents must never do. Every agent that wants
this context asks StewarD for it, and StewarD records each read in an
append-only, hash-chained ledger, so you can always see which agent read
what, when, and for what purpose.

> **Status: pre-alpha, M1 (local MVP) in progress.** Nothing here is stable.

## What it is, and what it is not

- **It is** the source of truth for user-authored context: style,
  preferences, expectations, boundaries and stable facts, scoped per
  org, team, user, workspace and agent.
- **It is not** an agent memory database (that is mindD), an agent
  runtime or control plane (that is hiveD), or a hosted SaaS.
- **It does not claim** to know how an entry influenced a model's output.
  It records what was delivered.

StewarD works on its own with any MCP client. Integrations with the
vibeD family are adapters, not dependencies.

## Build

There is no host Go toolchain requirement; builds run in a pinned
`golang:1.26` container via podman.

```sh
make check    # gofmt, go vet, go test
make build    # static binary at bin/stewardd
./bin/stewardd version
```

## Documentation

- [docs/adr/](docs/adr/) — architecture decisions
- [spec/](spec/) — profile schema, merge rules, ledger format, MCP surface

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
Contributions are accepted under the [DCO](DCO).
