// Package rules defines approval rules: the user's advance approval of an
// agent's future proposals (ADR-0019). It is pure; the store persists
// rules and the proposal service applies them.
//
// Normative references: spec/proposals.md ("Approval rules"),
// docs/adr/ADR-0019.
package rules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vibed-project/StewarD/internal/profile"
)

// ErrInvalid is wrapped by every validation error from this package.
var ErrInvalid = errors.New("invalid rule")

// DefaultDailyCap and MaxDailyCap bound how many proposals one rule
// approves in any 24 hours.
const (
	DefaultDailyCap = 10
	MaxDailyCap     = 50
)

// Kind is a proposal kind a rule covers. Never delete.
type Kind string

const (
	KindCreate Kind = "create"
	KindUpdate Kind = "update"
)

// Pattern is a scope pattern in a rule: the agent's own scope, any
// workspace, or user.
type Pattern string

const (
	PatternOwnAgent     Pattern = "agent"
	PatternAnyWorkspace Pattern = "workspace:*"
	PatternUser         Pattern = "user"
)

// kindOrder, categoryOrder and patternOrder are the orders rules keep
// their lists in, so equal rules look the same.
var (
	kindOrder     = []Kind{KindCreate, KindUpdate}
	categoryOrder = []profile.Category{profile.CategoryStyle, profile.CategoryPreference,
		profile.CategoryContext, profile.CategoryExpectation}
	patternOrder = []Pattern{PatternOwnAgent, PatternAnyWorkspace, PatternUser}
)

// Matches reports whether scope s is covered by p for the rule's agent.
func (p Pattern) Matches(s profile.Scope, agentID string) bool {
	switch p {
	case PatternOwnAgent:
		return s.Kind == profile.ScopeAgent && agentID != "" && s.ID == agentID
	case PatternAnyWorkspace:
		return s.Kind == profile.ScopeWorkspace
	case PatternUser:
		return s.Kind == profile.ScopeUser
	}
	return false
}

// Rule is one immutable approval rule (spec/proposals.md).
type Rule struct {
	ID         string             `json:"id"`
	OwnerID    string             `json:"owner_id"`
	AgentID    string             `json:"agent_id"`
	Kinds      []Kind             `json:"kinds"`
	Categories []profile.Category `json:"categories"`
	Scopes     []Pattern          `json:"scopes"`
	DailyCap   int                `json:"daily_cap"`
	ExpiresAt  *time.Time         `json:"expires_at"`
	CreatedAt  time.Time          `json:"created_at"`
	RevokedAt  *time.Time         `json:"revoked_at"`
}

// Input is what the user chooses for a new rule. Kinds, categories and
// scopes are required; a zero daily cap means DefaultDailyCap.
type Input struct {
	AgentID    string     `json:"agent_id"`
	Kinds      []string   `json:"kinds"`
	Categories []string   `json:"categories"`
	Scopes     []string   `json:"scopes"`
	DailyCap   int        `json:"daily_cap,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// New builds a rule from in. Lists lose duplicates and are put in a fixed
// order. expires_at must be after now. Times are truncated to
// milliseconds, the precision the store keeps.
func New(in Input, id, ownerID string, now time.Time) (Rule, error) {
	var problems []string
	kinds := pick(in.Kinds, kindOrder, "kind", "create or update", &problems)
	cats := pick(in.Categories, categoryOrder, "category", "style, preference, context or expectation", &problems)
	scopes := pick(in.Scopes, patternOrder, "scope", "agent, workspace:* or user", &problems)
	dailyCap := in.DailyCap
	if dailyCap == 0 {
		dailyCap = DefaultDailyCap
	}
	var exp *time.Time
	if in.ExpiresAt != nil {
		t := in.ExpiresAt.UTC().Truncate(time.Millisecond)
		if !t.After(now) {
			problems = append(problems, "expires_at must be in the future")
		}
		exp = &t
	}
	r := Rule{
		ID: id, OwnerID: ownerID, AgentID: in.AgentID,
		Kinds: kinds, Categories: cats, Scopes: scopes, DailyCap: dailyCap,
		ExpiresAt: exp, CreatedAt: now.UTC().Truncate(time.Millisecond),
	}
	if len(problems) > 0 {
		return Rule{}, fmt.Errorf("%w: %s", ErrInvalid, strings.Join(problems, "; "))
	}
	if err := r.Validate(); err != nil {
		return Rule{}, err
	}
	return r, nil
}

// pick parses in against the allowed values and returns them in allowed's
// order without duplicates. Unknown values become problems.
func pick[T ~string](in []string, allowed []T, what, want string, problems *[]string) []T {
	seen := map[T]bool{}
	for _, s := range in {
		if !slices.Contains(allowed, T(s)) {
			*problems = append(*problems, fmt.Sprintf("%s %q: want %s", what, s, want))
			continue
		}
		seen[T(s)] = true
	}
	out := []T{}
	for _, a := range allowed {
		if seen[a] {
			out = append(out, a)
		}
	}
	return out
}

// Validate checks a stored or built rule.
func (r Rule) Validate() error {
	var p []string
	if r.ID == "" || r.OwnerID == "" {
		p = append(p, "id and owner_id are required")
	}
	if !profile.ValidID(r.AgentID) {
		p = append(p, fmt.Sprintf("agent id %q is missing or malformed", r.AgentID))
	}
	p = append(p, checkList(r.Kinds, kindOrder, "kinds")...)
	p = append(p, checkList(r.Categories, categoryOrder, "categories")...)
	p = append(p, checkList(r.Scopes, patternOrder, "scopes")...)
	if r.DailyCap < 1 || r.DailyCap > MaxDailyCap {
		p = append(p, fmt.Sprintf("daily_cap must be 1 to %d, not %d", MaxDailyCap, r.DailyCap))
	}
	if len(p) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(p, "; "))
	}
	return nil
}

func checkList[T ~string](l []T, allowed []T, name string) []string {
	if len(l) == 0 {
		return []string{name + " must not be empty"}
	}
	var p []string
	seen := map[T]bool{}
	for _, v := range l {
		if !slices.Contains(allowed, v) || seen[v] {
			p = append(p, fmt.Sprintf("%s: %q is not allowed or repeated", name, v))
		}
		seen[v] = true
	}
	return p
}

// Active reports whether r is neither revoked nor expired at now.
func (r Rule) Active(now time.Time) bool {
	return r.RevokedAt == nil && (r.ExpiresAt == nil || now.Before(*r.ExpiresAt))
}

// Covers reports whether r covers an entry of category c in scope s with
// sensitivity sens: the category and scope are in the rule, and the
// entry is normal. It is the per-entry part of "Applying a rule"; kind,
// target version and cap are the caller's.
func (r Rule) Covers(c profile.Category, s profile.Scope, sens profile.Sensitivity) bool {
	if sens != profile.SensitivityNormal || !slices.Contains(r.Categories, c) {
		return false
	}
	return slices.ContainsFunc(r.Scopes, func(p Pattern) bool { return p.Matches(s, r.AgentID) })
}

// DecidedBy is the proposals' decided_by value for approvals by r.
func (r Rule) DecidedBy() string { return "rule:" + r.ID }
