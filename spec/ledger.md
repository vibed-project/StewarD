# Ledger

Normative source: [ADR-0004](../docs/adr/ADR-0004-ledger-hash-chain.md).

## AccessEvent

| Field | Type | Notes |
|---|---|---|
| id | string (ULID) | |
| owner_id | string | One chain per owner |
| seq | integer ≥ 1 | Position in the owner's chain |
| ts | string, RFC 3339, UTC, millisecond precision | |
| agent_id | string | Self-reported in M1 |
| identity_verified | boolean | Always `false` in M1 (ADR-0005) |
| client | string | MCP client name from `initialize`, or `rest` |
| session_id | string | MCP session id; for stdio, one id generated per process |
| workspace_id | string | Empty when none |
| purpose | string, 1..256 characters, not blank | From `resolve(purpose)`; `resource:read` for resource reads |
| entries | array of `{id, version}`, version ≥ 1 | In resolved-view order; always an array, `[]` when nothing was delivered |
| grant_id | string or null | Always null in M1 (no grants) |
| prev_hash | hex string, 64 chars | Genesis: 64 × `0` |
| hash | hex string, 64 chars | See below |

## Hash

```
hash = lower_hex( SHA-256( raw_bytes(prev_hash) || JCS(event_without_hash) ) )
```

- `raw_bytes(prev_hash)` is the 32-byte decoding of the hex string.
- `JCS` is RFC 8785. `event_without_hash` contains every field above
  except `hash`, including `prev_hash`. Strings are emitted as RFC 8785
  requires (for example U+2028, `<`, `&` stay literal), which plain
  `encoding/json` does not do; the implementation uses
  `github.com/gowebpki/jcs`.
- Worked example: `internal/ledger/ledger_test.go`
  (`TestHashMatchesSpecIndependently`) writes the canonical bytes out by
  hand and hashes them without the ledger package.

## Verification

Walk the owner's events by `seq` from 1. For each event check:
`seq` is the previous `seq + 1`, `prev_hash` equals the previous `hash`
(genesis for `seq = 1`), and `hash` recomputes. The first failure is
reported with its `seq` and reason. On success the head `seq` and `hash`
are reported so they can be recorded externally.

Verification may be given a previously recorded head `{seq, hash}`. Then
the chain must also contain an event at that `seq` with that `hash`;
this detects removal of the newest events (tail truncation) and a chain
rewritten from genesis, which the chain alone cannot show.

Failure reasons are human-readable and not normative; the failing `seq`
is.
