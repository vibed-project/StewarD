package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

const (
	keyColumns     = `id, owner_id, agent_id, key_hash, fingerprint, status, origin, client, created_at, approved_at, revoked_at, last_used_at, hived_hive, hived_colony, hived_agent`
	grantColumns   = `id, owner_id, agent_id, categories, scopes, include_restricted, expires_at, created_at, revoked_at`
	requestColumns = `id, owner_id, agent_id, key_id, categories, reason, status, created_at, decided_at`
)

// ---- Store methods: reads go straight to the pool, writes get their own tx.

func (s *Store) GetKey(ctx context.Context, ownerID, id string) (store.ClientKey, error) {
	return s.reader().GetKey(ctx, ownerID, id)
}

func (s *Store) GetKeyByHash(ctx context.Context, ownerID, keyHash string) (store.ClientKey, error) {
	return s.reader().GetKeyByHash(ctx, ownerID, keyHash)
}

func (s *Store) FindKeyByHash(ctx context.Context, keyHash string) (store.ClientKey, error) {
	return s.reader().FindKeyByHash(ctx, keyHash)
}

func (s *Store) ListBindings(ctx context.Context, a store.HivedAgent) ([]store.ClientKey, error) {
	return s.reader().ListBindings(ctx, a)
}

func (s *Store) ListKeys(ctx context.Context, ownerID, agentID string) ([]store.ClientKey, error) {
	return s.reader().ListKeys(ctx, ownerID, agentID)
}

func (s *Store) GetGrant(ctx context.Context, ownerID, id string) (grants.Grant, error) {
	return s.reader().GetGrant(ctx, ownerID, id)
}

func (s *Store) CurrentGrant(ctx context.Context, ownerID, agentID string) (*grants.Grant, error) {
	return s.reader().CurrentGrant(ctx, ownerID, agentID)
}

func (s *Store) ListGrants(ctx context.Context, ownerID, agentID string) ([]grants.Grant, error) {
	return s.reader().ListGrants(ctx, ownerID, agentID)
}

func (s *Store) GetRequest(ctx context.Context, ownerID, id string) (store.AccessRequest, error) {
	return s.reader().GetRequest(ctx, ownerID, id)
}

func (s *Store) ListRequests(ctx context.Context, ownerID string, status store.RequestStatus) ([]store.AccessRequest, error) {
	return s.reader().ListRequests(ctx, ownerID, status)
}

func (s *Store) CreateKey(ctx context.Context, ownerID string, k store.ClientKey) (out store.ClientKey, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.CreateKey(ctx, ownerID, k); return err })
	return out, err
}

func (s *Store) ApproveKey(ctx context.Context, ownerID, id string) (out store.ClientKey, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.ApproveKey(ctx, ownerID, id); return err })
	return out, err
}

func (s *Store) RevokeKey(ctx context.Context, ownerID, id string) (out store.ClientKey, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.RevokeKey(ctx, ownerID, id); return err })
	return out, err
}

func (s *Store) TouchKey(ctx context.Context, ownerID, id, client string) error {
	return s.inTx(ctx, func(t *tx) error { return t.TouchKey(ctx, ownerID, id, client) })
}

func (s *Store) ReplaceGrant(ctx context.Context, g grants.Grant) (out grants.Grant, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.ReplaceGrant(ctx, g); return err })
	return out, err
}

func (s *Store) RevokeGrant(ctx context.Context, ownerID, id string) (out grants.Grant, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.RevokeGrant(ctx, ownerID, id); return err })
	return out, err
}

func (s *Store) CreateRequest(ctx context.Context, ownerID string, r store.AccessRequest) (out store.AccessRequest, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.CreateRequest(ctx, ownerID, r); return err })
	return out, err
}

func (s *Store) DecideRequest(ctx context.Context, ownerID, id string, to store.RequestStatus) (out store.AccessRequest, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.DecideRequest(ctx, ownerID, id, to); return err })
	return out, err
}

// ---- client keys

func (t *tx) GetKey(ctx context.Context, ownerID, id string) (store.ClientKey, error) {
	return t.oneKey(ctx, `id = ?`, ownerID, id)
}

