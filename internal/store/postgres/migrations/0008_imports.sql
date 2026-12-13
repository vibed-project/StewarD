-- M5: import (ADR-0017, spec/export.md). Import records carry the head
-- of the chain they bring in, and imported chains are kept read-only;
-- only steward_erase_owner deletes them, as for the ledger (0007).
-- Equivalent to sqlite/migrations/0007_imports.sql.

ALTER TABLE access_events ADD COLUMN import_head text; -- JSON {owner_id, seq, hash}

CREATE TABLE imported_ledgers (
    id              text        PRIMARY KEY,
    owner_id        text        NOT NULL,  -- the owner that imported it
    position        integer     NOT NULL,  -- order within the owner, from 1
    source_owner_id text        NOT NULL,  -- the owner the events were written for
    imported_at     timestamptz NOT NULL,
    events          text        NOT NULL,  -- JSON array of events, as exported
    UNIQUE (owner_id, position)
);

CREATE FUNCTION steward_imported_readonly() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND steward_erasing(OLD.owner_id) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'imported_ledgers is read-only';
END
$$;

CREATE TRIGGER imported_ledgers_no_update BEFORE UPDATE ON imported_ledgers
    FOR EACH ROW EXECUTE FUNCTION steward_imported_readonly();

CREATE TRIGGER imported_ledgers_no_delete BEFORE DELETE ON imported_ledgers
    FOR EACH ROW EXECUTE FUNCTION steward_imported_readonly();

CREATE OR REPLACE FUNCTION steward_erase_owner(p_owner text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    IF p_owner IS NULL OR p_owner NOT LIKE 'user:%' THEN
        RAISE EXCEPTION 'only user owners can be erased, not %', p_owner;
    END IF;
    PERFORM set_config('steward.erase_owner', p_owner, true);
    DELETE FROM access_events WHERE owner_id = p_owner;
    DELETE FROM grants WHERE owner_id = p_owner;
    DELETE FROM imported_ledgers WHERE owner_id = p_owner;
    PERFORM set_config('steward.erase_owner', '', true);
END
$$;
