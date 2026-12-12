-- M1 schema, equivalent to sqlite/migrations/0001_init.sql (ADR-0016).
-- JSON is stored as text, exactly as written, so both drivers return the
-- same bytes. Timestamps are written with millisecond precision.

CREATE TABLE entries (
    id          text        PRIMARY KEY,
    owner_id    text        NOT NULL,
    scope       text        NOT NULL,
    category    text        NOT NULL,
    key         text        NOT NULL DEFAULT '',
    value       text        NOT NULL,  -- JSON object
    schema      text,                  -- JSON, NULL for free text
    sensitivity text        NOT NULL,
    source      text        NOT NULL,
    version     integer     NOT NULL,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    deleted_at  timestamptz
);

-- One live keyed entry per (owner, scope, category, key).
CREATE UNIQUE INDEX entries_merge_key
    ON entries (owner_id, scope, category, key)
    WHERE key <> '' AND deleted_at IS NULL;

CREATE INDEX entries_owner ON entries (owner_id, id);

-- Every version of every entry (see the SQLite migration).
CREATE TABLE entry_versions (
    entry_id    text        NOT NULL,
    version     integer     NOT NULL,
    owner_id    text        NOT NULL,
    scope       text        NOT NULL,
    category    text        NOT NULL,
    key         text        NOT NULL,
    value       text        NOT NULL,
    schema      text,
    sensitivity text        NOT NULL,
    source      text        NOT NULL,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    deleted_at  timestamptz,
    PRIMARY KEY (entry_id, version)
);

-- Append-only ledger, one hash chain per owner (ADR-0004).
CREATE TABLE access_events (
    id                text        PRIMARY KEY,
    owner_id          text        NOT NULL,
    seq               bigint      NOT NULL CHECK (seq >= 1),
    ts                timestamptz NOT NULL,
    agent_id          text        NOT NULL,
    identity_verified boolean     NOT NULL,
    client            text        NOT NULL,
    session_id        text        NOT NULL,
    workspace_id      text        NOT NULL,
    purpose           text        NOT NULL,
    entries           text        NOT NULL,  -- JSON array of {id, version}
    grant_id          text,
    prev_hash         text        NOT NULL,
    hash              text        NOT NULL,
    UNIQUE (owner_id, seq)
);

CREATE FUNCTION steward_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'access_events is append-only';
END
$$;

CREATE TRIGGER access_events_no_update BEFORE UPDATE ON access_events
    FOR EACH ROW EXECUTE FUNCTION steward_append_only();

CREATE TRIGGER access_events_no_delete BEFORE DELETE ON access_events
    FOR EACH ROW EXECUTE FUNCTION steward_append_only();
