# Export, import, forget and erase

Normative source: [ADR-0017](../docs/adr/ADR-0017-data-portability.md).
JSON Schema: [export.schema.json](export.schema.json). Status: M5.
Export, offline verification, import, forget and erase are
implemented.

## Export document

One JSON object, UTF-8, served as `application/json`.

| Field | Type | Notes |
|---|---|---|
| format | `steward-export/1` | A reader refuses any other value |
| exported_at | RFC 3339, UTC, millisecond precision | |
| server_version | string | `stewardd` version that wrote it |
| mode | `local` \| `shared` | |
| space | `user` \| `org` \| `team` | What was exported (see below) |
| owner_id | string | `local`, `user:<hash>`, `org` or `team:<id>` |
| entry_versions | array of `ProfileEntry` ([profile.schema.json](profile.schema.json)) | Every stored version of every entry of the owner, deleted entries included, ordered by `id`, then `version`. The current state of an entry is its highest version |
| grants | array of Grant ([access.md](access.md)) | `space = user` only. Revoked and expired grants included |
| keys | array of ClientKey record ([access.md](access.md)) | `space = user` only. Never `key_hash`; the fingerprint is kept |
| access_requests | array of access request ([access.md](access.md)) | `space = user` only |
| proposals | array of Proposal record ([proposals.md](proposals.md)) | `space = user` only. Drafts of forgotten entries are absent. `decided_by` shows approvals by a rule |
| ledger | Chain | `space = user` only. The owner's own chain |
| imported_ledgers | array of Chain | `space = user` only. Chains brought in by earlier imports, oldest first |

A `space = org` or `team` export holds only `entry_versions` (and the
header fields): spaces have no keys, grants or ledger (ADR-0013).

### Chain

| Field | Type | Notes |
|---|---|---|
| owner_id | string | The owner the events were written for |
| imported_at | RFC 3339 | Imported chains only |
| events | array of AccessEvent ([ledger.md](ledger.md)) | Ascending `seq`, from 1, with `prev_hash` and `hash` |
| head | `{seq, hash}` or null | The last event; null for an empty chain |

## Who exports

| Caller | Exports | Ledger event |
|---|---|---|
| A local user (CLI on the database, or the admin token) | `local`, `space = user` | `export` |
| A signed-in shared user | their own owner, `space = user` | `export` |
| An org admin | `org`, `space = org` | none |
| A team admin | their team, `space = team` | none |

The `export` event is appended before the data is read, in the same
transaction, so the file's `ledger.head` is that event. Nobody exports
another user's owner through StewarD.

| Interface | Exports |
|---|---|
| `POST /v1/export` (admin token or session) | the caller's own owner; event `client: rest` |
| `POST /v1/org/export` (org admin) | `org` |
| `POST /v1/teams/{team}/export` (that team's admin) | `team:<team>` |
| `stewardd export [--db PATH] [--out FILE]` | `local`; event `client: cli`. `--out` is created with mode 0600 and must not exist; it is created before the event is appended |

The routes are `POST` because an export appends to the ledger, and the
cross-origin protection covers only non-safe methods. Responses carry
`Content-Disposition: attachment; filename="steward-export-<space>-<UTC
time>.json"` and `Cache-Control: no-store`. A file is read back with at
most 256 MiB.

## Offline verification

`stewardd ledger verify --file <export>` needs no server and no
database. For each Chain in `ledger` and `imported_ledgers` it:

1. verifies the events as in [ledger.md](ledger.md) (Verification),
   with every event's `owner_id` equal to the Chain's;
2. checks that `head` equals the last event (or is null when there are
   none);
3. checks the links between chains: every `import` event, in any
   chain, has an `import_head` equal to the head (`owner_id`, `seq`,
   `hash`) of exactly one non-empty chain in `imported_ledgers`, and
   every non-empty chain there is named by exactly one `import` event.
   A dangling `import` event breaks its chain at its `seq`; a chain no
   event names (or several do) breaks at its last `seq`. So an imported
   chain swapped for another valid one, dropped, or added is detected;
4. refuses a record whose fields, without `hash`, do not canonicalize
   to what this version writes (an unknown field would otherwise go
   unchecked).

It reports the first failure of each chain with the chain's owner and
`seq`. A stored ledger is checked the same way: `stewardd ledger verify`
on the database, `GET /v1/ledger/verify` (the own chain, with its
`import` events linked) and `GET /v1/ledger/imported` (each imported
chain) apply steps 1 and 3 to the owner's chain and its imported
ledgers. A
recorded head (`--head-seq`, `--head-hash`) is checked against
`ledger`, as for a live chain. Without one, removed newest events are
not detectable, as ADR-0004 says.

## Import

Into a signed-in shared user, or into `local`, with `space = user`
files:

1. The target owner has no entries (live or deleted) and no imported
   chain. Otherwise: 409 `conflict`, nothing written.
2. `format` is known and every chain verifies (Offline verification).
   Otherwise: 400 `invalid`.
3. Every entry version passes the validation of entry create (scope,
   category, key, value, schema, sensitivity). Versions of one id are
   contiguous from 1 and agree on `id` and `scope`.
4. For a user target, `org` and `team` scope versions are skipped and
   listed in the result (`local` keeps them: it holds every scope).
   All other versions are stored under the target owner with their
   `id`, `version` and timestamps unchanged. An `id` that exists under
   any owner refuses the whole import (409 `conflict`).
5. Every chain in `imported_ledgers`, then `ledger`, is stored
   verbatim, read-only, as imported chains of the target, with
   `imported_at` set to now. The table `imported_ledgers` refuses
   updates and deletes; only erasing the account removes them.
6. An `import` event is appended to the target's chain. Its
   `import_head` is `{owner_id, seq, hash}` of the file's `ledger` (it
   is left out when that chain is empty).

