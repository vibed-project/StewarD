# Proposals

Normative source: [ADR-0011](../docs/adr/ADR-0011-proposals.md);
approval rules and undo: [ADR-0019](../docs/adr/ADR-0019-approval-rules.md).
Status: M3; rules M7 (applied; undo specified).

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
| status | `pending` \| `approved` \| `rejected` \| `superseded` \| `stale` \| `undone` | `undone`: approved by a rule, then undone (Undo) |
| created_at, decided_at? | RFC 3339 | |
| decided_by | `user` \| `rule:<rule id>` | Set when decided. Absent on proposals decided before M7, which the user decided |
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
- The tool result names the proposal id and status; when a rule
  approved it, also the entry id and version (Approval rules).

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

## Approval rules

A rule lets the user approve an agent's future proposals in advance.

| Field | Type | Notes |
|---|---|---|
| id | string (ULID) | |
| owner_id | string | The user whose profile it applies to |
| agent_id | string | One agent, exact id (`profile.ValidID`) |
| kinds | non-empty subset of `create`, `update` | Never `delete` |
| categories | non-empty subset of `style`, `preference`, `context`, `expectation` | Never `boundary` |
| scopes | non-empty subset of `agent`, `workspace:*`, `user` | `agent` is the agent's own scope `agent:<agent_id>` |
| daily_cap | integer 1..50, default 10 | Approvals by this rule in any 24 hours |
| expires_at? | RFC 3339 | In the future when created |
| created_at, revoked_at? | RFC 3339 | |

- **Immutable, one active per agent.** Active means not revoked and not
  expired. Creating a rule revokes the agent's active rule in the same
  transaction. A rule cannot be edited; revoking it is the only change.
- **Who.** Only the owner creates, lists and revokes their rules: the
  admin token in local mode, the user's session in shared mode. There
  are no rules for `org` or `team:<id>` owners.
- **Revoking the agent** (`POST /v1/agents/{agent_id}/revoke`, which
  revokes its keys and grant) revokes its rule in the same transaction.
  A rule can only be created for an agent with a key that is pending or
  approved.

### Applying a rule

After a proposal passed every check in "Rules for proposing" and would
be stored as `pending`, in the same transaction:

1. Take the agent's active rule. None: stays `pending`.
2. The proposal matches when all hold:
   - `kind` is in `kinds`;
   - `draft.category` is in `categories`;
   - `draft.scope` matches a pattern in `scopes` (`agent` matches
     `agent:<agent_id>`, `workspace:*` any `workspace:<id>`, `user`
     `user`);
   - the draft's sensitivity (after the default) is `normal`;
   - for `update`: the target's current category and scope match the
     rule the same way, its sensitivity is `normal`, and its current
     version equals `target_version`;
   - fewer than `daily_cap` proposals were approved by this rule with
     `decided_at` in the 24 hours before now, undone ones included.
3. If it matches, the proposal is approved as in Deciding, without an
   edited draft and without rebase, with `decided_by = rule:<id>`.
4. If the write would fail (for example a duplicate merge key, or a
   typed-entry check), nothing is written for it and the proposal stays
   `pending`. A rule never turns a valid proposal into an error.

A rule that does not apply is invisible to the agent: the result is
`pending` as without rules.

### Undo

`POST /v1/proposals/{id}/undo` on a proposal with
`decided_by = rule:<id>` and status `approved`:
- the result entry must still be live at `result_version`, else 409
  `stale` (the user changed it since; nothing is undone);
- `update`: a new version of the entry with the content of
  `result_version - 1`, `source = user`;
- `create`: the entry is deleted (soft), as a user delete;
- the proposal becomes `undone`; `decided_by`, `decided_at` and the
  result entry stay, so it still counts toward the rule's daily cap.

A proposal the user approved cannot be undone this way (409
`invalid_state`); the user edits the entry instead.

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
11. Rules: each condition of "Applying a rule" not met leaves the
    proposal `pending` (table-driven: kind, category, boundary,
    scope pattern, restricted draft, restricted target, target of
    another category or scope, changed target, cap reached, expired,
    revoked, another agent's rule).
12. A matching proposal is approved in the same transaction with
    `decided_by = rule:<id>`; the tool result says `approved` with the
    entry id and version.
13. A matching proposal whose write would fail (duplicate merge key)
    stays `pending`, and nothing is written.
14. A new rule revokes the agent's previous one; a revoked key or
    grant refuses the proposal before any rule is read.
15. Undo of an update restores the previous content as a new version;
    undo of a create deletes the entry; undo after a user edit is 409
    `stale`; undo of a user-approved proposal is `invalid_state`.
