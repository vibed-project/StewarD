package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vibed-project/StewarD/internal/store"
)

const userColumns = `owner_id, issuer, subject, name, team_id, roles, disabled, created_at, last_login_at`

func (s *Store) GetUser(ctx context.Context, ownerID string) (store.User, error) {
	return s.reader().GetUser(ctx, ownerID)
}

func (s *Store) ListUsers(ctx context.Context) ([]store.User, error) {
	return s.reader().ListUsers(ctx)
}

func (s *Store) GetSession(ctx context.Context, idHash string) (store.Session, error) {
	return s.reader().GetSession(ctx, idHash)
}

func (s *Store) UpsertUser(ctx context.Context, u store.User) (out store.User, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.UpsertUser(ctx, u); return err })
	return out, err
}

func (s *Store) SetUserDisabled(ctx context.Context, ownerID string, disabled bool) (out store.User, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.SetUserDisabled(ctx, ownerID, disabled); return err })
	return out, err
}

func (s *Store) CreateSession(ctx context.Context, sess store.Session) error {
	return s.inTx(ctx, func(t *tx) error { return t.CreateSession(ctx, sess) })
}

func (s *Store) TouchSession(ctx context.Context, idHash string, at time.Time) error {
	return s.inTx(ctx, func(t *tx) error { return t.TouchSession(ctx, idHash, at) })
}

func (s *Store) DeleteSession(ctx context.Context, idHash string) error {
	return s.inTx(ctx, func(t *tx) error { return t.DeleteSession(ctx, idHash) })
}

func (s *Store) DeleteSessions(ctx context.Context, idleBefore, createdBefore time.Time) (n int, err error) {
	err = s.inTx(ctx, func(t *tx) error { n, err = t.DeleteSessions(ctx, idleBefore, createdBefore); return err })
	return n, err
}

func (s *Store) PutLoginState(ctx context.Context, st store.LoginState) error {
	return s.inTx(ctx, func(t *tx) error { return t.PutLoginState(ctx, st) })
}

func (s *Store) TakeLoginState(ctx context.Context, stateHash string) (out store.LoginState, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.TakeLoginState(ctx, stateHash); return err })
	return out, err
}

func (s *Store) DeleteLoginStates(ctx context.Context, before time.Time) (n int, err error) {
	err = s.inTx(ctx, func(t *tx) error { n, err = t.DeleteLoginStates(ctx, before); return err })
	return n, err
}

// ---- users

func (t *tx) GetUser(ctx context.Context, ownerID string) (store.User, error) {
	u, err := scanUser(t.q.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE owner_id = ?`, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return store.User{}, store.ErrNotFound
	}
	if err != nil {
		return store.User{}, err
	}
	teams, err := t.userTeams(ctx, ownerID)
	u.TeamIDs = teams[ownerID]
	if u.TeamIDs == nil {
		u.TeamIDs = []string{}
	}
	return u, err
}

// userTeams returns the teams of ownerID, or of every user for "",
// sorted (ADR-0023).
func (t *tx) userTeams(ctx context.Context, ownerID string) (map[string][]string, error) {
	q, args := `SELECT owner_id, team_id FROM user_teams ORDER BY owner_id, team_id`, []any{}
	if ownerID != "" {
		q, args = `SELECT owner_id, team_id FROM user_teams WHERE owner_id = ? ORDER BY team_id`, []any{ownerID}
	}
	rows, err := t.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: user teams: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var o, id string
		if err := rows.Scan(&o, &id); err != nil {
			return nil, err
		}
		out[o] = append(out[o], id)
	}
	return out, rows.Err()
}

func (t *tx) ListUsers(ctx context.Context) ([]store.User, error) {
	rows, err := t.q.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY last_login_at DESC, owner_id`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list users: %w", err)
	}
	defer rows.Close()
	out := []store.User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	teams, err := t.userTeams(ctx, "")
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].TeamIDs = teams[out[i].OwnerID]; out[i].TeamIDs == nil {
			out[i].TeamIDs = []string{}
		}
	}
	return out, nil
}

