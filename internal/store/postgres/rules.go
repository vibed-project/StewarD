package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
)

const ruleColumns = `id, owner_id, agent_id, kinds, categories, scopes, daily_cap, expires_at, created_at, revoked_at`

func (s *Store) GetRule(ctx context.Context, ownerID, id string) (rules.Rule, error) {
	return s.reader().GetRule(ctx, ownerID, id)
}

func (s *Store) CurrentRule(ctx context.Context, ownerID, agentID string) (*rules.Rule, error) {
	return s.reader().CurrentRule(ctx, ownerID, agentID)
}

func (s *Store) ListRules(ctx context.Context, ownerID, agentID string) ([]rules.Rule, error) {
	return s.reader().ListRules(ctx, ownerID, agentID)
}

func (s *Store) RuleUsage(ctx context.Context, ownerID, ruleID string, since time.Time) (store.RuleUsage, error) {
	return s.reader().RuleUsage(ctx, ownerID, ruleID, since)
}

func (s *Store) ReplaceRule(ctx context.Context, r rules.Rule) (out rules.Rule, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.ReplaceRule(ctx, r); return err })
	return out, err
}

func (s *Store) RevokeRule(ctx context.Context, ownerID, id string) (out rules.Rule, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.RevokeRule(ctx, ownerID, id); return err })
	return out, err
}

func (t *tx) GetRule(ctx context.Context, ownerID, id string) (rules.Rule, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return rules.Rule{}, err
	}
	r, err := scanRule(t.q.QueryRowContext(ctx, `SELECT `+ruleColumns+` FROM rules WHERE owner_id = ? AND id = ?`, ownerID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return rules.Rule{}, store.ErrNotFound
	}
	return r, err
}

func (t *tx) CurrentRule(ctx context.Context, ownerID, agentID string) (*rules.Rule, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return nil, err
	}
	r, err := scanRule(t.q.QueryRowContext(ctx,
		`SELECT `+ruleColumns+` FROM rules WHERE owner_id = ? AND agent_id = ? AND revoked_at IS NULL`, ownerID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (t *tx) ListRules(ctx context.Context, ownerID, agentID string) ([]rules.Rule, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return nil, err
	}
	query, args := `SELECT `+ruleColumns+` FROM rules WHERE owner_id = ?`, []any{ownerID}
	if agentID != "" {
		query += ` AND agent_id = ?`
		args = append(args, agentID)
	}
	rows, err := t.q.QueryContext(ctx, query+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres: list rules: %w", err)
	}
	defer rows.Close()
	out := []rules.Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (t *tx) RuleUsage(ctx context.Context, ownerID, ruleID string, since time.Time) (store.RuleUsage, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return store.RuleUsage{}, err
	}
	var (
		u    store.RuleUsage
		last sql.NullTime
	)
	if err := t.q.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE decided_at > ?), MAX(decided_at)
		FROM proposals WHERE owner_id = ? AND decided_by = ?`,
		ts(since), ownerID, "rule:"+ruleID).Scan(&u.Approved, &last); err != nil {
		return store.RuleUsage{}, fmt.Errorf("postgres: rule usage: %w", err)
	}
	u.LastUsedAt = fromNull(last)
	return u, nil
}

func (t *tx) ReplaceRule(ctx context.Context, r rules.Rule) (rules.Rule, error) {
	if err := r.Validate(); err != nil {
		return rules.Rule{}, err
	}
	if r.RevokedAt != nil {
		return rules.Rule{}, errors.New("postgres: replace rule: the new rule is already revoked")
	}
	if err := t.lock(ctx, r.OwnerID, true); err != nil {
		return rules.Rule{}, err
	}
	if _, err := t.q.ExecContext(ctx, `UPDATE rules SET revoked_at = ? WHERE owner_id = ? AND agent_id = ? AND revoked_at IS NULL`,
		ts(t.now()), r.OwnerID, r.AgentID); err != nil {
		return rules.Rule{}, fmt.Errorf("postgres: revoke previous rule: %w", err)
	}
	kinds, _ := json.Marshal(r.Kinds)
	cats, _ := json.Marshal(r.Categories)
	scopes, _ := json.Marshal(r.Scopes)
	if _, err := t.q.ExecContext(ctx, `INSERT INTO rules (`+ruleColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
		r.ID, r.OwnerID, r.AgentID, string(kinds), string(cats), string(scopes), r.DailyCap,
		optTime(r.ExpiresAt), ts(r.CreatedAt)); err != nil {
		return rules.Rule{}, fmt.Errorf("postgres: insert rule: %w", err)
	}
	return t.GetRule(ctx, r.OwnerID, r.ID)
}

func (t *tx) RevokeRule(ctx context.Context, ownerID, id string) (rules.Rule, error) {
	if err := t.lock(ctx, ownerID, true); err != nil {
		return rules.Rule{}, err
	}
	r, err := t.GetRule(ctx, ownerID, id)
	if err != nil {
		return rules.Rule{}, err
	}
	if r.RevokedAt != nil {
		return rules.Rule{}, fmt.Errorf("%w: rule %s is already revoked", store.ErrInvalidState, id)
	}
	if _, err := t.q.ExecContext(ctx, `UPDATE rules SET revoked_at = ? WHERE owner_id = ? AND id = ?`,
		ts(t.now()), ownerID, id); err != nil {
		return rules.Rule{}, fmt.Errorf("postgres: revoke rule: %w", err)
	}
	return t.GetRule(ctx, ownerID, id)
}

func scanRule(row scanner) (rules.Rule, error) {
	var (
		r                   rules.Rule
		kinds, cats, scopes string
		expires, revoked    sql.NullTime
	)
	if err := row.Scan(&r.ID, &r.OwnerID, &r.AgentID, &kinds, &cats, &scopes, &r.DailyCap, &expires, &r.CreatedAt, &revoked); err != nil {
		return rules.Rule{}, err
	}
	for _, f := range []struct {
		raw string
		to  any
	}{{kinds, &r.Kinds}, {cats, &r.Categories}, {scopes, &r.Scopes}} {
		if err := json.Unmarshal([]byte(f.raw), f.to); err != nil {
			return rules.Rule{}, fmt.Errorf("postgres: rule %s: %w", r.ID, err)
		}
	}
	r.CreatedAt = r.CreatedAt.UTC()
	r.ExpiresAt, r.RevokedAt = fromNull(expires), fromNull(revoked)
	return r, nil
}