Steps 1–6 are one transaction. Keys, grants, access requests and
proposals in the file are not imported.

Approval rules ([proposals.md](proposals.md#approval-rules)) are not
part of `steward-export/1`: its top level is closed. Like grants, they
would not be imported.

| Interface | |
|---|---|
| `POST /v1/import` | Body: the file (`application/json`, at most 256 MiB). `client: rest`. `200 {from, entries, versions, skipped: [{id, version, scope}], ledgers, import_head?, event}`; `400 invalid`; `409 conflict`; `413 too_large` |
| `GET /v1/ledger/imported` | `{"ledgers": [{owner_id, imported_at, count, head, verify}]}`, oldest first; `verify` is the chain's own verification result |
| `stewardd import FILE [--db PATH]` | Local; creates the database if needed; `client: cli` |

Further checks in step 3: entry ids match `[0-9A-Za-z_-]{1,64}`; a
deleted version is an entry's last; `created_at` is set and
`updated_at` is not before it.

Into a space (org admin into `org`, team admin into their team), any
`space`:

- Only versions with the matching scope (`org`, or `team`) are taken.
  Their owner becomes the space. A `restricted` one refuses the whole
  import (400 `invalid`).
- The space has no entries yet (409 `conflict` otherwise).
- No chain is stored and no event is appended.
- The other versions are listed in `skipped`. The answer has no
  `ledgers`, `import_head` or `event`.
- Routes: `POST /v1/org/import` and `POST /v1/teams/{team}/import`, with
  the permissions of writing that space (403 otherwise). Team scopes
  carry no team id, so a local file's `team` entries go into whichever
  team its admin imports them into.

## Forget (hard delete of one entry)

For an entry of the caller's owner (or of a space they administer),
live or deleted, given its current version (for a deleted entry, the
version of its deletion):

- The entry and all its versions are removed.
- Every proposal whose `target_entry_id` or `result_entry_id` is the
  entry is removed: its draft and the agent's reason can both quote the
  entry's text.
- For a user's owner, a `forget` event is appended in the same
  transaction, naming the entry's last `{id, version}`. Spaces have no
  ledger and record nothing.
- The ledger is unchanged. Its references to the entry no longer
  resolve, and UIs show them as no longer stored.
- SQLite runs with `PRAGMA secure_delete = ON` (on every connection)
  and runs `wal_checkpoint(TRUNCATE)` after the transaction. A reader
  holding a snapshot can keep the log from being truncated until the
  next checkpoint; the result says so (`scrubbed: false`). Postgres
  keeps dead rows until VACUUM.

| Interface | |
|---|---|
| `DELETE /v1/entries/{id}?version=N&forget=true` | Own entries; `client: rest` |
| `DELETE /v1/org/entries/{id}?version=N&forget=true`, `/v1/teams/{team}/entries/{id}?...` | Space admins, as for writes |
| `stewardd forget ENTRY_ID [--db PATH]` | Local; needs a terminal and the typed word `forget`; `client: cli` |

The routes answer `200 {"forgotten": {"id", "version"}, "scrubbed":
bool}`, `409 conflict` for another version, `404` for an unknown
entry.

## Erase (shared mode only)

- `POST /v1/me/erase` removes the caller's own owner. It requires the
  request body `{"confirm": "<the user's owner id>"}`. The users row is
  removed too: signing in again starts an empty account.
  The session cookie is cleared.
- `POST /v1/users/{owner_id}/erase` (org admin) removes a user who is
  disabled (409 `conflict` otherwise). It requires the same body,
  naming the user being erased. The users row stays, disabled and with
  an empty name, so signing in is still refused; issuer, subject, team
  and roles stay with it. Enabling the user afterwards lets them start
  an empty account.
- Both answer `204`. A body that does not name the account is 400
  `invalid`; an owner that is not a user (`org`, `team:<id>`) is 404; a
  store that cannot erase (SQLite) is 501 `unsupported`.
- Both remove, in one transaction holding the owner's lock, every row
  with that `owner_id`: entries, entry versions, keys and hiveD
  bindings, grants, approval rules, access requests, proposals,
  sessions, the ledger
  and (from commit 5 on) imported chains. Org and team entries stay.
- An `erasures` row records `owner_id`, `erased_at` and `erased_by`
  (an owner id). It holds no content. There is no API to read it: it
  is for the operator.
- Ledger and grant rows are deleted only by the Postgres function
  `steward_erase_owner(owner_id)` (migration 0007). It sets the
  transaction-local setting `steward.erase_owner`; the delete triggers
  on `access_events` and `grants` let a row through only when its
  `owner_id` equals that setting, and reject any other delete. The
  function refuses owners that are not `user:`.
