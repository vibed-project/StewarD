-- M9: a user may be in several teams (ADR-0023). Equivalent to
-- sqlite/migrations/0010_user_teams.sql.

CREATE TABLE user_teams (
    owner_id text NOT NULL REFERENCES users (owner_id) ON DELETE CASCADE,
    team_id  text NOT NULL,
    PRIMARY KEY (owner_id, team_id)
);

INSERT INTO user_teams (owner_id, team_id) SELECT owner_id, team_id FROM users WHERE team_id IS NOT NULL;
