-- M5: owner events in the ledger (ADR-0017, spec/ledger.md). kind may
-- also be export, forget or import.
--
-- SQLite cannot change a CHECK constraint, so the table is rebuilt with
-- the same columns, rows, hashes and triggers. The implicit DELETE of
-- DROP TABLE fires no triggers. Nothing references access_events.

CREATE TABLE access_events_new (
    id                TEXT    PRIMARY KEY,
    owner_id          TEXT    NOT NULL,
    seq               INTEGER NOT NULL CHECK (seq >= 1),
    ts                TEXT    NOT NULL,
    agent_id          TEXT    NOT NULL,
    identity_verified INTEGER NOT NULL CHECK (identity_verified IN (0, 1)),
    client            TEXT    NOT NULL,
    session_id        TEXT    NOT NULL,
    workspace_id      TEXT    NOT NULL,
    purpose           TEXT    NOT NULL,
    entries           TEXT    NOT NULL,  -- JSON array of {id, version}
    grant_id          TEXT,
    prev_hash         TEXT    NOT NULL,
    hash              TEXT    NOT NULL,
    decision          TEXT    CHECK (decision IS NULL OR decision IN ('delivered', 'pending', 'denied')),
    key_id            TEXT,
    kind              TEXT    CHECK (kind IS NULL OR kind IN ('check', 'export', 'forget', 'import')),
    outcome           TEXT    CHECK (outcome IS NULL OR outcome IN ('pass', 'fail')),
    error_count       INTEGER CHECK (error_count IS NULL OR error_count >= 0),
    UNIQUE (owner_id, seq)
) STRICT;

INSERT INTO access_events_new (id, owner_id, seq, ts, agent_id, identity_verified, client, session_id,
                               workspace_id, purpose, entries, grant_id, prev_hash, hash,
                               decision, key_id, kind, outcome, error_count)
SELECT id, owner_id, seq, ts, agent_id, identity_verified, client, session_id,
       workspace_id, purpose, entries, grant_id, prev_hash, hash,
       decision, key_id, kind, outcome, error_count
FROM access_events;

DROP TABLE access_events;
ALTER TABLE access_events_new RENAME TO access_events;

CREATE TRIGGER access_events_no_update BEFORE UPDATE ON access_events
BEGIN
    SELECT RAISE(ABORT, 'access_events is append-only');
END;

CREATE TRIGGER access_events_no_delete BEFORE DELETE ON access_events
BEGIN
    SELECT RAISE(ABORT, 'access_events is append-only');
END;
