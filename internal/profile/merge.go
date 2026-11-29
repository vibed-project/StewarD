package profile

import "sort"

// Caller identifies who a resolve is for. AgentID selects agent:<id>
// entries; WorkspaceID, when set, selects workspace:<id> entries.
// IncludeRestricted lets restricted entries take part; it is set only when
// the entries were already filtered by a grant that allows them
// (ADR-0007). Merge does no authorization itself.
type Caller struct {
	AgentID           string
	WorkspaceID       string
	IncludeRestricted bool
}

// Resolved is one delivered entry and the ids of same-key entries at weaker
// scopes that it shadowed (always empty for boundaries).
type Resolved struct {
	Entry    Entry
	Shadowed []string
}

// Merge applies spec/merge-rules.md to one owner's entries for caller.
// It is pure and deterministic: the result does not depend on input order.
func Merge(entries []Entry, caller Caller) []Resolved {
	type groupKey struct {
		cat Category
		key string
	}
	var out []Resolved
	groups := map[groupKey][]Entry{}

	for _, e := range entries {
		if !candidate(e, caller) {
			continue
		}
		// Boundaries are additive and unkeyed entries never collide.
		if e.Category == CategoryBoundary || e.Key == "" {
			out = append(out, Resolved{Entry: e, Shadowed: []string{}})
			continue
		}
		k := groupKey{e.Category, e.Key}
		groups[k] = append(groups[k], e)
	}

	for _, g := range groups {
		// Strongest scope first; ties (which the store forbids) broken by id.
		sort.Slice(g, func(i, j int) bool {
			if ri, rj := g[i].Scope.Rank(), g[j].Scope.Rank(); ri != rj {
				return ri > rj
			}
			return g[i].ID < g[j].ID
		})
		shadowed := make([]string, 0, len(g)-1)
		for _, e := range g[1:] {
			shadowed = append(shadowed, e.ID)
		}
		out = append(out, Resolved{Entry: g[0], Shadowed: shadowed})
	}

	sort.Slice(out, func(i, j int) bool { return less(out[i].Entry, out[j].Entry) })
	return out
}

// candidate reports whether e can take part in a resolve for caller.
func candidate(e Entry, c Caller) bool {
	if e.Deleted() || (e.Sensitivity == SensitivityRestricted && !c.IncludeRestricted) {
		return false
	}
	switch e.Scope.Kind {
	case ScopeOrg, ScopeTeam, ScopeUser:
		return e.Scope.ID == ""
	case ScopeWorkspace:
		return c.WorkspaceID != "" && e.Scope.ID == c.WorkspaceID
	case ScopeAgent:
		return c.AgentID != "" && e.Scope.ID == c.AgentID
	}
	return false
}

// less is the delivery order: category, scope rank ascending, key, id.
func less(a, b Entry) bool {
	if ca, cb := categoryOrder[a.Category], categoryOrder[b.Category]; ca != cb {
		return ca < cb
	}
	if ra, rb := a.Scope.Rank(), b.Scope.Rank(); ra != rb {
		return ra < rb
	}
	if a.Key != b.Key {
		return a.Key < b.Key
	}
	return a.ID < b.ID
}
