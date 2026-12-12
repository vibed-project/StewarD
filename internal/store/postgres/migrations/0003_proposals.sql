-- M3: check records in the ledger, agent proposals.
-- Equivalent to sqlite/migrations/0003_proposals.sql.

-- NULL on reads, so their canonical form and hashes are unchanged.
ALTER TABLE access_events ADD COLUMN kind text CHECK (kind IS NULL OR kind = 'check');
ALTER TABLE access_events ADD COLUMN outcome text CHECK (outcome IS NULL OR outcome IN ('pass', 'fail'));
ALTER TABLE access_events ADD COLUMN error_count integer CHECK (error_count IS NULL OR error_count >= 0);

CREATE TABLE proposals (
    id              text        PRIMARY KEY,
    owner_id        text        NOT NULL,
    agent_id        text        NOT NULL,
    key_id          text        NOT NULL REFERENCES client_keys (id),
    kind            text        NOT NULL CHECK (kind IN ('create', 'update', 'delete')),
    target_entry_id text,
    target_version  integer     CHECK (target_version IS NULL OR target_version >= 1),
    draft           text,       -- JSON entry content; NULL for delete
    reason          text        NOT NULL,
    status          text        NOT NULL CHECK (status IN ('pending', 'approved', 'rejected', 'superseded', 'stale')),
    created_at      timestamptz NOT NULL,
    decided_at      timestamptz,
    result_entry_id text,
    result_version  integer,
    CHECK ((kind = 'create') = (target_entry_id IS NULL)),
    CHECK ((kind = 'delete') = (draft IS NULL))
);

CREATE INDEX proposals_agent ON proposals (owner_id, agent_id, status);
