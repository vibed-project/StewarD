-- M8: encryption at rest (ADR-0020, spec/encryption.md). One data key per
-- owner, wrapped by a master key that is not in the database. Rows name the
-- data key that seals their content; NULL means plain text. Encryption is
-- on when org has a key.
-- Postgres only: SQLite databases are never encrypted by StewarD.

CREATE TABLE owner_keys (
    id         text        PRIMARY KEY,
    owner_id   text        NOT NULL UNIQUE,
    master_id  text        NOT NULL,  -- id of the master key, not the key
    wrapped    text        NOT NULL,
    created_at timestamptz NOT NULL
);

ALTER TABLE entries         ADD COLUMN enc_key text REFERENCES owner_keys (id);  -- value, schema
ALTER TABLE entry_versions  ADD COLUMN enc_key text REFERENCES owner_keys (id);  -- value, schema
ALTER TABLE proposals       ADD COLUMN enc_key text REFERENCES owner_keys (id);  -- draft, reason
ALTER TABLE access_requests ADD COLUMN enc_key text REFERENCES owner_keys (id);  -- reason
