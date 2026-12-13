package rules

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/profile"
)

var now = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func TestNewNormalizes(t *testing.T) {
	exp := now.Add(time.Hour + 123456*time.Nanosecond)
	r, err := New(Input{
		AgentID:    "claude-code",
		Kinds:      []string{"update", "create", "update"},
		Categories: []string{"preference", "style"},
		Scopes:     []string{"user", "agent"},
		ExpiresAt:  &exp,
	}, "r1", "local", now)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Kinds, []Kind{KindCreate, KindUpdate}) {
		t.Errorf("kinds = %v", r.Kinds)
	}
	if !reflect.DeepEqual(r.Categories, []profile.Category{profile.CategoryStyle, profile.CategoryPreference}) {
		t.Errorf("categories = %v", r.Categories)
	}
	if !reflect.DeepEqual(r.Scopes, []Pattern{PatternOwnAgent, PatternUser}) {
		t.Errorf("scopes = %v", r.Scopes)
	}
	if r.DailyCap != DefaultDailyCap {
		t.Errorf("daily cap = %d, want the default", r.DailyCap)
	}
	if r.ExpiresAt.Nanosecond()%int(time.Millisecond) != 0 {
		t.Errorf("expires_at not truncated: %v", r.ExpiresAt)
	}
	if r.DecidedBy() != "rule:r1" {
		t.Errorf("decided by = %q", r.DecidedBy())
	}
}

// What a rule can never cover (ADR-0019): delete, boundary, org and team
// scopes, wildcards over agents, caps outside 1..50, expiry in the past.
func TestNewRejects(t *testing.T) {
	ok := Input{AgentID: "a", Kinds: []string{"create"}, Categories: []string{"style"}, Scopes: []string{"agent"}}
	past := now.Add(-time.Second)
	for name, tc := range map[string]struct {
		mod  func(*Input)
		want string
	}{
		"delete":        {func(i *Input) { i.Kinds = []string{"create", "delete"} }, `kind "delete"`},
		"no kinds":      {func(i *Input) { i.Kinds = nil }, "kinds must not be empty"},
		"boundary":      {func(i *Input) { i.Categories = []string{"boundary"} }, `category "boundary"`},
		"no categories": {func(i *Input) { i.Categories = nil }, "categories must not be empty"},
		"org":           {func(i *Input) { i.Scopes = []string{"org"} }, `scope "org"`},
		"team":          {func(i *Input) { i.Scopes = []string{"team"} }, `scope "team"`},
		"one workspace": {func(i *Input) { i.Scopes = []string{"workspace:w1"} }, `scope "workspace:w1"`},
		"no scopes":     {func(i *Input) { i.Scopes = nil }, "scopes must not be empty"},
		"any agent":     {func(i *Input) { i.AgentID = "*" }, "agent id"},
		"no agent":      {func(i *Input) { i.AgentID = "" }, "agent id"},
		"cap high":      {func(i *Input) { i.DailyCap = 51 }, "daily_cap must be 1 to 50"},
		"cap negative":  {func(i *Input) { i.DailyCap = -1 }, "daily_cap must be 1 to 50"},
		"expired":       {func(i *Input) { i.ExpiresAt = &past }, "expires_at must be in the future"},
	} {
		t.Run(name, func(t *testing.T) {
			in := ok
			tc.mod(&in)
			_, err := New(in, "r1", "local", now)
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want ErrInvalid with %q", err, tc.want)
			}
		})
	}
	in := ok
	in.DailyCap = MaxDailyCap
	if _, err := New(in, "r1", "local", now); err != nil {
		t.Errorf("cap %d: %v", MaxDailyCap, err)
	}
}

func TestActive(t *testing.T) {
	exp, rev := now.Add(time.Hour), now
	for _, tc := range []struct {
		r    Rule
		want bool
	}{
		{Rule{}, true},
		{Rule{ExpiresAt: &exp}, true},
		{Rule{RevokedAt: &rev}, false},
	} {
		if got := tc.r.Active(now); got != tc.want {
			t.Errorf("%+v: active = %v", tc.r, got)
		}
	}
	if (Rule{ExpiresAt: &exp}).Active(exp) {
		t.Error("active at its expiry")
	}
}

func TestCovers(t *testing.T) {
	r := Rule{AgentID: "a", Categories: []profile.Category{profile.CategoryStyle},
		Scopes: []Pattern{PatternOwnAgent, PatternAnyWorkspace}}
	normal := profile.SensitivityNormal
	for _, tc := range []struct {
		c    profile.Category
		s    profile.Scope
		sens profile.Sensitivity
		want bool
	}{
		{profile.CategoryStyle, profile.AgentScope("a"), normal, true},
		{profile.CategoryStyle, profile.Scope{Kind: profile.ScopeWorkspace, ID: "w"}, normal, true},
		{profile.CategoryStyle, profile.AgentScope("b"), normal, false}, // another agent's scope
		{profile.CategoryStyle, profile.Scope{Kind: profile.ScopeUser}, normal, false},
		{profile.CategoryPreference, profile.AgentScope("a"), normal, false},
		{profile.CategoryStyle, profile.AgentScope("a"), profile.SensitivityRestricted, false},
		{profile.CategoryStyle, profile.AgentScope("a"), profile.SensitivityPublic, false},
	} {
		if got := r.Covers(tc.c, tc.s, tc.sens); got != tc.want {
			t.Errorf("Covers(%s, %v, %s) = %v", tc.c, tc.s, tc.sens, got)
		}
	}
}
