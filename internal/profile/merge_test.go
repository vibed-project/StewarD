package profile

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
)

// e builds a live, normal-sensitivity entry. id doubles as the text.
func e(id string, s Scope, c Category, key string) Entry {
	return Entry{
		ID: id, OwnerID: "local", Scope: s, Category: c, Key: key,
		Value: Value{Text: id}, Sensitivity: SensitivityNormal, Source: SourceUser, Version: 1,
	}
}

func deleted(x Entry) Entry    { t := time.Unix(0, 0); x.DeletedAt = &t; return x }
func restricted(x Entry) Entry { x.Sensitivity = SensitivityRestricted; return x }

// want is "id" or "id>shadowed1,shadowed2" in delivery order.
func render(rs []Resolved) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		s := r.Entry.ID
		if len(r.Shadowed) > 0 {
			s += ">" + strings.Join(r.Shadowed, ",")
		}
		out = append(out, s)
	}
	return out
}

var (
	claude = Caller{AgentID: "claude-code", WorkspaceID: "kontor"}
	noWS   = Caller{AgentID: "claude-code"}
)

// Cases follow the numbered test matrix in spec/merge-rules.md.
func TestMerge(t *testing.T) {
	tests := []struct {
		name    string
		caller  Caller
		entries []Entry
		want    []string
	}{
		{
			name:    "1 single user entry is delivered",
			caller:  claude,
			entries: []Entry{e("u1", UserScope(), CategoryStyle, "tone")},
			want:    []string{"u1"},
		},
		{
			name:   "2 agent overrides user for same key",
			caller: claude,
			entries: []Entry{
				e("u1", UserScope(), CategoryStyle, "tone"),
				e("a1", AgentScope("claude-code"), CategoryStyle, "tone"),
			},
			want: []string{"a1>u1"},
		},
		{
			name:   "3 workspace overrides user, agent overrides workspace",
			caller: claude,
			entries: []Entry{
				e("u1", UserScope(), CategoryPreference, "lang"),
				e("w1", WorkspaceScope("kontor"), CategoryPreference, "lang"),
				e("u2", UserScope(), CategoryContext, "tz"),
				e("w2", WorkspaceScope("kontor"), CategoryContext, "tz"),
				e("a2", AgentScope("claude-code"), CategoryContext, "tz"),
			},
			want: []string{"w1>u1", "a2>w2,u2"},
		},
		{
			name:   "4 other agents and other workspaces are ignored",
			caller: claude,
			entries: []Entry{
				e("u1", UserScope(), CategoryStyle, "tone"),
				e("x1", AgentScope("codex"), CategoryStyle, "tone"),
				e("x2", WorkspaceScope("other"), CategoryStyle, "tone"),
				e("x3", AgentScope("codex"), CategoryBoundary, "b"),
				e("x4", AgentScope("claude-code-2"), CategoryStyle, ""),
			},
			want: []string{"u1"},
		},
		{
			name:   "5 no workspace: workspace entries skipped",
			caller: noWS,
			entries: []Entry{
				e("u1", UserScope(), CategoryStyle, "tone"),
				e("w1", WorkspaceScope("kontor"), CategoryStyle, "tone"),
				e("w2", WorkspaceScope("kontor"), CategoryBoundary, ""),
			},
			want: []string{"u1"},
		},
		{
			name:   "6 unkeyed entries at several scopes all delivered",
			caller: claude,
			entries: []Entry{
				e("a1", AgentScope("claude-code"), CategoryPreference, ""),
				e("u1", UserScope(), CategoryPreference, ""),
				e("u2", UserScope(), CategoryPreference, ""),
				e("w1", WorkspaceScope("kontor"), CategoryPreference, ""),
			},
			want: []string{"u1", "u2", "w1", "a1"},
		},
		{
			name:   "7 same-key boundaries at org, user and agent all delivered",
			caller: claude,
			entries: []Entry{
				e("ab", AgentScope("claude-code"), CategoryBoundary, "git.push_main"),
				e("ob", OrgScope(), CategoryBoundary, "git.push_main"),
				e("ub", UserScope(), CategoryBoundary, "git.push_main"),
			},
			want: []string{"ob", "ub", "ab"},
		},
		{
			name:   "8 non-boundary with a boundary's key does not shadow it",
			caller: claude,
			entries: []Entry{
				e("ub", UserScope(), CategoryBoundary, "git.push_main"),
				e("ap", AgentScope("claude-code"), CategoryPreference, "git.push_main"),
			},
			want: []string{"ub", "ap"},
		},
		{
			name:   "9 deleted entries excluded and do not shadow",
			caller: claude,
			entries: []Entry{
				e("u1", UserScope(), CategoryStyle, "tone"),
				deleted(e("a1", AgentScope("claude-code"), CategoryStyle, "tone")),
				deleted(e("ub", UserScope(), CategoryBoundary, "x")),
			},
			want: []string{"u1"},
		},
		{
			name:   "10 restricted entries excluded and do not shadow",
			caller: claude,
			entries: []Entry{
				e("u1", UserScope(), CategoryContext, "employer"),
				restricted(e("a1", AgentScope("claude-code"), CategoryContext, "employer")),
				restricted(e("ub", UserScope(), CategoryBoundary, "x")),
			},
			want: []string{"u1"},
		},
		{
			name:   "10b restricted entries take part when the caller allows them",
			caller: Caller{AgentID: "claude-code", WorkspaceID: "kontor", IncludeRestricted: true},
			entries: []Entry{
				e("u1", UserScope(), CategoryContext, "employer"),
				restricted(e("a1", AgentScope("claude-code"), CategoryContext, "employer")),
				restricted(e("ub", UserScope(), CategoryBoundary, "x")),
			},
			want: []string{"ub", "a1>u1"},
		},
		{
			name:   "11 all five levels: strongest wins, rest shadowed strongest first",
			caller: claude,
			entries: []Entry{
				e("o", OrgScope(), CategoryExpectation, "done"),
				e("t", TeamScope(), CategoryExpectation, "done"),
				e("u", UserScope(), CategoryExpectation, "done"),
				e("w", WorkspaceScope("kontor"), CategoryExpectation, "done"),
				e("a", AgentScope("claude-code"), CategoryExpectation, "done"),
				e("ob", OrgScope(), CategoryBoundary, "b"),
				e("tb", TeamScope(), CategoryBoundary, "b"),
			},
			want: []string{"ob", "tb", "a>w,u,t,o"},
		},
		{
			name:   "category order boundary, style, preference, expectation, context",
			caller: claude,
			entries: []Entry{
				e("c", UserScope(), CategoryContext, "k"),
				e("x", UserScope(), CategoryExpectation, "k"),
				e("p", UserScope(), CategoryPreference, "k"),
				e("s", UserScope(), CategoryStyle, "k"),
				e("b", UserScope(), CategoryBoundary, "k"),
			},
			want: []string{"b", "s", "p", "x", "c"},
		},
		{
			name:   "within a category: rank, then key, then id; keyed sorts after unkeyed",
			caller: claude,
			entries: []Entry{
				e("u-z", UserScope(), CategoryStyle, "z"),
				e("u-a", UserScope(), CategoryStyle, "a"),
				e("u-2", UserScope(), CategoryStyle, ""),
				e("u-1", UserScope(), CategoryStyle, ""),
				e("o-z", OrgScope(), CategoryStyle, "zz"),
			},
			want: []string{"o-z", "u-1", "u-2", "u-a", "u-z"},
		},
		{
			name:   "same scope same key tie broken by id (store forbids it, merge stays deterministic)",
			caller: claude,
			entries: []Entry{
				e("u2", UserScope(), CategoryStyle, "tone"),
				e("u1", UserScope(), CategoryStyle, "tone"),
			},
			want: []string{"u1>u2"},
		},
		{
			name:   "empty caller agent matches no agent entries",
			caller: Caller{},
			entries: []Entry{
				e("u1", UserScope(), CategoryStyle, "tone"),
				e("a1", AgentScope("claude-code"), CategoryStyle, "tone"),
			},
			want: []string{"u1"},
		},
		{
			name:    "malformed scope with id on user level is ignored",
			caller:  claude,
			entries: []Entry{e("bad", Scope{Kind: ScopeUser, ID: "x"}, CategoryStyle, "")},
			want:    []string{},
		},
		{
			name:    "no entries",
			caller:  claude,
			entries: nil,
			want:    []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := render(Merge(tt.entries, tt.caller))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Merge() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Matrix case 12: output does not depend on input order.
func TestMergeDeterministic(t *testing.T) {
	var entries []Entry
	scopes := []Scope{OrgScope(), TeamScope(), UserScope(), WorkspaceScope("kontor"), AgentScope("claude-code"), AgentScope("codex")}
	cats := []Category{CategoryStyle, CategoryPreference, CategoryExpectation, CategoryBoundary, CategoryContext}
	n := 0
	for _, s := range scopes {
		for _, c := range cats {
			for _, k := range []string{"", "k1", "k2"} {
				n++
				entries = append(entries, e(fmt.Sprintf("id%03d", n), s, c, k))
			}
		}
	}
	want := render(Merge(entries, claude))
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 50; i++ {
		shuffled := append([]Entry(nil), entries...)
		r.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		if got := render(Merge(shuffled, claude)); !reflect.DeepEqual(got, want) {
			t.Fatalf("shuffle %d: Merge() = %v, want %v", i, got, want)
		}
	}
}

// The boundary rule from ADR-0003 as a property: every candidate boundary is
// delivered, whatever else exists at stronger scopes.
func TestMergeNeverDropsBoundaries(t *testing.T) {
	var entries []Entry
	wantBoundaries := map[string]bool{}
	scopes := []Scope{OrgScope(), TeamScope(), UserScope(), WorkspaceScope("kontor"), AgentScope("claude-code")}
	for i, s := range scopes {
		for _, c := range []Category{CategoryBoundary, CategoryStyle, CategoryPreference} {
			id := fmt.Sprintf("%s-%d", c, i)
			entries = append(entries, e(id, s, c, "same.key"))
			if c == CategoryBoundary {
				wantBoundaries[id] = true
			}
		}
	}
	for _, r := range Merge(entries, claude) {
		if r.Entry.Category == CategoryBoundary {
			delete(wantBoundaries, r.Entry.ID)
			if len(r.Shadowed) != 0 {
				t.Errorf("boundary %s shadowed %v", r.Entry.ID, r.Shadowed)
			}
		}
	}
	if len(wantBoundaries) != 0 {
		t.Errorf("boundaries dropped: %v", wantBoundaries)
	}
}

func TestMergeShadowedNeverNil(t *testing.T) {
	for _, r := range Merge([]Entry{e("u1", UserScope(), CategoryStyle, "tone"), e("u2", UserScope(), CategoryBoundary, "")}, claude) {
		if r.Shadowed == nil {
			t.Errorf("%s: Shadowed is nil, want empty slice (serializes as [])", r.Entry.ID)
		}
	}
}

// typed builds a keyed typed boundary (or expectation, via cat).
func typed(id string, s Scope, cat Category, key, template, data string) Entry {
	x := e(id, s, cat, key)
	x.Schema = []byte(`{"template":"` + template + `"}`)
	x.Value.Data = []byte(data)
	return x
}

func fa(actions ...string) string {
	return `{"actions":["` + strings.Join(actions, `","`) + `"]}`
}

func nl(metric, bound string, v int) string {
	return fmt.Sprintf(`{"metric":%q,"unit":"lines","bound":%q,"value":%d}`, metric, bound, v)
}

// renderT is "id", "id~tightened1,tightened2" in delivery order.
func renderT(rs []Resolved) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		s := r.Entry.ID
		if len(r.Tightened) > 0 {
			s += "~" + strings.Join(r.Tightened, ",")
		}
		if r.Shadowed == nil || r.Tightened == nil {
			s += "!nil"
		}
		out = append(out, s)
	}
	return out
}

// Cases follow the comparator matrix in spec/templates.md.
func TestMergeTypedBoundaries(t *testing.T) {
	B, X := CategoryBoundary, CategoryExpectation
	U, A, W := UserScope(), AgentScope("claude-code"), WorkspaceScope("kontor")
	tests := []struct {
		name    string
		entries []Entry
		want    []string
	}{
		{"1 weaker scope stricter: user wins", []Entry{
			typed("u", U, B, "git", "forbidden_actions", fa("a", "b")),
			typed("a", A, B, "git", "forbidden_actions", fa("a"))}, []string{"u~a"}},
		{"2 stronger scope stricter: agent wins", []Entry{
			typed("u", U, B, "git", "forbidden_actions", fa("a")),
			typed("a", A, B, "git", "forbidden_actions", fa("a", "b"))}, []string{"a~u"}},
		{"3 incomparable sets: both", []Entry{
			typed("u", U, B, "git", "forbidden_actions", fa("a", "b")),
			typed("a", A, B, "git", "forbidden_actions", fa("a", "c"))}, []string{"u", "a"}},
		{"4 equal sets: stronger scope", []Entry{
			typed("u", U, B, "git", "forbidden_actions", fa("a", "b")),
			typed("a", A, B, "git", "forbidden_actions", fa("b", "a"))}, []string{"a~u"}},
		{"5 lower max wins even at a weaker scope", []Entry{
			typed("u", U, B, "size", "numeric_limit", nl("pr.lines", "max", 400)),
			typed("a", A, B, "size", "numeric_limit", nl("pr.lines", "max", 600))}, []string{"u~a"}},
		{"6 higher min wins", []Entry{
			typed("u", U, B, "cov", "numeric_limit", nl("cov", "min", 2)),
			typed("a", A, B, "cov", "numeric_limit", nl("cov", "min", 3))}, []string{"a~u"}},
		{"7 different metric: both", []Entry{
			typed("u", U, B, "size", "numeric_limit", nl("pr.lines", "max", 400)),
			typed("a", A, B, "size", "numeric_limit", nl("pr.files", "max", 10))}, []string{"u", "a"}},
		{"8 different templates under one key: both", []Entry{
			typed("u", U, B, "git", "forbidden_actions", fa("a")),
			typed("a", A, B, "git", "numeric_limit", nl("m", "max", 1))}, []string{"u", "a"}},
		{"9 typed and free text under one key: both", []Entry{
			typed("u", U, B, "git", "forbidden_actions", fa("a", "b")),
			e("a", A, B, "git")}, []string{"u", "a"}},
		{"10 custom-schema boundaries: never compared", func() []Entry {
			c1, c2 := e("u", U, B, "host"), e("a", A, B, "host")
			for _, c := range []*Entry{&c1, &c2} {
				c.Schema, c.Value.Data = []byte(`{"json_schema":{"type":"object"}}`), []byte(`{}`)
			}
			return []Entry{c1, c2}
		}(), []string{"u", "a"}},
		{"11 chain of three: the strictest replaces both", []Entry{
			typed("w", W, B, "git", "forbidden_actions", fa("a")),
			typed("u", U, B, "git", "forbidden_actions", fa("a", "b")),
			typed("a", A, B, "git", "forbidden_actions", fa("a", "b", "c"))}, []string{"a~w,u"}},
		{"12 one member covers two incomparable ones", []Entry{
			typed("w", W, B, "git", "forbidden_actions", fa("a")),
			typed("u", U, B, "git", "forbidden_actions", fa("b")),
			typed("a", A, B, "git", "forbidden_actions", fa("a", "b"))}, []string{"a~w,u"}},
		{"13 no strictest member: all", []Entry{
			typed("w", W, B, "git", "forbidden_actions", fa("a")),
			typed("u", U, B, "git", "forbidden_actions", fa("b")),
			typed("a", A, B, "git", "forbidden_actions", fa("c"))}, []string{"u", "w", "a"}},
		{"14 expectations are never tightened", []Entry{
			typed("u", U, X, "size", "numeric_limit", nl("pr.lines", "max", 400)),
			typed("a", A, X, "size", "numeric_limit", nl("pr.lines", "max", 600))}, []string{"a>u"}},
		{"different keys are separate groups", []Entry{
			typed("u", U, B, "git", "forbidden_actions", fa("a", "b")),
			typed("a", A, B, "mail", "forbidden_actions", fa("a"))}, []string{"u", "a"}},
		{"unkeyed typed boundaries are additive", []Entry{
			typed("u", U, B, "", "forbidden_actions", fa("a", "b")),
			typed("a", A, B, "", "forbidden_actions", fa("a"))}, []string{"u", "a"}},
		{"deleted stricter boundary does not tighten", []Entry{
			deleted(typed("u", U, B, "git", "forbidden_actions", fa("a", "b"))),
			typed("a", A, B, "git", "forbidden_actions", fa("a"))}, []string{"a"}},
		{"restricted stricter boundary does not tighten", []Entry{
			restricted(typed("u", U, B, "git", "forbidden_actions", fa("a", "b"))),
			typed("a", A, B, "git", "forbidden_actions", fa("a"))}, []string{"a"}},
		{"another agent's stricter boundary does not tighten", []Entry{
			typed("o", AgentScope("codex"), B, "git", "forbidden_actions", fa("a", "b")),
			typed("u", U, B, "git", "forbidden_actions", fa("a"))}, []string{"u"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, en := range tt.entries {
				if err := en.ValidateContent(); err != nil && !en.Deleted() {
					t.Fatalf("fixture %s invalid: %v", en.ID, err)
				}
			}
			got := Merge(tt.entries, claude)
			var r []string
			if tt.name == "14 expectations are never tightened" {
				r = render(got)
			} else {
				r = renderT(got)
			}
			if fmt.Sprint(r) != fmt.Sprint(tt.want) {
				t.Errorf("merge = %v, want %v", r, tt.want)
			}
			// Deterministic: same result for every input order.
			rng := rand.New(rand.NewSource(7))
			for range 20 {
				in := append([]Entry(nil), tt.entries...)
				rng.Shuffle(len(in), func(i, j int) { in[i], in[j] = in[j], in[i] })
				if again := Merge(in, claude); !reflect.DeepEqual(again, got) {
					t.Fatalf("order-dependent result: %v vs %v", renderT(again), renderT(got))
				}
			}
		})
	}
}

// Several teams per user: spec/merge-rules.md#several-teams, matrix 13–17.
func TestMergeSeveralTeams(t *testing.T) {
	in := func(owner string, x Entry) Entry { x.OwnerID = owner; return x }
	team := func(id, owner string, c Category, key string) Entry {
		return in("team:"+owner, e(id, TeamScope(), c, key))
	}
	S, B := CategoryStyle, CategoryBoundary
	// "id>shadowed!conflict~tightened"
	show := func(rs []Resolved) []string {
		out := make([]string, 0, len(rs))
		for _, r := range rs {
			s := r.Entry.ID
			if len(r.Shadowed) > 0 {
				s += ">" + strings.Join(r.Shadowed, ",")
			}
			if r.Conflict != nil {
				s += "!" + strings.Join(r.Conflict, ",")
			}
			if len(r.Tightened) > 0 {
				s += "~" + strings.Join(r.Tightened, ",")
			}
			out = append(out, s)
		}
		return out
	}
	tests := []struct {
		name    string
		entries []Entry
		want    []string
	}{
		{"13 two teams, nothing stronger: both, in conflict; org shadowed", []Entry{
			in("org", e("o", OrgScope(), S, "tone")), team("p", "platform", S, "tone"), team("d", "data", S, "tone")},
			[]string{"d>o!p", "p>o!d"}},
		{"14 a user entry settles it", []Entry{
			team("p", "platform", S, "tone"), team("d", "data", S, "tone"), in("user:x", e("u", UserScope(), S, "tone"))},
			[]string{"u>d,p"}},
		{"15 three teams", []Entry{
			team("p", "platform", S, "tone"), team("d", "data", S, "tone"), team("s", "sec", S, "tone")},
			[]string{"d!p,s", "p!d,s", "s!d,p"}},
		{"one team: as before", []Entry{
			in("org", e("o", OrgScope(), S, "tone")), team("p", "platform", S, "tone")},
			[]string{"p>o"}},
		{"different keys: no conflict", []Entry{
			team("p", "platform", S, "tone"), team("d", "data", S, "length")},
			[]string{"d", "p"}},
		{"16 plain boundaries of two teams: both, no conflict", []Entry{
			team("p", "platform", B, "git"), team("d", "data", B, "git")},
			[]string{"d", "p"}},
		{"17 typed boundaries across teams: the stricter", []Entry{
			in("team:platform", typed("p", TeamScope(), B, "git", "forbidden_actions", fa("a"))),
			in("team:data", typed("d", TeamScope(), B, "git", "forbidden_actions", fa("a", "b")))},
			[]string{"d~p"}},
		{"17 equally strict: the lower id", []Entry{
			in("team:platform", typed("p", TeamScope(), B, "git", "forbidden_actions", fa("a"))),
			in("team:data", typed("d", TeamScope(), B, "git", "forbidden_actions", fa("a")))},
			[]string{"d~p"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := 0; i < 5; i++ {
				es := append([]Entry(nil), tt.entries...)
				rand.Shuffle(len(es), func(a, b int) { es[a], es[b] = es[b], es[a] })
				if got := show(Merge(es, claude)); !reflect.DeepEqual(got, tt.want) {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			}
		})
	}
}
