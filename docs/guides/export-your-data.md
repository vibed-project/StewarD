---
sidebar_position: 6
title: Export, forget and erase your data
---

# Export, forget and erase your data

How to take everything StewarD holds about you with you, as one JSON
file, how to check that file without a server, how to remove an entry
for good, and how to erase your whole account in shared mode.

## What the export contains

- every version of every entry, including deleted entries;
- your agents' keys (fingerprints only, never the key or its hash),
  grants, access requests and suggestions;
- your ledger, with every record's hash, and its head.

Restricted entries are in the file in plain text. Keep it as carefully
as the database itself.

Every export adds a record to your ledger. The record names no agent,
and the file you get already contains it, as the newest record.

## In the web UI

Open **Who read what** and choose **Export all my data**. The browser
downloads `steward-export-user-<time>.json`. The export shows up in the
records as **You · export**, and the agent list does not count it.

## At a terminal (local mode)

```sh
stewardd export --out steward-export.json
```

```
stewardd: wrote steward-export.json (entry versions: 1, ledger records: 3). It holds restricted entries in plain text; keep it like the database.
```

The file is created with mode 0600 and must not exist yet. Without
`--out`, the export goes to stdout. `--db` picks another database. The
file starts like this:

```json
{
  "format": "steward-export/1",
  "exported_at": "2026-12-13T15:28:37.023Z",
  "server_version": "dev",
  "mode": "local",
  "space": "user",
  "owner_id": "local",
  "entry_versions": [
    {
      "id": "01M9R08X0S1QPZK858W9F55KQF",
      "scope": "user",
      "category": "style",
      "key": "tone",
      "value": { "text": "Short answers, no emojis." },
      "version": 1
    }
  ],
  "grants": [],
  "keys": [],
  "access_requests": [],
  "proposals": [],
  "ledger": { "owner_id": "local", "events": [ ... ], "head": { "seq": 3, "hash": "6de16aae…" } },
  "imported_ledgers": []
}
```

(Entries are shortened here.)

## Check an export offline

```sh
stewardd ledger verify --file steward-export.json
```

```
OK: ledger of local, 3 records verified.
head seq 3
head hash 6de16aae0877f023c4f5e11dbf918df1cceabaf454fee09a666078a855986064
```

This needs neither a server nor a database, so anyone you give the
file to can run it. It checks every chain in the file the way
[Verify the ledger](verify-ledger.md) checks the database. It also
refuses a record with fields that StewarD did not write, and a head
that does not match the last record. `--json` prints the result per
chain. `--head-seq` and `--head-hash` compare against a head you
recorded earlier. The exit status is 1 if a chain is broken.

If someone changed a record in the file:

```
BROKEN ledger of local at seq 1: hash does not match the event's content (event modified)
0 records verified before the break.
```

## Over the API

`POST /v1/export` returns the file, with your session in shared mode
or the admin token in local mode. It is a `POST` because it adds a
ledger record.

```sh
curl -s -X POST -H "Authorization: Bearer $(cat ~/.local/share/steward/admin.token)" \
  -o steward-export.json http://127.0.0.1:7474/v1/export
```

## Org and team entries (shared mode)

Org admins find **Export the org entries** on the **Organization**
tab, and team admins **Export the team entries** on their team's tab
(also `POST /v1/org/export` and `POST /v1/teams/{team}/export`). These
files hold every version of the space's entries and no ledger, because
org and team entries have none. They add no ledger record.

An export does not remove anything from StewarD.

## Forget an entry

**Delete** hides an entry from your agents but keeps its history, so
the ledger can always show what a read delivered. **Forget** removes
the entry and every earlier version for good, together with any
suggestions about it (their text and the agent's reason can quote it).
Use it for something that should not be stored at all anymore.

The ledger keeps its records. A read that delivered the entry still
shows that it did, by id and version, but no longer its text:

```
01M9R0RTXS5JFHNCK05JYF1SJJ v1: text no longer stored (forgotten, or not readable for you)
```

Forgetting adds a **You · forget** record that names the entry and its
last version.

**In the web UI:** on **Profile**, choose **Forget** under the entry,
then **Forget for good**.

**At a terminal (local mode):** it asks you to type `forget`, and only
runs at a terminal, so an agent's shell tool cannot do it:

```
$ stewardd forget 01M9R0RTXVP6HMYA7Q03SRQ2PK
Entry 01M9R0RTXVP6HMYA7Q03SRQ2PK (style, user, live, 1 version(s)): "Short answers."
Forgetting removes it and every earlier version for good, with the suggestions that carry its text.
Ledger records that delivered it stay, without content. This cannot be undone.
Type forget to confirm: forget
Forgot entry 01M9R0RTXVP6HMYA7Q03SRQ2PK (1 version(s)). The ledger records it.
```

**Over the API:** `DELETE /v1/entries/{id}?version=N&forget=true`,
where `N` is the entry's current version. This also works for an entry
you deleted before, with the version its deletion created.

**Org and team entries:** their admins forget them in the same way, on
the **Organization** or team tab, or with `?forget=true` on the org
or team route. That adds no ledger record, as spaces have no ledger.

**Where the bytes go.** In local mode, SQLite overwrites the deleted
content in the database file and empties its write-ahead log right
away. If another process is reading the database at that moment, the
log is emptied at its next checkpoint instead; the API then answers
`"scrubbed": false`. In shared mode, Postgres keeps deleted rows until
its next VACUUM, and both keep them in backups made before. Copies
you exported earlier are yours to delete.

## Erase your account (shared mode)

On a shared StewarD you can remove your whole account: on **Who read
what**, under **Your data**, choose **Erase my account…**, type
`erase` and confirm. Your entries with every version, your agents and
their keys, grants, requests, suggestions and your ledger are deleted
in one go, and you are signed out. Org and team entries stay. If you
sign in again, you start with an empty account.

[Export](#in-the-web-ui) first if you want a copy. Over the
API: `POST /v1/me/erase` with the body `{"confirm": "<your owner_id>"}`
(`GET /v1/me` shows your `owner_id`).

The server keeps a line saying that your account was erased, when and
by whom, without content. As for forgetting, Postgres keeps deleted
rows until its next VACUUM, and backups until they expire.

In local mode there is no account to erase: stop `stewardd` and delete
its database folder (see [Data, backups and upgrades](../operations/data.md)).

Moving your data into another StewarD is planned for M5 and not
available yet.
