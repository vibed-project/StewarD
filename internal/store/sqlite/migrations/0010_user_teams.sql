-- M9: a user may be in several teams (ADR-0023). users.team_id stays for
-- one release, set only for a user in exactly one team.

CREATE TABLE user_teams (
    owner_id TEXT NOT NULL REFERENCES users (owner_id) ON DELETE CASCADE,
    team_id  TEXT NOT NULL,
    PRIMARY KEY (owner_id, team_id)
) STRICT;

INSERT INTO user_teams (owner_id, team_id) SELECT owner_id, team_id FROM users WHERE team_id IS NOT NULL;
