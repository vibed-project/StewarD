# Merge rules

Normative source: [ADR-0003](../docs/adr/ADR-0003-merge-and-boundary-rule.md).

## Input

- The owner's non-deleted entries that pass the caller's grant filter
  ([access.md](access.md), M2). The filter runs before merge, so an
  entry the agent may not see never shadows one it may. Only a
  `delivered` decision merges anything.
- The caller: `agent_id` (required) and `workspace_id` (optional).

## Candidate set

An entry is a candidate when its scope is `org`, `team`, `user`,
`workspace:<caller workspace>` or `agent:<caller agent>`, it is not
deleted, and it passed the grant filter (which decides about
`restricted` entries; M1 excluded them always).

## Rank

| Scope | Rank |
|---|---|
| org | 1 |
| team | 2 |
| user | 3 |
| workspace:<id> | 4 |
| agent:<id> | 5 |

## Merge

| Category | Same `(category, key)` at several scopes | Unkeyed |
|---|---|---|
| style, preference, expectation, context | Highest rank wins; others listed as `shadowed` | All delivered |
| boundary | **All delivered** (never shadowed) | All delivered |

Two entries with the same `(category, key)` at the same scope cannot exist;
the store rejects the second write.

## Output order

Category (`boundary, style, preference, expectation, context`), then rank
ascending, then key, then id.

## Resolved view (shape)

```json
{
  "owner_id": "local",
  "agent_id": "claude-code",
  "workspace_id": "kontor",
  "identity_verified": true,
  "access_event_id": "01J...",
  "resolved_at": "2026-11-29T09:30:00.123Z",
  "access": {"decision": "delivered", "grant_id": "01J...", "key_fingerprint": "a1b2c3d4e5f60718", "message": "..."},
  "entries": [
    {
      "id": "01J...", "version": 3, "scope": "user", "category": "boundary",
      "key": "git.push_main", "value": {"text": "Never push to main."},
      "shadowed": []
    }
  ]
}
```

`workspace_id` is omitted when the caller has none. `resolved_at` and
`access_event_id` are the `ts` and `id` of the access event written for
this resolve; the event's `entries` list exactly the `{id, version}` pairs
of the view, in the same order. `access` is described in [mcp.md](mcp.md). Entry `key` is omitted when empty;
`shadowed` is always an array.

## Test matrix (must be covered by table-driven tests)

1. Single user entry is delivered.
2. Agent-scope entry overrides user-scope entry with the same key.
3. Workspace overrides user; agent overrides workspace.
4. Entries for another agent or another workspace are ignored.
5. No workspace given: workspace entries are skipped.
6. Unkeyed entries at several scopes are all delivered.
7. Boundary with the same key at org, user and agent: all three delivered.
8. Agent-scope non-boundary entry with a boundary's key does not shadow
   the boundary (different category).
9. Deleted entries are excluded and do not shadow.
10. Entries removed by the grant filter (including restricted entries
    without `include_restricted`) are excluded and do not shadow.
11. All five levels present: correct winner and shadowed list.
12. Output order is deterministic regardless of input order.
