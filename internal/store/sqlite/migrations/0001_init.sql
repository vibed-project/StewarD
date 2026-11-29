-- M1 schema. See spec/profile.schema.json and spec/ledger.md.

CREATE TABLE entries (
    id          TEXT    PRIMARY KEY,
    owner_id    TEXT    NOT NULL,
    scope       TEXT    NOT NULL,
    category    TEXT    NOT NULL,
    key         TEXT    NOT NULL DEFAULT '',
    value       TEXT    NOT NULL,  -- JSON object
    schema      TEXT,              -- JSON, always NULL in M1
    sensitivity TEXT    NOT NULL,
    source      TEXT    NOT NULL,
    version     INTEGER NOT NULL,
    created_at  TEXT    NOT NULL,
    updated_at  TEXT    NOT NULL,
    deleted_at  TEXT
) STRICT;

-- One live keyed entry per (owner, scope, category, key).
CREATE UNIQUE INDEX entries_merge_key
    ON entries (owner_id, scope, category, key)
    WHERE key <> '' AND deleted_at IS NULL;

CREATE INDEX entries_owner ON entries (owner_id, id);

-- Every version of every entry, so a ledger record {id, version} can be
-- shown with the content that was delivered. Hard delete (M5) removes rows.
CREATE TABLE entry_versions (
    entry_id    TEXT    NOT NULL,
    version     INTEGER NOT NULL,
    owner_id    TEXT    NOT NULL,
    scope       TEXT    NOT NULL,
    category    TEXT    NOT NULL,
    key         TEXT    NOT NULL,
    value       TEXT    NOT NULL,
    schema      TEXT,
    sensitivity TEXT    NOT NULL,
    source      TEXT    NOT NULL,
    created_at  TEXT    NOT NULL,
    updated_at  TEXT    NOT NULL,
    deleted_at  TEXT,
    PRIMARY KEY (entry_id, version)
) STRICT;

-- Append-only ledger, one hash chain per owner (ADR-0004).
CREATE TABLE access_events (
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
    UNIQUE (owner_id, seq)
) STRICT;

CREATE TRIGGER access_events_no_update BEFORE UPDATE ON access_events
BEGIN
    SELECT RAISE(ABORT, 'access_events is append-only');
END;

CREATE TRIGGER access_events_no_delete BEFORE DELETE ON access_events
BEGIN
    SELECT RAISE(ABORT, 'access_events is append-only');
END;
