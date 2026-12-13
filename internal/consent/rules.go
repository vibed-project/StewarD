package consent

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
)

// RuleView is a rule with what is derived at response time: whether it is
// active, how many proposals it approved in the last 24 hours, and when it
// last approved one (spec/openapi.yaml Rule).
type RuleView struct {
	rules.Rule
	Active      bool       `json:"active"`
	Approved24h int        `json:"approved_24h"`
	LastUsedAt  *time.Time `json:"last_used_at"`
}

// SetRule makes a rule built from in the agent's rule, revoking its
// previous one (ADR-0019). The agent must have a key that is not revoked.
func (s *Service) SetRule(ctx context.Context, in rules.Input) (v RuleView, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		r, err := rules.New(in, ulid.Make().String(), s.ownerID, s.Now())
		if err != nil {
			return err
		}
		keys, err := tx.ListKeys(ctx, s.ownerID, r.AgentID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(keys, func(k store.ClientKey) bool { return k.Status != store.KeyRevoked }) {
			return fmt.Errorf("%w: agent %q has no key that is pending or approved", store.ErrNotFound, r.AgentID)
		}
		if r, err = tx.ReplaceRule(ctx, r); err != nil {
			return err
		}
		v, err = s.ruleView(ctx, tx, r)
		return err
	})
	return v, err
}

// RevokeRule revokes a rule.
func (s *Service) RevokeRule(ctx context.Context, ruleID string) (v RuleView, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		r, err := tx.RevokeRule(ctx, s.ownerID, ruleID)
		if err != nil {
			return err
		}
		v, err = s.ruleView(ctx, tx, r)
		return err
	})
	return v, err
}

// Rules lists the owner's rules newest first, revoked and expired ones
// included; agentID "" lists all agents.
func (s *Service) Rules(ctx context.Context, agentID string) ([]RuleView, error) {
	rs, err := s.store.ListRules(ctx, s.ownerID, agentID)
	if err != nil {
		return nil, err
	}
	out := make([]RuleView, 0, len(rs))
	for _, r := range rs {
		v, err := s.ruleView(ctx, s.store, r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) ruleView(ctx context.Context, rd store.RuleReader, r rules.Rule) (RuleView, error) {
	now := s.Now()
	u, err := rd.RuleUsage(ctx, s.ownerID, r.ID, now.Add(-24*time.Hour))
	if err != nil {
		return RuleView{}, err
	}
	return RuleView{Rule: r, Active: r.Active(now), Approved24h: u.Approved, LastUsedAt: u.LastUsedAt}, nil
}
