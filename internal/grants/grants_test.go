package grants

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/profile"
)

var now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

const agent = "claude-code"

func ent(id string, s profile.Scope, c profile.Category, key string, sens profile.Sensitivity) profile.Entry {
	return profile.Entry{ID: id, OwnerID: "local", Scope: s, Category: c, Key: key,
		Value: profile.Value{Text: id}, Sensitivity: sens, Source: profile.SourceUser, Version: 1}
}

const (
	normal     = profile.SensitivityNormal
	public     = profile.SensitivityPublic
	restricted = profile.SensitivityRestricted
)

// grant builds a grant directly, bypassing New, so the filter can be tested
// against inputs New would normalize (case 2).
func grant(cats []profile.Category, scopes []Pattern, inclRestricted bool) Grant {
	return Grant{ID: "g1", OwnerID: "local", AgentID: agent, Categories: cats, Scopes: scopes,
		IncludeRestricted: inclRestricted, CreatedAt: now}
}

func ids(es []profile.Entry) []string {
	out := []string{}
	for _, e := range es {
		out = append(out, e.ID)
	}
	return out
}

// Cases follow the numbered test matrix in spec/access.md.
func TestFilter(t *testing.T) {
	styleOnly := []profile.Category{profile.CategoryBoundary, profile.CategoryStyle}
	all := profile.Categories()
	tests := []struct {
		name    string
		g       Grant
		entries []profile.Entry
		want    []string
	}{
		{
			name: "1 category not granted is excluded",
			g:    grant(styleOnly, DefaultScopes(), false),
			entries: []profile.Entry{
				ent("s", profile.UserScope(), profile.CategoryStyle, "", normal),
				ent("c", profile.UserScope(), profile.CategoryContext, "", normal),
			},
			want: []string{"s"},
		},
		{
			name:    "2 boundary is included even when the list lacks it",
			g:       grant([]profile.Category{profile.CategoryStyle}, DefaultScopes(), false),
			entries: []profile.Entry{ent("b", profile.UserScope(), profile.CategoryBoundary, "", normal)},
			want:    []string{"b"},
		},
		{
			name:    "3 public entry in an ungranted category, granted scope",
			g:       grant(styleOnly, DefaultScopes(), false),
			entries: []profile.Entry{ent("p", profile.UserScope(), profile.CategoryContext, "", public)},
			want:    []string{"p"},
		},
		{
			name:    "4 public entry in an ungranted scope is excluded",
			g:       grant(all, []Pattern{PatternOwnAgent}, false),
			entries: []profile.Entry{ent("p", profile.UserScope(), profile.CategoryContext, "", public)},
			want:    []string{},
		},
		{
			name:    "5a restricted without include_restricted is excluded",
			g:       grant(all, DefaultScopes(), false),
			entries: []profile.Entry{ent("r", profile.UserScope(), profile.CategoryContext, "", restricted)},
			want:    []string{},
		},
		{
			name:    "5b restricted with include_restricted is included",
			g:       grant(all, DefaultScopes(), true),
			entries: []profile.Entry{ent("r", profile.UserScope(), profile.CategoryContext, "", restricted)},
			want:    []string{"r"},
		},
		{
			name:    "6a restricted entry needs its category granted too",
			g:       grant(styleOnly, DefaultScopes(), true),
			entries: []profile.Entry{ent("r", profile.UserScope(), profile.CategoryContext, "", restricted)},
			want:    []string{},
		},
		{
			name:    "6b restricted boundary still needs include_restricted",
			g:       grant(all, DefaultScopes(), false),
			entries: []profile.Entry{ent("rb", profile.UserScope(), profile.CategoryBoundary, "", restricted)},
			want:    []string{},
		},
		{
			name:    "6c restricted boundary with include_restricted is included",
			g:       grant(styleOnly, DefaultScopes(), true),
			entries: []profile.Entry{ent("rb", profile.UserScope(), profile.CategoryBoundary, "", restricted)},
			want:    []string{"rb"},
		},
		{
			name: "7a workspace:* matches any workspace scope",
			g:    grant(all, []Pattern{PatternAnyWorkspace}, false),
			entries: []profile.Entry{
				ent("wa", profile.WorkspaceScope("a"), profile.CategoryStyle, "", normal),
				ent("wb", profile.WorkspaceScope("b"), profile.CategoryStyle, "", normal),
				ent("u", profile.UserScope(), profile.CategoryStyle, "", normal),
			},
			want: []string{"wa", "wb"},
		},
		{
			name: "7b workspace:a does not match workspace:b",
			g:    grant(all, []Pattern{"workspace:a"}, false),
			entries: []profile.Entry{
				ent("wa", profile.WorkspaceScope("a"), profile.CategoryStyle, "", normal),
				ent("wb", profile.WorkspaceScope("b"), profile.CategoryStyle, "", normal),
			},
			want: []string{"wa"},
		},
		{
			name: "8 agent matches only the caller's own agent scope",
			g:    grant(all, []Pattern{PatternOwnAgent}, false),
			entries: []profile.Entry{
				ent("mine", profile.AgentScope(agent), profile.CategoryStyle, "", normal),
				ent("other", profile.AgentScope("codex"), profile.CategoryStyle, "", normal),
			},
			want: []string{"mine"},
		},
		{
			name: "org and team patterns match their scopes",
			g:    grant(all, []Pattern{PatternOrg}, false),
			entries: []profile.Entry{
				ent("o", profile.OrgScope(), profile.CategoryStyle, "", normal),
				ent("t", profile.TeamScope(), profile.CategoryStyle, "", normal),
			},
			want: []string{"o"},
		},
		{
			name: "deleted entries are excluded",
			g:    grant(all, DefaultScopes(), true),
			entries: func() []profile.Entry {
				e := ent("d", profile.UserScope(), profile.CategoryStyle, "", normal)
				e.DeletedAt = &now
				return []profile.Entry{e}
			}(),
			want: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ids(Filter(tt.entries, tt.g, agent))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Filter = %v, want %v", got, tt.want)
			}
		})
	}
}

