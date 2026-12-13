-- M5: erase an account (ADR-0017, spec/export.md). Shared mode only, so
-- SQLite has no equivalent: local mode erases by deleting the database.
--
-- access_events and grants refuse every DELETE (0001, 0002). The one
-- exception is steward_erase_owner: it names the owner being erased in a
-- transaction-local setting, and the triggers let a delete through only
-- for rows of that owner while it is set.

CREATE TABLE erasures (
    id         bigserial   PRIMARY KEY,
    owner_id   text        NOT NULL,  -- user:<hash of issuer and subject>
    erased_at  timestamptz NOT NULL,
    erased_by  text        NOT NULL   -- the owner id that asked
);

CREATE INDEX erasures_owner ON erasures (owner_id);

CREATE OR REPLACE FUNCTION steward_erasing(p_owner text) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT p_owner <> '' AND p_owner = current_setting('steward.erase_owner', true)
$$;

CREATE OR REPLACE FUNCTION steward_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND steward_erasing(OLD.owner_id) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'access_events is append-only';
END
$$;

CREATE OR REPLACE FUNCTION steward_grants_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF steward_erasing(OLD.owner_id) THEN
            RETURN OLD;
        END IF;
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

-- steward_erase_owner deletes the owner's ledger and grants. The caller
-- deletes the owner's other rows in the same transaction.
CREATE FUNCTION steward_erase_owner(p_owner text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    IF p_owner IS NULL OR p_owner NOT LIKE 'user:%' THEN
        RAISE EXCEPTION 'only user owners can be erased, not %', p_owner;
    END IF;
    PERFORM set_config('steward.erase_owner', p_owner, true);
    DELETE FROM access_events WHERE owner_id = p_owner;
    DELETE FROM grants WHERE owner_id = p_owner;
    PERFORM set_config('steward.erase_owner', '', true);
END
$$;
