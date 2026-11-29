-- M3: check records in the ledger, agent proposals.
-- See spec/ledger.md, spec/proposals.md, ADR-0011 and ADR-0012.

-- NULL on reads, so their canonical form and hashes are unchanged.
ALTER TABLE access_events ADD COLUMN kind TEXT CHECK (kind IS NULL OR kind = 'check');
ALTER TABLE access_events ADD COLUMN outcome TEXT CHECK (outcome IS NULL OR outcome IN ('pass', 'fail'));
ALTER TABLE access_events ADD COLUMN error_count INTEGER CHECK (error_count IS NULL OR error_count >= 0);

CREATE TABLE proposals (
    id              TEXT    PRIMARY KEY,
    owner_id        TEXT    NOT NULL,
    agent_id        TEXT    NOT NULL,
    key_id          TEXT    NOT NULL REFERENCES client_keys (id),
    kind            TEXT    NOT NULL CHECK (kind IN ('create', 'update', 'delete')),
    target_entry_id TEXT,
    target_version  INTEGER CHECK (target_version IS NULL OR target_version >= 1),
    draft           TEXT,   -- JSON entry content; NULL for delete
    reason          TEXT    NOT NULL,
    status          TEXT    NOT NULL CHECK (status IN ('pending', 'approved', 'rejected', 'superseded', 'stale')),
    created_at      TEXT    NOT NULL,
    decided_at      TEXT,
    result_entry_id TEXT,
    result_version  INTEGER,
    CHECK ((kind = 'create') = (target_entry_id IS NULL)),
    CHECK ((kind = 'delete') = (draft IS NULL))
) STRICT;

CREATE INDEX proposals_agent ON proposals (owner_id, agent_id, status);