func (t *tx) UpsertUser(ctx context.Context, u store.User) (store.User, error) {
	if u.OwnerID == "" || u.Issuer == "" || u.Subject == "" || u.Name == "" {
		return store.User{}, errors.New("sqlite: upsert user: owner, issuer, subject and name are required")
	}
	if u.Roles == nil {
		u.Roles = []string{}
	}
	roles, _ := json.Marshal(u.Roles)
	now := formatTime(t.now())
	if _, err := t.q.ExecContext(ctx, `INSERT INTO users (`+userColumns+`) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT (owner_id) DO UPDATE SET issuer = excluded.issuer, subject = excluded.subject, name = excluded.name,
		    team_id = excluded.team_id, roles = excluded.roles, last_login_at = excluded.last_login_at`,
		u.OwnerID, u.Issuer, u.Subject, u.Name, nullIfEmpty(u.SoleTeam()), string(roles), now, now); err != nil {
		if isUniqueViolation(err) {
			return store.User{}, store.ErrDuplicateKey
		}
		return store.User{}, fmt.Errorf("sqlite: upsert user: %w", err)
	}
	// Teams are replaced as a set: leaving a team takes effect at login.
	if _, err := t.q.ExecContext(ctx, `DELETE FROM user_teams WHERE owner_id = ?`, u.OwnerID); err != nil {
		return store.User{}, fmt.Errorf("sqlite: upsert user teams: %w", err)
	}
	for _, id := range u.TeamIDs {
		if id == "" {
			return store.User{}, errors.New("sqlite: upsert user: empty team id")
		}
		if _, err := t.q.ExecContext(ctx, `INSERT INTO user_teams (owner_id, team_id) VALUES (?, ?) ON CONFLICT DO NOTHING`,
			u.OwnerID, id); err != nil {
			return store.User{}, fmt.Errorf("sqlite: upsert user teams: %w", err)
		}
	}
	return t.GetUser(ctx, u.OwnerID)
}

