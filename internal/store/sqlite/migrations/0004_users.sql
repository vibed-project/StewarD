-- M4: users, sessions and OIDC login states for shared mode.
-- See spec/shared-mode.md, ADR-0013 and ADR-0014. Local mode leaves them
-- empty; both drivers have the same schema.

CREATE TABLE users (
    owner_id      TEXT    PRIMARY KEY,
    issuer        TEXT    NOT NULL,
    subject       TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    team_id       TEXT,
    roles         TEXT    NOT NULL,  -- JSON array
    disabled      INTEGER NOT NULL CHECK (disabled IN (0, 1)),
    created_at    TEXT    NOT NULL,
    last_login_at TEXT    NOT NULL,
    UNIQUE (issuer, subject)
) STRICT;

CREATE TABLE sessions (
    id_hash      TEXT PRIMARY KEY,  -- SHA-256 of the cookie value
    owner_id     TEXT NOT NULL REFERENCES users (owner_id),
    created_at   TEXT NOT NULL,
    last_seen_at TEXT NOT NULL
) STRICT;

CREATE INDEX sessions_owner ON sessions (owner_id);

CREATE TABLE login_states (
    state_hash TEXT PRIMARY KEY,  -- SHA-256 of the state parameter
    nonce      TEXT NOT NULL,
    verifier   TEXT NOT NULL,
    created_at TEXT NOT NULL
) STRICT;
