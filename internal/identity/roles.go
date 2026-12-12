package identity

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/vibed-project/StewarD/internal/profile"
)

// Roles a user can hold (spec/shared-mode.md). A team admin role is
// "team_admin:" followed by the team id.
const (
	RoleOrgAdmin        = "org_admin"
	RoleTeamAdminPrefix = "team_admin:"
)

// Login refusals (spec/shared-mode.md#login).
var (
	ErrNotAllowed    = errors.New("not_allowed")
	ErrAmbiguousTeam = errors.New("ambiguous_team")
)

// RoleConfig maps OIDC groups to access, team and roles (ADR-0013).
type RoleConfig struct {
	// AllowedGroups, when not empty, are the groups a user must be in
	// (at least one) to sign in.
	AllowedGroups []string `yaml:"allowed_groups" json:"allowed_groups"`
	// OrgAdmin are the groups whose members are org admins.
	OrgAdmin []string `yaml:"org_admin" json:"org_admin"`
	// Teams maps a team id to its member and admin groups.
	Teams map[string]TeamGroups `yaml:"teams" json:"teams"`
}

// TeamGroups are a team's groups. Admins are members too.
type TeamGroups struct {
	Members []string `yaml:"members" json:"members"`
	Admins  []string `yaml:"admins" json:"admins"`
}

// Validate checks team ids and that no group maps to two teams.
func (c RoleConfig) Validate() error {
	owner := map[string]string{} // group → team
	for _, id := range sortedTeams(c.Teams) {
		if !profile.ValidID(id) {
			return fmt.Errorf("roles: team id %q is malformed", id)
		}
		tg := c.Teams[id]
		if len(tg.Members)+len(tg.Admins) == 0 {
			return fmt.Errorf("roles: team %q has no groups", id)
		}
		for _, g := range append(slices.Clone(tg.Members), tg.Admins...) {
			if g == "" {
				return fmt.Errorf("roles: team %q has an empty group name", id)
			}
			if other, ok := owner[g]; ok && other != id {
				return fmt.Errorf("roles: group %q maps to teams %q and %q", g, other, id)
			}
			owner[g] = id
		}
	}
	return nil
}

// Map returns the team ("" for none) and roles for a user in groups,
// or ErrNotAllowed or ErrAmbiguousTeam. Roles are sorted.
func (c RoleConfig) Map(groups []string) (team string, roles []string, err error) {
	in := func(gs []string) bool {
		for _, g := range gs {
			if slices.Contains(groups, g) {
				return true
			}
		}
		return false
	}
	if len(c.AllowedGroups) > 0 && !in(c.AllowedGroups) {
		return "", nil, ErrNotAllowed
	}
	roles = []string{}
	if in(c.OrgAdmin) {
		roles = append(roles, RoleOrgAdmin)
	}
	for _, id := range sortedTeams(c.Teams) {
		tg := c.Teams[id]
		admin := in(tg.Admins)
		if !admin && !in(tg.Members) {
			continue
		}
		if team != "" {
			return "", nil, ErrAmbiguousTeam
		}
		team = id
		if admin {
			roles = append(roles, RoleTeamAdminPrefix+id)
		}
	}
	sort.Strings(roles)
	return team, roles, nil
}

func sortedTeams(m map[string]TeamGroups) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
