-- Option: a policy decision point (ADR-0022, spec/ledger.md). A read
-- records what the PDP withheld, as JSON [{category, scope, entries,
-- reason}]; NULL on every other record. Equivalent to
-- sqlite/migrations/0009_withheld.sql.

ALTER TABLE access_events ADD COLUMN withheld text;
