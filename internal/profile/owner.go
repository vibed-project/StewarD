package profile

import (
	"fmt"
	"strings"
)

// Owner ids (ADR-0013, spec/shared-mode.md). Local mode has the single
// owner "local"; shared mode has one owner per user ("user:<hash>"), the
// org ("org") and one per team ("team:<id>").
const (
	OwnerLocal      = "local"
	OwnerOrg        = "org"
	OwnerTeamPrefix = "team:"
	OwnerUserPrefix = "user:"
)

// TeamOwner returns the owner id of a team.
func TeamOwner(teamID string) string { return OwnerTeamPrefix + teamID }

// CheckOwner reports whether an entry with scope sc and sensitivity sens
// may be stored under ownerID, as an error wrapping ErrInvalid:
//
//   - "local" holds any scope (local mode);
//   - "org" holds only org entries and "team:<id>" only team entries,
//     and neither holds restricted ones;
//   - any other owner (a user) holds user, workspace and agent entries.
func CheckOwner(ownerID string, sc Scope, sens Sensitivity) error {
	var want []ScopeKind
	shared := false
	switch {
	case ownerID == OwnerLocal:
		return nil
	case ownerID == OwnerOrg:
		want, shared = []ScopeKind{ScopeOrg}, true
	case strings.HasPrefix(ownerID, OwnerTeamPrefix):
		want, shared = []ScopeKind{ScopeTeam}, true
	default:
		want = []ScopeKind{ScopeUser, ScopeWorkspace, ScopeAgent}
	}
	ok := false
	for _, k := range want {
		ok = ok || sc.Kind == k
	}
	if !ok {
		return fmt.Errorf("%w: scope %s cannot be stored under owner %s", ErrInvalid, sc, ownerID)
	}
	if shared && sens == SensitivityRestricted {
		return fmt.Errorf("%w: %s entries cannot be restricted", ErrInvalid, sc.Kind)
	}
	return nil
}