// Case 9: the filter runs before merge, so an entry the agent may not see
// never shadows one it may.
func TestFilterBeforeMerge(t *testing.T) {
	entries := []profile.Entry{
		ent("u", profile.UserScope(), profile.CategoryStyle, "tone", normal),
		ent("w", profile.WorkspaceScope("kontor"), profile.CategoryStyle, "tone", normal),
		ent("a", profile.AgentScope(agent), profile.CategoryStyle, "tone", restricted),
	}
	g := grant(profile.Categories(), []Pattern{PatternUser, PatternOwnAgent}, false)
	caller := profile.Caller{AgentID: agent, WorkspaceID: "kontor", IncludeRestricted: g.IncludeRestricted}
	got := profile.Merge(Filter(entries, g, agent), caller)
	if len(got) != 1 || got[0].Entry.ID != "u" || len(got[0].Shadowed) != 0 {
		t.Fatalf("merge after filter = %+v, want u alone and unshadowed", got)
	}

	g.IncludeRestricted = true
	caller.IncludeRestricted = true
	got = profile.Merge(Filter(entries, g, agent), caller)
	if len(got) != 1 || got[0].Entry.ID != "a" || !reflect.DeepEqual(got[0].Shadowed, []string{"u"}) {
		t.Fatalf("with restricted granted = %+v, want a shadowing u", got)
	}
}

