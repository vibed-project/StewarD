-- hiveD agent bindings (ADR-0015): client keys with origin 'hived' name
-- the hive, colony and agent of a run token and hold no secret. At most
-- one binding of a hiveD agent is not revoked, across all owners.
--
-- SQLite cannot change a CHECK constraint, so the table is rebuilt.
-- access_requests and proposals reference client_keys: the migration
-- runs with foreign keys off and checks them before it commits.

CREATE TABLE client_keys_new (
    id           TEXT PRIMARY KEY,
    owner_id     TEXT NOT NULL,
    agent_id     TEXT NOT NULL,
    key_hash     TEXT NOT NULL UNIQUE,  -- lower hex SHA-256 of the key; for a binding, of its identity
    fingerprint  TEXT NOT NULL,
    status       TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'revoked')),
    origin       TEXT NOT NULL CHECK (origin IN ('stdio', 'issued', 'hived')),
    client       TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    approved_at  TEXT,
    revoked_at   TEXT,
    last_used_at TEXT,
    hived_hive   TEXT,
    hived_colony TEXT,
    hived_agent  TEXT,
    CHECK ((origin = 'hived') = (hived_hive IS NOT NULL AND hived_colony IS NOT NULL AND hived_agent IS NOT NULL))
) STRICT;

INSERT INTO client_keys_new (id, owner_id, agent_id, key_hash, fingerprint, status, origin, client,
                             created_at, approved_at, revoked_at, last_used_at)
SELECT id, owner_id, agent_id, key_hash, fingerprint, status, origin, client,
       created_at, approved_at, revoked_at, last_used_at
FROM client_keys;

DROP TABLE client_keys;
ALTER TABLE client_keys_new RENAME TO client_keys;

CREATE INDEX client_keys_agent ON client_keys (owner_id, agent_id);
CREATE UNIQUE INDEX client_keys_hived_active ON client_keys (hived_hive, hived_colony, hived_agent)
    WHERE origin = 'hived' AND status <> 'revoked';
