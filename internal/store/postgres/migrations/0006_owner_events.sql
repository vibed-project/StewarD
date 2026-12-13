-- M5: owner events in the ledger (ADR-0017, spec/ledger.md). kind may
-- also be export, forget or import. Equivalent to
-- sqlite/migrations/0006_owner_events.sql; changing a constraint fires
-- no row triggers.

ALTER TABLE access_events DROP CONSTRAINT access_events_kind_check;
ALTER TABLE access_events ADD CONSTRAINT access_events_kind_check
    CHECK (kind IS NULL OR kind IN ('check', 'export', 'forget', 'import'));
