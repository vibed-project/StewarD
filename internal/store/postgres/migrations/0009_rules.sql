-- M7: approval rules (ADR-0019, spec/proposals.md). A rule approves an
-- agent's future proposals in advance; proposals record who decided them,
-- and an approval by a rule can be undone. Rules are kept like grants;
-- only steward_erase_owner deletes them (0007).
-- Equivalent to sqlite/migrations/0008_rules.sql.

CREATE TABLE rules (
    id         text        PRIMARY KEY,
    owner_id   text        NOT NULL,
    agent_id   text        NOT NULL,
    kinds      text        NOT NULL,  -- JSON array of create, update
    categories text        NOT NULL,  -- JSON array
    scopes     text        NOT NULL,  -- JSON array of agent, workspace:*, user
    daily_cap  integer     NOT NULL CHECK (daily_cap BETWEEN 1 AND 50),
    expires_at timestamptz,
    created_at timestamptz NOT NULL,
    revoked_at timestamptz
);

CREATE UNIQUE INDEX rules_one_unrevoked
    ON rules (owner_id, agent_id) WHERE revoked_at IS NULL;

CREATE FUNCTION steward_rules_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF steward_erasing(OLD.owner_id) THEN
            RETURN OLD;
        END IF;
        RAISE EXCEPTION 'rules are kept; revoke instead';
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.owner_id IS DISTINCT FROM OLD.owner_id
       OR NEW.agent_id IS DISTINCT FROM OLD.agent_id OR NEW.kinds IS DISTINCT FROM OLD.kinds
       OR NEW.categories IS DISTINCT FROM OLD.categories OR NEW.scopes IS DISTINCT FROM OLD.scopes
       OR NEW.daily_cap IS DISTINCT FROM OLD.daily_cap OR NEW.expires_at IS DISTINCT FROM OLD.expires_at
       OR NEW.created_at IS DISTINCT FROM OLD.created_at OR OLD.revoked_at IS NOT NULL THEN
        RAISE EXCEPTION 'rules are immutable; only revoked_at may be set, once';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER rules_immutable BEFORE UPDATE OR DELETE ON rules
    FOR EACH ROW EXECUTE FUNCTION steward_rules_immutable();

ALTER TABLE proposals DROP CONSTRAINT proposals_status_check;
ALTER TABLE proposals ADD CONSTRAINT proposals_status_check
    CHECK (status IN ('pending', 'approved', 'rejected', 'superseded', 'stale', 'undone'));
ALTER TABLE proposals ADD COLUMN decided_by text
    CHECK (decided_by IS NULL OR decided_by = 'user' OR decided_by LIKE 'rule:_%');

CREATE INDEX proposals_decided_by ON proposals (owner_id, decided_by, decided_at) WHERE decided_by IS NOT NULL;

CREATE OR REPLACE FUNCTION steward_erase_owner(p_owner text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    IF p_owner IS NULL OR p_owner NOT LIKE 'user:%' THEN
        RAISE EXCEPTION 'only user owners can be erased, not %', p_owner;
    END IF;
    PERFORM set_config('steward.erase_owner', p_owner, true);
    DELETE FROM access_events WHERE owner_id = p_owner;
    DELETE FROM grants WHERE owner_id = p_owner;
    DELETE FROM imported_ledgers WHERE owner_id = p_owner;
    DELETE FROM rules WHERE owner_id = p_owner;
    PERFORM set_config('steward.erase_owner', '', true);
END
$$;
