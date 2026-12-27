# Ledger

Normative source: [ADR-0004](../docs/adr/ADR-0004-ledger-hash-chain.md);
M2 fields: [ADR-0006](../docs/adr/ADR-0006-local-client-keys.md),
[ADR-0007](../docs/adr/ADR-0007-grants-and-consent.md), [access.md](access.md);
check records: [ADR-0012](../docs/adr/ADR-0012-outcome-checks-in-the-ledger.md);
owner events (M5: `export`, `forget` and `import`): [ADR-0017](../docs/adr/ADR-0017-data-portability.md);
`withheld` (option, a policy decision point): [ADR-0022](../docs/adr/ADR-0022-policy-decision-point.md).

## AccessEvent

| Field | Type | Notes |
|---|---|---|
| id | string (ULID) | |
| owner_id | string | One chain per owner |
| seq | integer ≥ 1 | Position in the owner's chain |
| ts | string, RFC 3339, UTC, millisecond precision | |
| agent_id | string | From the client key (M2); self-reported in M1 records and for `denied` reads without a valid key; `@owner` on owner events |
| identity_verified | boolean | `true` only when the read used an approved client key; always `false` in M1 records |
| decision | `delivered` \| `pending` \| `denied` | Since M2 (access.md). **Omitted** in M1 records, which are all deliveries |
| key_id | string | Since M2: the client key used, when the key is known. **Omitted** when there was none |
| kind | `check` \| `export` \| `forget` \| `import` | `check` since M3 (ADR-0012), the others are owner events (M5). **Omitted** on reads; absent means a read |
| outcome | `pass` \| `fail` | Checks only |
| error_count | integer ≥ 0 | Checks only |
| import_head | `{owner_id, seq, hash}` | `import` events only, when the imported chain was not empty: its owner and head |
| withheld | array of `{category, scope, entries, reason}` | Reads only, and only when a policy decision point withheld something (access.md). One item per category and scope kept back: the `{id, version}` of its entries and the reason, 1..256 characters. **Omitted** otherwise |
| client | string | MCP client name from `initialize`, or `rest` |
| session_id | string | MCP session id; for stdio, one id generated per process |
| workspace_id | string | Empty when none |
| purpose | string, 1..256 characters, not blank | From `resolve(purpose)`; `resource:read` for resource reads |
| entries | array of `{id, version}`, version ≥ 1 | In resolved-view order; always an array, `[]` when nothing was delivered (always `[]` unless `decision` is `delivered`) |
| grant_id | string or null | The grant used for a `delivered` read; null otherwise and in M1 records |
| prev_hash | hex string, 64 chars | Genesis: 64 × `0` |
| hash | hex string, 64 chars | See below |

## Hash

```
hash = lower_hex( SHA-256( raw_bytes(prev_hash) || JCS(event_without_hash) ) )
```

- `raw_bytes(prev_hash)` is the 32-byte decoding of the hex string.
- `JCS` is RFC 8785. `event_without_hash` contains every field above
  except `hash`, including `prev_hash`. Omitted fields (`decision`,
  `key_id` on M1 records; `kind`, `outcome`, `error_count` on reads;
  `withheld` on every record without it) are
  left out of it, so earlier records keep their hashes; `grant_id` is
  always present, as `null` when unset.
- **Check records** (ADR-0012) have `kind: "check"`, `purpose:
  "check_outcome"`, `entries` = the expectation's `{id, version}`,
  `outcome`, `error_count`, the key and grant used, and no `decision`. Strings are emitted as RFC 8785
  requires (for example U+2028, `<`, `&` stay literal), which plain
  `encoding/json` does not do; the implementation uses
  `github.com/gowebpki/jcs`.
- **Owner events** (ADR-0017) record what the owner did, not what an
  agent read. Owner events:
  - have `agent_id: "@owner"`, which no agent id can be;
  - set `identity_verified: false`, `grant_id: null`, `session_id` and
    `workspace_id` to `""`, `client` to `rest` (API and web UI) or
    `cli` (the CLI on the database), and `purpose` to the kind;
  - leave out `decision`, `key_id`, `outcome` and `error_count`.

  | kind | entries | Other |
  |---|---|---|
  | `export` | `[]` | Appended before the export reads the data |
  | `forget` | the forgotten entry's last `{id, version}` | |
  | `import` | `[]` | `import_head`, unless the imported chain was empty |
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

An owner with imported ledgers is verified together with them, and an
`import` event whose `import_head` names no imported chain breaks the
chain at its `seq` ([export.md](export.md#offline-verification), step 3).

Failure reasons are human-readable and not normative; the failing `seq`
is.