func (t *tx) SetUserDisabled(ctx context.Context, ownerID string, disabled bool) (store.User, error) {
	v := 0
	if disabled {
		v = 1
	}
	res, err := t.q.ExecContext(ctx, `UPDATE users SET disabled = ? WHERE owner_id = ?`, v, ownerID)
	if err != nil {
		return store.User{}, fmt.Errorf("sqlite: set user disabled: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.User{}, store.ErrNotFound
	}
	if disabled {
		if _, err := t.q.ExecContext(ctx, `DELETE FROM sessions WHERE owner_id = ?`, ownerID); err != nil {
			return store.User{}, fmt.Errorf("sqlite: end sessions: %w", err)
		}
	}
	return t.GetUser(ctx, ownerID)
}

func scanUser(r scanner) (store.User, error) {
	var (
		u                store.User
		team             sql.NullString // users.team_id, kept for one release; teams come from user_teams
		roles            string
		disabled         int
		created, lastLog string
	)
	if err := r.Scan(&u.OwnerID, &u.Issuer, &u.Subject, &u.Name, &team, &roles, &disabled, &created, &lastLog); err != nil {
		return store.User{}, err
	}
	u.Disabled = disabled == 1
	if err := json.Unmarshal([]byte(roles), &u.Roles); err != nil {
		return store.User{}, fmt.Errorf("sqlite: user %s roles: %w", u.OwnerID, err)
	}
	var err error
	if u.CreatedAt, err = parseTime(created); err != nil {
		return store.User{}, err
	}
	if u.LastLoginAt, err = parseTime(lastLog); err != nil {
		return store.User{}, err
	}
	return u, nil
}

// ---- sessions

func (t *tx) GetSession(ctx context.Context, idHash string) (store.Session, error) {
	var (
		s                 store.Session
		created, lastSeen string
	)
	err := t.q.QueryRowContext(ctx, `SELECT id_hash, owner_id, created_at, last_seen_at FROM sessions WHERE id_hash = ?`, idHash).
		Scan(&s.IDHash, &s.OwnerID, &created, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Session{}, store.ErrNotFound
	}
	if err != nil {
		return store.Session{}, err
	}
	if s.CreatedAt, err = parseTime(created); err != nil {
		return store.Session{}, err
	}
	if s.LastSeenAt, err = parseTime(lastSeen); err != nil {
		return store.Session{}, err
	}
	return s, nil
}

func (t *tx) CreateSession(ctx context.Context, s store.Session) error {
	if len(s.IDHash) != 64 || s.OwnerID == "" {
		return errors.New("sqlite: create session: id hash (64 hex) and owner are required")
	}
	if _, err := t.q.ExecContext(ctx, `INSERT INTO sessions (id_hash, owner_id, created_at, last_seen_at) VALUES (?, ?, ?, ?)`,
		s.IDHash, s.OwnerID, formatTime(s.CreatedAt), formatTime(s.LastSeenAt)); err != nil {
		if isUniqueViolation(err) {
			return store.ErrDuplicateKey
		}
		return fmt.Errorf("sqlite: create session: %w", err)
	}
	return nil
}

func (t *tx) TouchSession(ctx context.Context, idHash string, at time.Time) error {
	res, err := t.q.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id_hash = ?`, formatTime(at), idHash)
	if err != nil {
		return fmt.Errorf("sqlite: touch session: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *tx) DeleteSession(ctx context.Context, idHash string) error {
	if _, err := t.q.ExecContext(ctx, `DELETE FROM sessions WHERE id_hash = ?`, idHash); err != nil {
		return fmt.Errorf("sqlite: delete session: %w", err)
	}
	return nil
}

func (t *tx) DeleteSessions(ctx context.Context, idleBefore, createdBefore time.Time) (int, error) {
	res, err := t.q.ExecContext(ctx, `DELETE FROM sessions WHERE last_seen_at < ? OR created_at < ?`,
		formatTime(idleBefore), formatTime(createdBefore))
	if err != nil {
		return 0, fmt.Errorf("sqlite: delete sessions: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ---- login states

func (t *tx) PutLoginState(ctx context.Context, s store.LoginState) error {
	if len(s.StateHash) != 64 || s.Nonce == "" || s.Verifier == "" {
		return errors.New("sqlite: put login state: state hash (64 hex), nonce and verifier are required")
	}
	if _, err := t.q.ExecContext(ctx, `INSERT INTO login_states (state_hash, nonce, verifier, created_at) VALUES (?, ?, ?, ?)`,
		s.StateHash, s.Nonce, s.Verifier, formatTime(s.CreatedAt)); err != nil {
		if isUniqueViolation(err) {
			return store.ErrDuplicateKey
		}
		return fmt.Errorf("sqlite: put login state: %w", err)
	}
	return nil
}

func (t *tx) TakeLoginState(ctx context.Context, stateHash string) (store.LoginState, error) {
	var (
		s       store.LoginState
		created string
	)
	err := t.q.QueryRowContext(ctx, `SELECT state_hash, nonce, verifier, created_at FROM login_states WHERE state_hash = ?`, stateHash).
		Scan(&s.StateHash, &s.Nonce, &s.Verifier, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return store.LoginState{}, store.ErrNotFound
	}
	if err != nil {
		return store.LoginState{}, err
	}
	if s.CreatedAt, err = parseTime(created); err != nil {
		return store.LoginState{}, err
	}
	if _, err := t.q.ExecContext(ctx, `DELETE FROM login_states WHERE state_hash = ?`, stateHash); err != nil {
		return store.LoginState{}, fmt.Errorf("sqlite: take login state: %w", err)
	}
	return s, nil
}

func (t *tx) DeleteLoginStates(ctx context.Context, before time.Time) (int, error) {
	res, err := t.q.ExecContext(ctx, `DELETE FROM login_states WHERE created_at < ?`, formatTime(before))
	if err != nil {
		return 0, fmt.Errorf("sqlite: delete login states: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