// Case 10.
func TestActive(t *testing.T) {
	past, future := now.Add(-time.Minute), now.Add(time.Minute)
	tests := []struct {
		name    string
		expires *time.Time
		revoked *time.Time
		want    bool
	}{
		{"no expiry, not revoked", nil, nil, true},
		{"expires later", &future, nil, true},
		{"expired", &past, nil, false},
		{"expires exactly now", &now, nil, false},
		{"revoked", nil, &past, false},
		{"revoked and not yet expired", &future, &past, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := grant(profile.Categories(), DefaultScopes(), false)
			g.ExpiresAt, g.RevokedAt = tt.expires, tt.revoked
			if got := g.Active(now); got != tt.want {
				t.Errorf("Active = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNew(t *testing.T) {
	future := now.Add(time.Hour)
	tests := []struct {
		name     string
		in       Input
		wantCats []profile.Category
		wantScp  []Pattern
		wantErr  string
	}{
		{name: "empty input is the default grant", in: Input{},
			wantCats: profile.Categories(), wantScp: DefaultScopes()},
		{name: "boundary added, delivery order, duplicates removed",
			in:       Input{Categories: []string{"context", "style", "context"}, Scopes: []string{"agent", "user", "agent"}},
			wantCats: []profile.Category{profile.CategoryBoundary, profile.CategoryStyle, profile.CategoryContext},
			wantScp:  []Pattern{PatternOwnAgent, PatternUser}},
		{name: "specific workspace", in: Input{Scopes: []string{"workspace:kontor"}},
			wantCats: profile.Categories(), wantScp: []Pattern{"workspace:kontor"}},
		{name: "future expiry", in: Input{ExpiresAt: &future},
			wantCats: profile.Categories(), wantScp: DefaultScopes()},
		{name: "unknown category", in: Input{Categories: []string{"mood"}}, wantErr: `unknown category "mood"`},
		{name: "bad scope patterns", in: Input{Scopes: []string{"agent:codex", "workspace:", "workspace:*x", "all"}},
			wantErr: `scope pattern "agent:codex" is invalid`},
		{name: "past expiry", in: Input{ExpiresAt: &now}, wantErr: "expires_at must be in the future"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, err := New(tt.in, "g1", "local", agent, now)
			if tt.wantErr != "" {
				if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want ErrInvalid containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(g.Categories, tt.wantCats) || !reflect.DeepEqual(g.Scopes, tt.wantScp) {
				t.Errorf("got %v %v, want %v %v", g.Categories, g.Scopes, tt.wantCats, tt.wantScp)
			}
			if !g.Active(now) {
				t.Error("new grant is not active")
			}
		})
	}
}

func TestNewRejectsBadAgent(t *testing.T) {
	if _, err := New(Input{}, "g1", "local", "bad agent", now); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v", err)
	}
}

func TestValidate(t *testing.T) {
	base := Default("g1", "local", agent, now)
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Grant){
		"no boundary":       func(g *Grant) { g.Categories = []profile.Category{profile.CategoryStyle} },
		"repeated category": func(g *Grant) { g.Categories = append(g.Categories, profile.CategoryStyle) },
		"no scopes":         func(g *Grant) { g.Scopes = nil },
		"bad scope":         func(g *Grant) { g.Scopes = []Pattern{"agent:codex"} },
		"repeated scope":    func(g *Grant) { g.Scopes = []Pattern{PatternUser, PatternUser} },
		"no id":             func(g *Grant) { g.ID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			g := base
			g.Categories = append([]profile.Category(nil), base.Categories...)
			g.Scopes = append([]Pattern(nil), base.Scopes...)
			mut(&g)
			if err := g.Validate(); !errors.Is(err, ErrInvalid) {
				t.Errorf("Validate = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestParsePattern(t *testing.T) {
	for _, ok := range []string{"org", "team", "user", "workspace:*", "workspace:kontor", "workspace:a.b-c_d:e", "agent"} {
		if _, err := ParsePattern(ok); err != nil {
			t.Errorf("ParsePattern(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "agent:codex", "workspace", "workspace:", "workspace:a b", "USER", "*"} {
		if _, err := ParsePattern(bad); err == nil {
			t.Errorf("ParsePattern(%q) accepted", bad)
		}
	}
}
