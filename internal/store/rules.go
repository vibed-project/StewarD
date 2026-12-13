package store

import (
	"context"
	"time"

	"github.com/vibed-project/StewarD/internal/rules"
)

// RuleUsage is what a rule has approved: the count since a time and the
// last approval ever.
type RuleUsage struct {
	Approved   int
	LastUsedAt *time.Time
}

// RuleReader reads approval rules (ADR-0019).
type RuleReader interface {
	GetRule(ctx context.Context, ownerID, id string) (rules.Rule, error)
	// CurrentRule returns the agent's unrevoked rule, or nil. It may be
	// expired; callers check rules.Rule.Active.
	CurrentRule(ctx context.Context, ownerID, agentID string) (*rules.Rule, error)
	// ListRules returns rules newest first; agentID "" lists all agents.
	ListRules(ctx context.Context, ownerID, agentID string) ([]rules.Rule, error)
	// RuleUsage counts the proposals with decided_by rule:<ruleID> decided
	// after since, and finds the latest such decision at any time.
	RuleUsage(ctx context.Context, ownerID, ruleID string, since time.Time) (RuleUsage, error)
}

// RuleWriter changes approval rules.
type RuleWriter interface {
	// ReplaceRule revokes the agent's unrevoked rule, if any, and stores
	// r, in the caller's transaction. r must be valid (rules.Validate).
	ReplaceRule(ctx context.Context, r rules.Rule) (rules.Rule, error)
	// RevokeRule sets revoked_at on an unrevoked rule (ErrInvalidState
	// otherwise).
	RevokeRule(ctx context.Context, ownerID, id string) (rules.Rule, error)
}