func (t *tx) GetKeyByHash(ctx context.Context, ownerID, keyHash string) (store.ClientKey, error) {
	return t.oneKey(ctx, `key_hash = ?`, ownerID, keyHash)
}

func (t *tx) FindKeyByHash(ctx context.Context, keyHash string) (store.ClientKey, error) {
	k, err := scanKey(t.q.QueryRowContext(ctx, `SELECT `+keyColumns+` FROM client_keys WHERE key_hash = ?`, keyHash))
	if errors.Is(err, sql.ErrNoRows) {
		return store.ClientKey{}, store.ErrNotFound
	}
	return k, err
}

func (t *tx) ListBindings(ctx context.Context, a store.HivedAgent) ([]store.ClientKey, error) {
	rows, err := t.q.QueryContext(ctx, `SELECT `+keyColumns+` FROM client_keys
		WHERE origin = 'hived' AND hived_hive = ? AND hived_colony = ? AND hived_agent = ?
		ORDER BY status = 'revoked', created_at DESC, id DESC`, a.Hive, a.Colony, a.Agent)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list bindings: %w", err)
	}
	defer rows.Close()
	out := []store.ClientKey{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (t *tx) oneKey(ctx context.Context, cond, ownerID, arg string) (store.ClientKey, error) {
	k, err := scanKey(t.q.QueryRowContext(ctx, `SELECT `+keyColumns+` FROM client_keys WHERE owner_id = ? AND `+cond, ownerID, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return store.ClientKey{}, store.ErrNotFound
	}
	return k, err
}

func (t *tx) ListKeys(ctx context.Context, ownerID, agentID string) ([]store.ClientKey, error) {
	query, args := `SELECT `+keyColumns+` FROM client_keys WHERE owner_id = ?`, []any{ownerID}
	if agentID != "" {
		query += ` AND agent_id = ?`
		args = append(args, agentID)
	}
	rows, err := t.q.QueryContext(ctx, query+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list keys: %w", err)
	}
	defer rows.Close()
	out := []store.ClientKey{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (t *tx) CreateKey(ctx context.Context, ownerID string, k store.ClientKey) (store.ClientKey, error) {
	if !profile.ValidID(k.AgentID) {
		return store.ClientKey{}, fmt.Errorf("sqlite: create key: agent id %q is malformed", k.AgentID)
	}
	if (k.Origin == store.KeyOriginHived) != (k.Hived != nil) ||
		k.Hived != nil && (!profile.ValidID(k.Hived.Hive) || !profile.ValidID(k.Hived.Colony) || !profile.ValidID(k.Hived.Agent)) {
		return store.ClientKey{}, fmt.Errorf("%s: create key: a hived binding needs a valid hive, colony and agent, and only it", "sqlite")
	}
	if len(k.KeyHash) != 64 || len(k.Fingerprint) != 16 {
		return store.ClientKey{}, errors.New("sqlite: create key: key_hash must be 64 and fingerprint 16 hex characters")
	}
	now := t.now().UTC().Truncate(time.Millisecond)
	k.ID, k.OwnerID, k.CreatedAt = ulid.Make().String(), ownerID, now
	k.ApprovedAt, k.RevokedAt, k.LastUsedAt = nil, nil, nil
	switch k.Status {
	case store.KeyPending:
	case store.KeyApproved:
		k.ApprovedAt = &now
	default:
		return store.ClientKey{}, fmt.Errorf("sqlite: create key: status %q must be pending or approved", k.Status)
	}
	if _, err := t.q.ExecContext(ctx, `INSERT INTO client_keys (`+keyColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.OwnerID, k.AgentID, k.KeyHash, k.Fingerprint, string(k.Status), string(k.Origin), k.Client,
		formatTime(now), optTime(k.ApprovedAt), nil, nil, hivedArgs(k.Hived)[0], hivedArgs(k.Hived)[1], hivedArgs(k.Hived)[2]); err != nil {
		if isUniqueViolation(err) {
			return store.ClientKey{}, store.ErrDuplicateKey
		}
		return store.ClientKey{}, fmt.Errorf("sqlite: create key: %w", err)
	}
	return k, nil
}

func (t *tx) ApproveKey(ctx context.Context, ownerID, id string) (store.ClientKey, error) {
	return t.moveKey(ctx, ownerID, id, `status = 'approved', approved_at = ?`, store.KeyPending)
}

func (t *tx) RevokeKey(ctx context.Context, ownerID, id string) (store.ClientKey, error) {
	return t.moveKey(ctx, ownerID, id, `status = 'revoked', revoked_at = ?`, store.KeyPending, store.KeyApproved)
}

// moveKey applies set (whose one placeholder is now) if the key is in one
// of the from states.
func (t *tx) moveKey(ctx context.Context, ownerID, id, set string, from ...store.KeyStatus) (store.ClientKey, error) {
	k, err := t.GetKey(ctx, ownerID, id)
	if err != nil {
		return store.ClientKey{}, err
	}
	allowed := false
	for _, f := range from {
		allowed = allowed || k.Status == f
	}
	if !allowed {
		return store.ClientKey{}, fmt.Errorf("%w: key %s is %s", store.ErrInvalidState, id, k.Status)
	}
	if _, err := t.q.ExecContext(ctx, `UPDATE client_keys SET `+set+` WHERE owner_id = ? AND id = ?`,
		formatTime(t.now()), ownerID, id); err != nil {
		return store.ClientKey{}, fmt.Errorf("sqlite: update key: %w", err)
	}
	return t.GetKey(ctx, ownerID, id)
}

func (t *tx) TouchKey(ctx context.Context, ownerID, id, client string) error {
	res, err := t.q.ExecContext(ctx, `UPDATE client_keys SET last_used_at = ?, client = CASE WHEN ? = '' THEN client ELSE ? END
		WHERE owner_id = ? AND id = ?`, formatTime(t.now()), client, client, ownerID, id)
	if err != nil {
		return fmt.Errorf("sqlite: touch key: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func scanKey(r scanner) (store.ClientKey, error) {
	var (
		k                      store.ClientKey
		status, origin         string
		created                string
		approved, revoked, use sql.NullString
		hive, colony, agent    sql.NullString
	)
	if err := r.Scan(&k.ID, &k.OwnerID, &k.AgentID, &k.KeyHash, &k.Fingerprint, &status, &origin, &k.Client,
		&created, &approved, &revoked, &use, &hive, &colony, &agent); err != nil {
		return store.ClientKey{}, err
	}
	if hive.Valid {
		k.Hived = &store.HivedAgent{Hive: hive.String, Colony: colony.String, Agent: agent.String}
	}
	k.Status, k.Origin = store.KeyStatus(status), store.KeyOrigin(origin)
	var err error
	if k.CreatedAt, err = parseTime(created); err != nil {
		return store.ClientKey{}, err
	}
	for _, f := range []struct {
		src sql.NullString
		dst **time.Time
	}{{approved, &k.ApprovedAt}, {revoked, &k.RevokedAt}, {use, &k.LastUsedAt}} {
		if *f.dst, err = parseOpt(f.src); err != nil {
			return store.ClientKey{}, err
		}
	}
	return k, nil
}

// ---- grants

func (t *tx) GetGrant(ctx context.Context, ownerID, id string) (grants.Grant, error) {
	g, err := scanGrant(t.q.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM grants WHERE owner_id = ? AND id = ?`, ownerID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return grants.Grant{}, store.ErrNotFound
	}
	return g, err
}

func (t *tx) CurrentGrant(ctx context.Context, ownerID, agentID string) (*grants.Grant, error) {
	g, err := scanGrant(t.q.QueryRowContext(ctx,
		`SELECT `+grantColumns+` FROM grants WHERE owner_id = ? AND agent_id = ? AND revoked_at IS NULL`, ownerID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (t *tx) ListGrants(ctx context.Context, ownerID, agentID string) ([]grants.Grant, error) {
	query, args := `SELECT `+grantColumns+` FROM grants WHERE owner_id = ?`, []any{ownerID}
	if agentID != "" {
		query += ` AND agent_id = ?`
		args = append(args, agentID)
	}
	rows, err := t.q.QueryContext(ctx, query+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list grants: %w", err)
	}
	defer rows.Close()
	out := []grants.Grant{}
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (t *tx) ReplaceGrant(ctx context.Context, g grants.Grant) (grants.Grant, error) {
	if err := g.Validate(); err != nil {
		return grants.Grant{}, err
	}
	if g.RevokedAt != nil {
		return grants.Grant{}, errors.New("sqlite: replace grant: the new grant is already revoked")
	}
	if _, err := t.q.ExecContext(ctx, `UPDATE grants SET revoked_at = ? WHERE owner_id = ? AND agent_id = ? AND revoked_at IS NULL`,
		formatTime(t.now()), g.OwnerID, g.AgentID); err != nil {
		return grants.Grant{}, fmt.Errorf("sqlite: revoke previous grant: %w", err)
	}
	cats, _ := json.Marshal(g.Categories)
	scopes, _ := json.Marshal(g.Scopes)
	incl := 0
	if g.IncludeRestricted {
		incl = 1
	}
	if _, err := t.q.ExecContext(ctx, `INSERT INTO grants (`+grantColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
		g.ID, g.OwnerID, g.AgentID, string(cats), string(scopes), incl, optTime(g.ExpiresAt), formatTime(g.CreatedAt)); err != nil {
		if isUniqueViolation(err) {
			return grants.Grant{}, store.ErrDuplicateKey
		}
		return grants.Grant{}, fmt.Errorf("sqlite: insert grant: %w", err)
	}
	return t.GetGrant(ctx, g.OwnerID, g.ID)
}

func (t *tx) RevokeGrant(ctx context.Context, ownerID, id string) (grants.Grant, error) {
	g, err := t.GetGrant(ctx, ownerID, id)
	if err != nil {
		return grants.Grant{}, err
	}
	if g.RevokedAt != nil {
		return grants.Grant{}, fmt.Errorf("%w: grant %s is already revoked", store.ErrInvalidState, id)
	}
	if _, err := t.q.ExecContext(ctx, `UPDATE grants SET revoked_at = ? WHERE owner_id = ? AND id = ?`,
		formatTime(t.now()), ownerID, id); err != nil {
		return grants.Grant{}, fmt.Errorf("sqlite: revoke grant: %w", err)
	}
	return t.GetGrant(ctx, ownerID, id)
}

func scanGrant(r scanner) (grants.Grant, error) {
	var (
		g                grants.Grant
		cats, scopes     string
		incl             int
		created          string
		expires, revoked sql.NullString
	)
	if err := r.Scan(&g.ID, &g.OwnerID, &g.AgentID, &cats, &scopes, &incl, &expires, &created, &revoked); err != nil {
		return grants.Grant{}, err
	}
	if err := json.Unmarshal([]byte(cats), &g.Categories); err != nil {
		return grants.Grant{}, fmt.Errorf("sqlite: grant %s categories: %w", g.ID, err)
	}
	if err := json.Unmarshal([]byte(scopes), &g.Scopes); err != nil {
		return grants.Grant{}, fmt.Errorf("sqlite: grant %s scopes: %w", g.ID, err)
	}
	g.IncludeRestricted = incl == 1
	var err error
	if g.CreatedAt, err = parseTime(created); err != nil {
		return grants.Grant{}, err
	}
	if g.ExpiresAt, err = parseOpt(expires); err != nil {
		return grants.Grant{}, err
	}
	if g.RevokedAt, err = parseOpt(revoked); err != nil {
		return grants.Grant{}, err
	}
	return g, nil
}

// ---- access requests

func (t *tx) GetRequest(ctx context.Context, ownerID, id string) (store.AccessRequest, error) {
	r, err := scanRequest(t.q.QueryRowContext(ctx, `SELECT `+requestColumns+` FROM access_requests WHERE owner_id = ? AND id = ?`, ownerID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return store.AccessRequest{}, store.ErrNotFound
	}
	return r, err
}

func (t *tx) ListRequests(ctx context.Context, ownerID string, status store.RequestStatus) ([]store.AccessRequest, error) {
	query, args := `SELECT `+requestColumns+` FROM access_requests WHERE owner_id = ?`, []any{ownerID}
	if status != "" {
		query += ` AND status = ?`
		args = append(args, string(status))
	}
	rows, err := t.q.QueryContext(ctx, query+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list requests: %w", err)
	}
	defer rows.Close()
	out := []store.AccessRequest{}
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (t *tx) CreateRequest(ctx context.Context, ownerID string, r store.AccessRequest) (store.AccessRequest, error) {
	if len(r.Categories) == 0 || r.Reason == "" || r.KeyID == "" {
		return store.AccessRequest{}, errors.New("sqlite: create request: categories, reason and key id are required")
	}
	now := t.now().UTC().Truncate(time.Millisecond)
	if _, err := t.q.ExecContext(ctx, `UPDATE access_requests SET status = 'superseded', decided_at = ?
		WHERE owner_id = ? AND agent_id = ? AND status = 'open'`, formatTime(now), ownerID, r.AgentID); err != nil {
		return store.AccessRequest{}, fmt.Errorf("sqlite: supersede request: %w", err)
	}
	r.ID, r.OwnerID, r.Status, r.CreatedAt, r.DecidedAt = ulid.Make().String(), ownerID, store.RequestOpen, now, nil
	cats, _ := json.Marshal(r.Categories)
	if _, err := t.q.ExecContext(ctx, `INSERT INTO access_requests (`+requestColumns+`) VALUES (?, ?, ?, ?, ?, ?, 'open', ?, NULL)`,
		r.ID, ownerID, r.AgentID, r.KeyID, string(cats), r.Reason, formatTime(now)); err != nil {
		return store.AccessRequest{}, fmt.Errorf("sqlite: create request: %w", err)
	}
	return r, nil
}

func (t *tx) DecideRequest(ctx context.Context, ownerID, id string, to store.RequestStatus) (store.AccessRequest, error) {
	if to != store.RequestApproved && to != store.RequestRejected {
		return store.AccessRequest{}, fmt.Errorf("sqlite: decide request: %q is not approved or rejected", to)
	}
	r, err := t.GetRequest(ctx, ownerID, id)
	if err != nil {
		return store.AccessRequest{}, err
	}
	if r.Status != store.RequestOpen {
		return store.AccessRequest{}, fmt.Errorf("%w: request %s is %s", store.ErrInvalidState, id, r.Status)
	}
	if _, err := t.q.ExecContext(ctx, `UPDATE access_requests SET status = ?, decided_at = ? WHERE owner_id = ? AND id = ?`,
		string(to), formatTime(t.now()), ownerID, id); err != nil {
		return store.AccessRequest{}, fmt.Errorf("sqlite: decide request: %w", err)
	}
	return t.GetRequest(ctx, ownerID, id)
}

func scanRequest(r scanner) (store.AccessRequest, error) {
	var (
		a            store.AccessRequest
		cats, status string
		created      string
		decided      sql.NullString
	)
	if err := r.Scan(&a.ID, &a.OwnerID, &a.AgentID, &a.KeyID, &cats, &a.Reason, &status, &created, &decided); err != nil {
		return store.AccessRequest{}, err
	}
	if err := json.Unmarshal([]byte(cats), &a.Categories); err != nil {
		return store.AccessRequest{}, fmt.Errorf("sqlite: request %s categories: %w", a.ID, err)
	}
	a.Status = store.RequestStatus(status)
	var err error
	if a.CreatedAt, err = parseTime(created); err != nil {
		return store.AccessRequest{}, err
	}
	if a.DecidedAt, err = parseOpt(decided); err != nil {
		return store.AccessRequest{}, err
	}
	return a, nil
}

// ---- helpers

func optTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

func parseOpt(s sql.NullString) (*time.Time, error) {
	if !s.Valid {
		return nil, nil
	}
	t, err := parseTime(s.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// hivedArgs are the hived_* column values: NULL unless a binding.
func hivedArgs(a *store.HivedAgent) [3]any {
	if a == nil {
		return [3]any{nil, nil, nil}
	}
	return [3]any{a.Hive, a.Colony, a.Agent}
}
