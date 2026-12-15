# Encryption at rest

Normative source: [ADR-0020](../docs/adr/ADR-0020-encryption-at-rest.md).
Status: M8, in progress. The Postgres driver seals, opens and checks the
keys; the configuration, the pass and changing the master key are not
implemented yet, so encryption cannot be turned on.

Shared mode (Postgres) only. SQLite databases are never encrypted by
StewarD.

## Configuration

```yaml
encryption:                       # optional; absent means plain text
  key_file: /etc/steward/encryption/key
  additional_key_files: []        # other master keys to accept
```

- A key file holds one master key: 32 random bytes in standard base64
  with padding, optionally followed by a newline. Anything else is an
  error that names the file and not its content.
- `key_file` is the **primary** key; it wraps new data keys.
  `additional_key_files` are only used to unwrap.
- The same key twice is an error. So is `encryption` with `mode: local`.

A master key's **id** is the first 16 lower-hex characters of
SHA-256(`"steward-master-key/1\n"` + the 32 key bytes). Logs and errors
name keys by id.

## What is encrypted

| Record | Encrypted | `kind` | `id` |
|---|---|---|---|
| Entry, current state and every version | `value`, `schema` | `entry` | the entry id |
| Proposal | `draft`, `reason` | `proposal` | the proposal id |
| Access request | `reason` | `access_request` | the request id |

Everything else is plain, including merge keys, agent and user names,
and the ledger with imported ledgers. A column that is NULL stays NULL.

## Data keys

Table `owner_keys`, one row per owner that has encrypted content, and
always one for `org`:

| Column | Notes |
|---|---|
| id | ULID |
| owner_id | unique |
| master_id | id of the master key that wraps it |
| wrapped | the sealed data key |
| created_at | |

- A data key is 32 random bytes. It is created in the transaction that
  first writes encrypted content for the owner, under the owner lock.
- `entries`, `entry_versions`, `proposals` and `access_requests` have a
  nullable column `enc_key` referencing `owner_keys.id`. It covers every
  encrypted column of the row; NULL means the row is plain text.
- Data keys are read from the database in each transaction and not kept
  between transactions.
- Erasing an account deletes the owner's row.

## Sealing

AES-256-GCM with a random 12-byte nonce. The stored text is the standard
base64 of nonce, ciphertext and 16-byte tag, in that order.

The additional data is these fields joined by `"\n"`:

| Sealing | Additional data |
|---|---|
| A column | `steward-seal/1`, owner id, `kind`, `id`, column name |
| A data key (by a master key) | `steward-wrap/1`, owner id, `owner_keys.id`, `master_id` |

The version of an entry is not part of it: rows move from `entries` to
`entry_versions` unchanged. Putting an older version of the same entry
back in place is therefore not detected.

## Encryption on

Encryption is **on** for a database when `owner_keys` has a row for
`org`. Nothing turns it off.

`stewardd serve` in shared mode, after migrations and before it listens:

| Encryption | `encryption` configured | Result |
|---|---|---|
| off | no | Serves, and logs a warning that profiles are stored as plain text |
| off | yes | Creates the data key of `org`, which turns it on, then makes the pass below |
| on | no | Exits: the database is encrypted and needs a key |
| on | yes | Exits if any `master_id` is none of the configured keys (naming the missing ids) or the data key of `org` does not unwrap. Otherwise makes the pass below |

These errors are told apart from a database that cannot be reached.

**The pass**, one transaction per owner under the owner lock:

1. Seal every plain row of the four tables, in place. Versions,
   timestamps and the ledger do not change.
2. Rewrap the owner's data key if its `master_id` is not the primary
   key's.

It can be interrupted and repeated, and several replicas may run it at
once. A failure before listening ends the start. It repeats every 10
minutes with the other housekeeping, where a failure is logged; this
catches what an older replica wrote during a rollout.

## Reading and writing

- With a key configured, every write of an encrypted column is sealed.
- Without one, a write first checks, under the owner lock, that
  encryption is off, and fails otherwise. This covers a process that
  was already running when encryption was turned on.
- A row that cannot be decrypted (missing key, wrong key, changed
  ciphertext) fails the whole operation. It is never skipped. The log
  names the record's kind and id; the caller gets the usual 500 or tool
  error without details.
- API, MCP, export and ledger output are the same with and without
  encryption.

## Changing the master key

Each step is a rollout to every replica:

1. Add the new key to `additional_key_files`.
2. Make the new key `key_file` and move the old one to
   `additional_key_files`. The pass rewraps the data keys.
3. Remove the old key. A start that still finds a data key wrapped by it
   exits and names its id; put the key back and let the pass finish.

The order matters: every running replica can unwrap what any other
writes. Keep the old key as long as you keep database backups from
before the change; they need it.
