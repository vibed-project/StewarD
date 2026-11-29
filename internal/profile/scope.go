package profile

import (
	"fmt"
	"regexp"
	"strings"
)

// ScopeKind is the level a scope sits at.
type ScopeKind string

const (
	ScopeOrg       ScopeKind = "org"
	ScopeTeam      ScopeKind = "team"
	ScopeUser      ScopeKind = "user"
	ScopeWorkspace ScopeKind = "workspace"
	ScopeAgent     ScopeKind = "agent"
)

// rank orders scopes from weakest (1) to strongest (5); see ADR-0003.
var rank = map[ScopeKind]int{
	ScopeOrg:       1,
	ScopeTeam:      2,
	ScopeUser:      3,
	ScopeWorkspace: 4,
	ScopeAgent:     5,
}

// idPattern is the allowed form of workspace and agent ids.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// ValidID reports whether id is a well-formed agent or workspace id.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Scope says where an entry applies. Workspace and agent scopes carry an id.
// The zero value is not a valid scope.
type Scope struct {
	Kind ScopeKind
	ID   string
}

// Convenience constructors.
func OrgScope() Scope                { return Scope{Kind: ScopeOrg} }
func TeamScope() Scope               { return Scope{Kind: ScopeTeam} }
func UserScope() Scope               { return Scope{Kind: ScopeUser} }
func WorkspaceScope(id string) Scope { return Scope{Kind: ScopeWorkspace, ID: id} }
func AgentScope(id string) Scope     { return Scope{Kind: ScopeAgent, ID: id} }

// ParseScope parses "org", "team", "user", "workspace:<id>" or "agent:<id>".
func ParseScope(s string) (Scope, error) {
	kind, id, hasID := strings.Cut(s, ":")
	k := ScopeKind(kind)
	switch k {
	case ScopeOrg, ScopeTeam, ScopeUser:
		if hasID {
			return Scope{}, fmt.Errorf("scope %q: %s takes no id", s, k)
		}
		return Scope{Kind: k}, nil
	case ScopeWorkspace, ScopeAgent:
		if !hasID || !idPattern.MatchString(id) {
			return Scope{}, fmt.Errorf("scope %q: %s needs an id matching %s", s, k, idPattern)
		}
		return Scope{Kind: k, ID: id}, nil
	}
	return Scope{}, fmt.Errorf("scope %q: unknown kind %q", s, kind)
}

// String returns the canonical text form.
func (s Scope) String() string {
	if s.ID != "" {
		return string(s.Kind) + ":" + s.ID
	}
	return string(s.Kind)
}

// IsZero reports whether s is the zero value.
func (s Scope) IsZero() bool { return s.Kind == "" && s.ID == "" }

// Rank returns 1 (org) .. 5 (agent), or 0 for an invalid scope.
func (s Scope) Rank() int { return rank[s.Kind] }

// MarshalText implements encoding.TextMarshaler.
func (s Scope) MarshalText() ([]byte, error) {
	if s.Rank() == 0 {
		return nil, fmt.Errorf("cannot marshal invalid scope %+v", s)
	}
	return []byte(s.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Scope) UnmarshalText(b []byte) error {
	p, err := ParseScope(string(b))
	if err != nil {
		return err
	}
	*s = p
	return nil
}
