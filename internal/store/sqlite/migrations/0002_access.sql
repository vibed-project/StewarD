-- M2: client keys, grants, access requests, ledger decision.
-- See spec/access.md, ADR-0006 and ADR-0007.

-- NULL on M1 records (all deliveries), which keeps their hashes valid.
ALTER TABLE access_events ADD COLUMN decision TEXT
    CHECK (decision IS NULL OR decision IN ('delivered', 'pending', 'denied'));
ALTER TABLE access_events ADD COLUMN key_id TEXT;

CREATE TABLE client_keys (
    id           TEXT PRIMARY KEY,
    owner_id     TEXT NOT NULL,
    agent_id     TEXT NOT NULL,
    key_hash     TEXT NOT NULL UNIQUE,  -- lower hex SHA-256 of the key; the key is never stored
    fingerprint  TEXT NOT NULL,
    status       TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'revoked')),
    origin       TEXT NOT NULL CHECK (origin IN ('stdio', 'issued')),
    client       TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    approved_at  TEXT,
    revoked_at   TEXT,
    last_used_at TEXT
) STRICT;

CREATE INDEX client_keys_agent ON client_keys (owner_id, agent_id);

-- Grants are immutable apart from revoked_at; at most one unrevoked grant
-- per agent (an expired one is replaced by revoking it).
CREATE TABLE grants (
    id                 TEXT    PRIMARY KEY,
    owner_id           TEXT    NOT NULL,
    agent_id           TEXT    NOT NULL,
    categories         TEXT    NOT NULL,  -- JSON array
    scopes             TEXT    NOT NULL,  -- JSON array of scope patterns
    include_restricted INTEGER NOT NULL CHECK (include_restricted IN (0, 1)),
    expires_at         TEXT,
    created_at         TEXT    NOT NULL,
    revoked_at         TEXT
) STRICT;

CREATE UNIQUE INDEX grants_one_unrevoked
    ON grants (owner_id, agent_id) WHERE revoked_at IS NULL;

CREATE TRIGGER grants_immutable BEFORE UPDATE ON grants
WHEN NEW.id IS NOT OLD.id OR NEW.owner_id IS NOT OLD.owner_id OR NEW.agent_id IS NOT OLD.agent_id
  OR NEW.categories IS NOT OLD.categories OR NEW.scopes IS NOT OLD.scopes
  OR NEW.include_restricted IS NOT OLD.include_restricted OR NEW.expires_at IS NOT OLD.expires_at
  OR NEW.created_at IS NOT OLD.created_at OR OLD.revoked_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'grants are immutable; only revoked_at may be set, once');
END;

CREATE TRIGGER grants_no_delete BEFORE DELETE ON grants
BEGIN
    SELECT RAISE(ABORT, 'grants are kept; revoke instead');
END;

CREATE TABLE access_requests (
    id         TEXT PRIMARY KEY,
    owner_id   TEXT NOT NULL,
    agent_id   TEXT NOT NULL,
    key_id     TEXT NOT NULL REFERENCES client_keys (id),
    categories TEXT NOT NULL,  -- JSON array
    reason     TEXT NOT NULL,
    status     TEXT NOT NULL CHECK (status IN ('open', 'approved', 'rejected', 'superseded')),
    created_at TEXT NOT NULL,
    decided_at TEXT
) STRICT;

CREATE UNIQUE INDEX access_requests_one_open
    ON access_requests (owner_id, agent_id) WHERE status = 'open';
