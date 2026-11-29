// Package grants defines grants and the grant filter: which of an owner's
// entries an approved agent may receive. It is pure; the store persists
// grants and resolve applies the filter before merging.
//
// Normative references: spec/access.md, docs/adr/ADR-0007.
package grants

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vibed-project/StewarD/internal/profile"
)

// ErrInvalid is wrapped by every validation error from this package.
var ErrInvalid = errors.New("invalid grant")

// Pattern is a scope pattern in a grant: org, team, user, workspace:*,
// workspace:<id> or agent (the caller's own agent scope).
type Pattern string

// Pattern values without an id.
const (
	PatternOrg          Pattern = "org"
	PatternTeam         Pattern = "team"
	PatternUser         Pattern = "user"
	PatternAnyWorkspace Pattern = "workspace:*"
	PatternOwnAgent     Pattern = "agent"
)

// DefaultScopes is the scope list of the default grant.
func DefaultScopes() []Pattern {
	return []Pattern{PatternOrg, PatternTeam, PatternUser, PatternAnyWorkspace, PatternOwnAgent}
}

// ParsePattern validates a scope pattern.
func ParsePattern(s string) (Pattern, error) {
	switch p := Pattern(s); p {
	case PatternOrg, PatternTeam, PatternUser, PatternAnyWorkspace, PatternOwnAgent:
		return p, nil
	}
	if id, ok := strings.CutPrefix(s, "workspace:"); ok && profile.ValidID(id) && id != "*" {
		return Pattern(s), nil
	}
	return "", fmt.Errorf("%w: scope pattern %q: want org, team, user, workspace:*, workspace:<id> or agent", ErrInvalid, s)
}

// Matches reports whether scope s is covered by p for a caller with agentID.
func (p Pattern) Matches(s profile.Scope, agentID string) bool {
	switch p {
	case PatternOrg:
		return s.Kind == profile.ScopeOrg
	case PatternTeam:
		return s.Kind == profile.ScopeTeam
	case PatternUser:
		return s.Kind == profile.ScopeUser
	case PatternAnyWorkspace:
		return s.Kind == profile.ScopeWorkspace
	case PatternOwnAgent:
		return s.Kind == profile.ScopeAgent && agentID != "" && s.ID == agentID
	}
	id, ok := strings.CutPrefix(string(p), "workspace:")
	return ok && s.Kind == profile.ScopeWorkspace && s.ID == id
}

// Grant is one immutable permission for an agent (spec/access.md).
type Grant struct {
	ID                string             `json:"id"`
	OwnerID           string             `json:"owner_id"`
	AgentID           string             `json:"agent_id"`
	Categories        []profile.Category `json:"categories"`
	Scopes            []Pattern          `json:"scopes"`
	IncludeRestricted bool               `json:"include_restricted"`
	ExpiresAt         *time.Time         `json:"expires_at"`
	CreatedAt         time.Time          `json:"created_at"`
	RevokedAt         *time.Time         `json:"revoked_at"`
}

