# Proposals

Normative source: [ADR-0011](../docs/adr/ADR-0011-proposals.md). Status: M3.

## Proposal record

| Field | Type | Notes |
|---|---|---|
| id | string (ULID) | |
| owner_id, agent_id | string | |
| key_id | string | The client key that proposed |
| kind | `create` \| `update` \| `delete` | |
| target_entry_id | string | `update`/`delete` only |
| target_version | integer ≥ 1 | `update`/`delete` only: the version the agent saw |
| draft | entry content | `scope, category, key?, value, schema, sensitivity?`. Required for `create`/`update`; absent for `delete`. An omitted `sensitivity` is `normal` for `create` and the target's for `update` |
| reason | string, 1..512 characters, not blank | Shown to the user |
| status | `pending` \| `approved` \| `rejected` \| `superseded` \| `stale` | |
| created_at, decided_at? | RFC 3339 | |
| result_entry_id, result_version | | Set when approved |

## Rules for proposing

The caller needs an approved key and an active grant. If either is
missing, the call is a tool error and nothing is stored.

| Kind | Allowed |
|---|---|
| create | `draft.scope` is `user`, `agent:<caller agent>`, or `workspace:<caller workspace>` |
| update | the target is live and passes the caller's grant filter (spec/access.md); `draft.scope` follows the create rule or equals the target's scope; `target_version` is given |
| delete | the target is live and passes the grant filter; `target_version` is given |

- The draft is validated like a user write, including typed data
  ([templates.md](templates.md)).
- At most 20 `pending` proposals per agent. More is an error.
- A new proposal with the same agent and the same `target_entry_id`
  supersedes the agent's pending or stale one.
- The tool result names the proposal id and status, nothing else.

## Deciding

- **approve** `{draft?, rebase?}`:
  - `draft` replaces the agent's draft (the user's edit). It is
    validated like any user write, and scope editing rules apply
    (`user`, `workspace:*`, `agent:*` only, as for `/v1/entries`).
  - The entry is written in the same transaction:
    - `create`: a new entry;
    - `update`: a new version of the target;
    - `delete`: a soft delete.
  - The entry gets `source = agent_proposal:<agent_id>`.
  - If the target's version is not `target_version`:
    - without `rebase`: 409 `stale`, and the proposal becomes `stale`;
    - with `rebase: true`: the write applies to the current version.
- **reject:** the status becomes `rejected`; nothing is written.
- Only `pending` and `stale` proposals can be decided. Anything else is
  409 `invalid_state`.

## Diff

`GET /v1/proposals/{id}` returns the proposal with:
- `base`: the target at `target_version` (from the entry history);
- `current`: the target's current version;

so the UI can show the draft against what the agent saw and what is
there now. For `create`, both are null.

## Test matrix

1. A pending, denied or keyless caller cannot propose; nothing is stored.
2. Create in the allowed scopes; create in another agent's scope or
   another workspace is refused.
3. Update or delete of an entry the grant does not cover (category,
   scope, restricted) is refused, and the error does not reveal the
   entry.
4. An invalid typed draft is refused.
5. The 21st pending proposal is refused; superseding keeps the count.
6. Approve create, update and delete: the entry, version and source
   are as expected, and the proposal has the result id and version.
7. Approve with a user edit: the edited draft is written.
8. Approve after the target changed: `stale`; then approve with rebase
   writes onto the current version.
9. Reject writes nothing; deciding twice is `invalid_state`.
10. Proposals never append access events.
