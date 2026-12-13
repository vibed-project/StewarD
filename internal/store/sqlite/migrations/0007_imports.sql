-- M5: import (ADR-0017, spec/export.md). Import records carry the head
-- of the chain they bring in, and imported chains are kept read-only.
-- Equivalent to postgres/migrations/0008_imports.sql (Postgres has 0007
-- for erasing accounts, which SQLite does not do). Adding a column fires
-- no row triggers.

ALTER TABLE access_events ADD COLUMN import_head TEXT; -- JSON {owner_id, seq, hash}

CREATE TABLE imported_ledgers (
    id              TEXT    PRIMARY KEY,
    owner_id        TEXT    NOT NULL,  -- the owner that imported it
    position        INTEGER NOT NULL,  -- order within the owner, from 1
    source_owner_id TEXT    NOT NULL,  -- the owner the events were written for
    imported_at     TEXT    NOT NULL,
    events          TEXT    NOT NULL,  -- JSON array of events, as exported
    UNIQUE (owner_id, position)
);

CREATE TRIGGER imported_ledgers_no_update BEFORE UPDATE ON imported_ledgers
BEGIN
    SELECT RAISE(ABORT, 'imported_ledgers is read-only');
END;

CREATE TRIGGER imported_ledgers_no_delete BEFORE DELETE ON imported_ledgers
BEGIN
    SELECT RAISE(ABORT, 'imported_ledgers is read-only');
END;