// Input is what the user chooses for a new grant. Empty lists mean the
// defaults (all categories, DefaultScopes).
type Input struct {
	Categories        []string   `json:"categories,omitempty"`
	Scopes            []string   `json:"scopes,omitempty"`
	IncludeRestricted bool       `json:"include_restricted,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
}

// New builds a grant from in. It always includes boundary (ADR-0007),
// removes duplicates, puts categories in delivery order and keeps the
// given scope order. expires_at must be after now. Times are truncated to
// milliseconds, the precision the store keeps.
func New(in Input, id, ownerID, agentID string, now time.Time) (Grant, error) {
	var problems []string
	cats := []profile.Category{profile.CategoryBoundary}
	for _, c := range in.Categories {
		pc := profile.Category(c)
		if !pc.Valid() {
			problems = append(problems, fmt.Sprintf("unknown category %q", c))
			continue
		}
		if !slices.Contains(cats, pc) {
			cats = append(cats, pc)
		}
	}
	if len(in.Categories) == 0 {
		cats = profile.Categories()
	}
	slices.SortFunc(cats, func(a, b profile.Category) int { return a.Order() - b.Order() })

	scopes := DefaultScopes()
	if len(in.Scopes) > 0 {
		scopes = make([]Pattern, 0, len(in.Scopes))
		for _, s := range in.Scopes {
			p, err := ParsePattern(s)
			if err != nil {
				problems = append(problems, fmt.Sprintf("scope pattern %q is invalid", s))
				continue
			}
			if !slices.Contains(scopes, p) {
				scopes = append(scopes, p)
			}
		}
	}

	var exp *time.Time
	if in.ExpiresAt != nil {
		t := in.ExpiresAt.UTC().Truncate(time.Millisecond)
		if !t.After(now) {
			problems = append(problems, "expires_at must be in the future")
		}
		exp = &t
	}
	g := Grant{
		ID: id, OwnerID: ownerID, AgentID: agentID,
		Categories: cats, Scopes: scopes, IncludeRestricted: in.IncludeRestricted,
		ExpiresAt: exp, CreatedAt: now.UTC().Truncate(time.Millisecond),
	}
	if len(problems) == 0 {
		if err := g.Validate(); err != nil {
			return Grant{}, err
		}
		return g, nil
	}
	return Grant{}, fmt.Errorf("%w: %s", ErrInvalid, strings.Join(problems, "; "))
}

// Default returns the default grant for agentID (spec/access.md).
func Default(id, ownerID, agentID string, now time.Time) Grant {
	g, err := New(Input{}, id, ownerID, agentID, now)
	if err != nil {
		panic("grants: default grant is invalid: " + err.Error())
	}
	return g
}

// Validate checks a stored or built grant.
func (g Grant) Validate() error {
	var p []string
	if g.ID == "" || g.OwnerID == "" {
		p = append(p, "id and owner_id are required")
	}
	if !profile.ValidID(g.AgentID) {
		p = append(p, fmt.Sprintf("agent id %q is missing or malformed", g.AgentID))
	}
	if !slices.Contains(g.Categories, profile.CategoryBoundary) {
		p = append(p, "categories must include boundary")
	}
	seen := map[profile.Category]bool{}
	for _, c := range g.Categories {
		if !c.Valid() || seen[c] {
			p = append(p, fmt.Sprintf("category %q is unknown or repeated", c))
		}
		seen[c] = true
	}
	if len(g.Scopes) == 0 {
		p = append(p, "scopes must not be empty")
	}
	seenS := map[Pattern]bool{}
	for _, s := range g.Scopes {
		if _, err := ParsePattern(string(s)); err != nil || seenS[s] {
			p = append(p, fmt.Sprintf("scope pattern %q is invalid or repeated", s))
		}
		seenS[s] = true
	}
	if len(p) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(p, "; "))
	}
	return nil
}

// Active reports whether g is neither revoked nor expired at now.
func (g Grant) Active(now time.Time) bool {
	return g.RevokedAt == nil && (g.ExpiresAt == nil || now.Before(*g.ExpiresAt))
}

// Allows reports whether g lets the caller with agentID receive e. It does
// not check whether g is active, nor whether e's scope applies to the
// caller's workspace; merge does that (spec/access.md, grant filter).
func (g Grant) Allows(e profile.Entry, agentID string) bool {
	if e.Deleted() {
		return false
	}
	if e.Sensitivity == profile.SensitivityRestricted && !g.IncludeRestricted {
		return false
	}
	if !slices.ContainsFunc(g.Scopes, func(p Pattern) bool { return p.Matches(e.Scope, agentID) }) {
		return false
	}
	return e.Category == profile.CategoryBoundary ||
		e.Sensitivity == profile.SensitivityPublic ||
		slices.Contains(g.Categories, e.Category)
}

// Filter returns the entries g allows for agentID, in input order.
func Filter(entries []profile.Entry, g Grant, agentID string) []profile.Entry {
	out := make([]profile.Entry, 0, len(entries))
	for _, e := range entries {
		if g.Allows(e, agentID) {
			out = append(out, e)
		}
	}
	return out
}
