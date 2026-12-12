-- M4: users, sessions and OIDC login states for shared mode.
-- Equivalent to sqlite/migrations/0004_users.sql.

CREATE TABLE users (
    owner_id      text        PRIMARY KEY,
    issuer        text        NOT NULL,
    subject       text        NOT NULL,
    name          text        NOT NULL,
    team_id       text,
    roles         text        NOT NULL,  -- JSON array
    disabled      boolean     NOT NULL,
    created_at    timestamptz NOT NULL,
    last_login_at timestamptz NOT NULL,
    UNIQUE (issuer, subject)
);

CREATE TABLE sessions (
    id_hash      text        PRIMARY KEY,  -- SHA-256 of the cookie value
    owner_id     text        NOT NULL REFERENCES users (owner_id),
    created_at   timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL
);

CREATE INDEX sessions_owner ON sessions (owner_id);

CREATE TABLE login_states (
    state_hash text        PRIMARY KEY,  -- SHA-256 of the state parameter
    nonce      text        NOT NULL,
    verifier   text        NOT NULL,
    created_at timestamptz NOT NULL
);
