-- M7: approval rules (ADR-0019, spec/proposals.md). A rule approves an
-- agent's future proposals in advance; proposals record who decided them,
-- and an approval by a rule can be undone.
-- Equivalent to postgres/migrations/0009_rules.sql.
--
-- SQLite cannot change a CHECK constraint, so proposals is rebuilt. Its
-- key_id references client_keys: the migration runs with foreign keys off
-- and checks them before it commits.

CREATE TABLE rules (
    id         TEXT    PRIMARY KEY,
    owner_id   TEXT    NOT NULL,
    agent_id   TEXT    NOT NULL,
    kinds      TEXT    NOT NULL,  -- JSON array of create, update
    categories TEXT    NOT NULL,  -- JSON array
    scopes     TEXT    NOT NULL,  -- JSON array of agent, workspace:*, user
    daily_cap  INTEGER NOT NULL CHECK (daily_cap BETWEEN 1 AND 50),
    expires_at TEXT,
    created_at TEXT    NOT NULL,
    revoked_at TEXT
) STRICT;

CREATE UNIQUE INDEX rules_one_unrevoked
    ON rules (owner_id, agent_id) WHERE revoked_at IS NULL;

CREATE TRIGGER rules_immutable BEFORE UPDATE ON rules
WHEN NEW.id IS NOT OLD.id OR NEW.owner_id IS NOT OLD.owner_id OR NEW.agent_id IS NOT OLD.agent_id
  OR NEW.kinds IS NOT OLD.kinds OR NEW.categories IS NOT OLD.categories OR NEW.scopes IS NOT OLD.scopes
  OR NEW.daily_cap IS NOT OLD.daily_cap OR NEW.expires_at IS NOT OLD.expires_at
  OR NEW.created_at IS NOT OLD.created_at OR OLD.revoked_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'rules are immutable; only revoked_at may be set, once');
END;

CREATE TRIGGER rules_no_delete BEFORE DELETE ON rules
BEGIN
    SELECT RAISE(ABORT, 'rules are kept; revoke instead');
END;

CREATE TABLE proposals_new (
    id              TEXT    PRIMARY KEY,
    owner_id        TEXT    NOT NULL,
    agent_id        TEXT    NOT NULL,
    key_id          TEXT    NOT NULL REFERENCES client_keys (id),
    kind            TEXT    NOT NULL CHECK (kind IN ('create', 'update', 'delete')),
    target_entry_id TEXT,
    target_version  INTEGER CHECK (target_version IS NULL OR target_version >= 1),
    draft           TEXT,   -- JSON entry content; NULL for delete
    reason          TEXT    NOT NULL,
    status          TEXT    NOT NULL CHECK (status IN ('pending', 'approved', 'rejected', 'superseded', 'stale', 'undone')),
    created_at      TEXT    NOT NULL,
    decided_at      TEXT,
    result_entry_id TEXT,
    result_version  INTEGER,
    decided_by      TEXT    CHECK (decided_by IS NULL OR decided_by = 'user' OR decided_by LIKE 'rule:_%'),
    CHECK ((kind = 'create') = (target_entry_id IS NULL)),
    CHECK ((kind = 'delete') = (draft IS NULL))
) STRICT;

INSERT INTO proposals_new (id, owner_id, agent_id, key_id, kind, target_entry_id, target_version, draft, reason,
                           status, created_at, decided_at, result_entry_id, result_version)
SELECT id, owner_id, agent_id, key_id, kind, target_entry_id, target_version, draft, reason,
       status, created_at, decided_at, result_entry_id, result_version
FROM proposals;

DROP TABLE proposals;
ALTER TABLE proposals_new RENAME TO proposals;

CREATE INDEX proposals_agent ON proposals (owner_id, agent_id, status);
CREATE INDEX proposals_decided_by ON proposals (owner_id, decided_by, decided_at) WHERE decided_by IS NOT NULL;
