# ADR-0016: Postgres driver for shared mode

## Status
Accepted (2026-12-12). Implements the storage part of
[ADR-0001](ADR-0001-stack.md) for M4.

## Context
ADR-0001 put storage behind repository interfaces in `internal/store`,
with SQLite for local mode and Postgres for the shared service. The
interfaces assume one write transaction at a time (`InTx`), and the
ledger must never fork (ADR-0004).

## Decision
- **Driver:** `internal/store/postgres` with `jackc/pgx/v5`. It
  implements `store.Store` exactly; nothing above `internal/store`
  imports a driver.
- **Schema:** its own embedded migrations, numbered like the SQLite ones
  and kept equivalent: same tables, columns, constraints and partial
  unique indexes, in the Postgres dialect (`timestamptz`, `jsonb` for
  values and schemas, `boolean`). `serve` applies pending migrations at
  start under a session advisory lock, so several replicas can start at
  once.
- **Transactions:** `READ COMMITTED`. Version checks and state
  transitions lock their row (`SELECT … FOR UPDATE`).
- **Ledger:** an append takes `pg_advisory_xact_lock` on a hash of the
  owner, reads the head and inserts in the same transaction, so appends
  for one owner are serialized and the chain cannot fork. Hashes are
  computed in Go exactly as for SQLite (JCS, ADR-0004), so a chain
  verifies the same on both drivers.
- **One test suite for both drivers:** `internal/store/storetest` holds
  the driver-neutral tests, including concurrent ledger appends. It runs
  against SQLite in `make check` and against Postgres in a podman
  container in `make test-pg`.
- **Connection:** the URL comes from an environment variable or a file
  named in the config, never from a flag (no secrets in process lists).

## Options considered
- *`SERIALIZABLE` everywhere.* Correct, but every conflict becomes a
  retry the callers do not expect. Row and advisory locks give the same
  guarantees for the operations StewarD has.
- *An ORM or a query builder.* Two small drivers with plain SQL are
  easier to review than a generated layer.
- *A shared SQL file for both drivers.* The dialects differ in types and
  triggers; equivalence is checked by the shared test suite instead.

## Consequences
- Every store change from now on lands in both drivers and the shared
  suite in the same commit.
- `make test-pg` needs podman and a Postgres image; `make check` stays
  runnable without it.
