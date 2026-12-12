-- M2: client keys, grants, access requests, ledger decision.
-- Equivalent to sqlite/migrations/0002_access.sql.

-- NULL on M1 records (all deliveries), which keeps their hashes valid.
ALTER TABLE access_events ADD COLUMN decision text
    CHECK (decision IS NULL OR decision IN ('delivered', 'pending', 'denied'));
ALTER TABLE access_events ADD COLUMN key_id text;

CREATE TABLE client_keys (
    id           text        PRIMARY KEY,
    owner_id     text        NOT NULL,
    agent_id     text        NOT NULL,
    key_hash     text        NOT NULL UNIQUE,  -- lower hex SHA-256 of the key; the key is never stored
    fingerprint  text        NOT NULL,
    status       text        NOT NULL CHECK (status IN ('pending', 'approved', 'revoked')),
    origin       text        NOT NULL CHECK (origin IN ('stdio', 'issued')),
    client       text        NOT NULL,
    created_at   timestamptz NOT NULL,
    approved_at  timestamptz,
    revoked_at   timestamptz,
    last_used_at timestamptz
);

CREATE INDEX client_keys_agent ON client_keys (owner_id, agent_id);

-- Grants are immutable apart from revoked_at; at most one unrevoked grant
-- per agent.
CREATE TABLE grants (
    id                 text        PRIMARY KEY,
    owner_id           text        NOT NULL,
    agent_id           text        NOT NULL,
    categories         text        NOT NULL,  -- JSON array
    scopes             text        NOT NULL,  -- JSON array of scope patterns
    include_restricted boolean     NOT NULL,
    expires_at         timestamptz,
    created_at         timestamptz NOT NULL,
    revoked_at         timestamptz
);

CREATE UNIQUE INDEX grants_one_unrevoked
    ON grants (owner_id, agent_id) WHERE revoked_at IS NULL;

CREATE FUNCTION steward_grants_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'grants are kept; revoke instead';
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.owner_id IS DISTINCT FROM OLD.owner_id
       OR NEW.agent_id IS DISTINCT FROM OLD.agent_id OR NEW.categories IS DISTINCT FROM OLD.categories
       OR NEW.scopes IS DISTINCT FROM OLD.scopes OR NEW.include_restricted IS DISTINCT FROM OLD.include_restricted
       OR NEW.expires_at IS DISTINCT FROM OLD.expires_at OR NEW.created_at IS DISTINCT FROM OLD.created_at
       OR OLD.revoked_at IS NOT NULL THEN
        RAISE EXCEPTION 'grants are immutable; only revoked_at may be set, once';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER grants_immutable BEFORE UPDATE ON grants
    FOR EACH ROW EXECUTE FUNCTION steward_grants_immutable();

CREATE TRIGGER grants_no_delete BEFORE DELETE ON grants
    FOR EACH ROW EXECUTE FUNCTION steward_grants_immutable();

CREATE TABLE access_requests (
    id         text        PRIMARY KEY,
    owner_id   text        NOT NULL,
    agent_id   text        NOT NULL,
    key_id     text        NOT NULL REFERENCES client_keys (id),
    categories text        NOT NULL,  -- JSON array
    reason     text        NOT NULL,
    status     text        NOT NULL CHECK (status IN ('open', 'approved', 'rejected', 'superseded')),
    created_at timestamptz NOT NULL,
    decided_at timestamptz
);

CREATE UNIQUE INDEX access_requests_one_open
    ON access_requests (owner_id, agent_id) WHERE status = 'open';
