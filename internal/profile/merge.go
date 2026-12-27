package profile

import (
	"sort"

	"github.com/vibed-project/StewarD/internal/contracts"
)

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

// Resolved is one delivered entry with the ids of same-key entries it
// shadowed (weaker scopes, never boundaries) and, for typed boundaries,
// the ids of boundaries it replaced because it is at least as strict
// (ADR-0010). Both slices are never nil. Conflict, nil unless set, lists
// the other team entries with the same key delivered beside it because
// they come from different teams (ADR-0023).
type Resolved struct {
	Entry     Entry
	Shadowed  []string
	Tightened []string
	Conflict  []string
}

// Merge applies spec/merge-rules.md to the candidate entries for caller:
// one owner's, or in shared mode a user's with their org's and teams'.
// It is pure and deterministic: the result does not depend on input order.
func Merge(entries []Entry, caller Caller) []Resolved {
	type groupKey struct {
		cat Category
		key string
	}
	var out []Resolved
	groups := map[groupKey][]Entry{}
	// Keyed typed boundaries with a comparable template, by key and template.
	type boundaryKey struct{ key, template string }
	comparable := map[boundaryKey][]Entry{}

	for _, e := range entries {
		if !candidate(e, caller) {
			continue
		}
		if e.Category == CategoryBoundary {
			if t := comparableTemplate(e); t != "" && e.Key != "" {
				k := boundaryKey{e.Key, t}
				comparable[k] = append(comparable[k], e)
				continue
			}
			// Other boundaries are additive (ADR-0003).
			out = append(out, Resolved{Entry: e, Shadowed: []string{}, Tightened: []string{}})
			continue
		}
		// Unkeyed entries never collide.
		if e.Key == "" {
			out = append(out, Resolved{Entry: e, Shadowed: []string{}, Tightened: []string{}})
			continue
		}
		k := groupKey{e.Category, e.Key}
		groups[k] = append(groups[k], e)
	}

	for _, g := range groups {
		// Strongest scope first, then id. Within one owner the store forbids
		// ties; across owners they happen only between teams (ADR-0023).
		sort.Slice(g, func(i, j int) bool {
			if ri, rj := g[i].Scope.Rank(), g[j].Scope.Rank(); ri != rj {
				return ri > rj
			}
			return g[i].ID < g[j].ID
		})
		n := leaders(g)
		shadowed := make([]string, 0, len(g)-n)
		for _, e := range g[n:] {
			shadowed = append(shadowed, e.ID)
		}
		for i, e := range g[:n] {
			r := Resolved{Entry: e, Shadowed: shadowed, Tightened: []string{}}
			if n > 1 {
				r.Conflict = make([]string, 0, n-1)
				for j, o := range g[:n] {
					if j != i {
						r.Conflict = append(r.Conflict, o.ID)
					}
				}
			}
			out = append(out, r)
		}
	}
	for _, g := range comparable {
		out = append(out, tighten(g)...)
	}

	sort.Slice(out, func(i, j int) bool { return less(out[i].Entry, out[j].Entry) })
	return out
}

// leaders is how many entries at the start of g, sorted strongest first,
// are delivered: all team entries at the top when they come from more
// than one team, otherwise one.
func leaders(g []Entry) int {
	if g[0].Scope.Kind != ScopeTeam {
		return 1
	}
	n, owners := 0, map[string]bool{}
	for _, e := range g {
		if e.Scope.Kind != ScopeTeam {
			break
		}
		n++
		owners[e.OwnerID] = true
	}
	if len(owners) < 2 {
		return 1
	}
	return n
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

// comparableTemplate returns the entry's template if a comparator exists
// for it, else "".
func comparableTemplate(e Entry) string {
	f, err := contracts.ParseSchema(e.Schema)
	if err != nil || f == nil || !contracts.Comparable(f.Template) {
		return ""
	}
	return f.Template
}

// tighten applies ADR-0010 to a group of same-key boundaries of one
// template: if a member is at least as strict as every other member, only
// it is delivered (strongest scope, then lowest id, among equally strict
// ones) and the rest are listed as tightened; otherwise all are delivered.
func tighten(g []Entry) []Resolved {
	if len(g) == 1 {
		return []Resolved{{Entry: g[0], Shadowed: []string{}, Tightened: []string{}}}
	}
	// Strongest scope first, then id, so the first maximal member wins ties.
	sort.Slice(g, func(i, j int) bool {
		if ri, rj := g[i].Scope.Rank(), g[j].Scope.Rank(); ri != rj {
			return ri > rj
		}
		return g[i].ID < g[j].ID
	})
	for i, c := range g {
		strictest := true
		for j, o := range g {
			if i == j {
				continue
			}
			if cmp, ok := contracts.Compare(c.Schema, c.Value.Data, o.Schema, o.Value.Data); !ok || cmp < 0 {
				strictest = false
				break
			}
		}
		if strictest {
			tightened := make([]string, 0, len(g)-1)
			for j, o := range g {
				if j != i {
					tightened = append(tightened, o.ID)
				}
			}
			return []Resolved{{Entry: c, Shadowed: []string{}, Tightened: tightened}}
		}
	}
	out := make([]Resolved, 0, len(g))
	for _, e := range g {
		out = append(out, Resolved{Entry: e, Shadowed: []string{}, Tightened: []string{}})
	}
	return out
}
