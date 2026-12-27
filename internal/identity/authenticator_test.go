package identity

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/store"
)

func TestSharedKeys(t *testing.T) {
	s := openStore(t)
	for _, u := range []store.User{
		{OwnerID: "user:a", Issuer: "https://idp", Subject: "a", Name: "Ada"},
		{OwnerID: "user:b", Issuer: "https://idp", Subject: "b", Name: "Bo"},
	} {
		if _, err := s.UpsertUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	aKey, ak, err := IssueKey(ctx, s, "user:a", "claude-code", "")
	if err != nil {
		t.Fatal(err)
	}
	bKey, bk, _ := IssueKey(ctx, s, "user:b", "claude-code", "")
	if _, err := s.SetUserDisabled(ctx, "user:b", true); err != nil {
		t.Fatal(err)
	}
	orphan, _, _ := IssueKey(ctx, s, "local", "x", "") // owner is not a user
	unknown, _ := MintKey()

	tests := []struct {
		name, key, agent string
		want             KeyCheck
		wantOwner        string
		wantKeyID        string
	}{
		{"no key", "", "", KeyNone, "", ""},
		{"malformed", "stwd_nope", "", KeyUnknown, "", ""},
		{"unknown", unknown, "", KeyUnknown, "", ""},
		{"owner from the key", aKey, "", KeyApproved, "user:a", ak.ID},
		{"wrong agent", aKey, "codex", KeyWrongAgent, "user:a", ak.ID},
		{"disabled user counts as revoked", bKey, "", KeyRevoked, "user:b", bk.ID},
		{"owner is not a user", orphan, "", KeyUnknown, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := SharedKeys{}.Authenticate(ctx, s, tt.key, tt.agent)
			if err != nil || a.Check != tt.want || a.OwnerID != tt.wantOwner || (a.Key == nil) != (tt.wantKeyID == "") ||
				(a.Key != nil && a.Key.ID != tt.wantKeyID) {
				t.Errorf("Authenticate = %+v, %v; want %s owner %q key %q", a, err, tt.want, tt.wantOwner, tt.wantKeyID)
			}
		})
	}
	// Local mode never sees another owner's key.
	if a, _ := (OwnerKeys{OwnerID: "local"}).Authenticate(ctx, s, aKey, ""); a.Check != KeyUnknown {
		t.Errorf("OwnerKeys found another owner's key: %+v", a)
	}
}

func TestUserOwnerID(t *testing.T) {
	a := UserOwnerID("https://idp", "alice")
	if !strings.HasPrefix(a, "user:") || len(a) != 5+32 || strings.ToLower(a) != a {
		t.Fatalf("owner id %q", a)
	}
	for _, other := range []string{UserOwnerID("https://idp", "alice2"), UserOwnerID("https://idp2", "alice"), UserOwnerID("https://idp\nalice", "")} {
		if other == a {
			t.Errorf("collision with %q", other)
		}
	}
	if UserOwnerID("https://idp", "alice") != a {
		t.Error("not deterministic")
	}
}

func TestRoleConfig(t *testing.T) {
	cfg := RoleConfig{
		AllowedGroups: []string{"steward-users"},
		OrgAdmin:      []string{"steward-admins"},
		Teams: map[string]TeamGroups{
			"platform": {Members: []string{"team-platform"}, Admins: []string{"platform-leads"}},
			"data":     {Members: []string{"team-data"}},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		groups    []string
		wantTeams string
		wantRoles []string
		wantErr   error
	}{
		{"not in allowed groups", []string{"team-platform"}, "[]", nil, ErrNotAllowed},
		{"member, no team", []string{"steward-users"}, "[]", []string{}, nil},
		{"team member", []string{"steward-users", "team-data"}, "[data]", []string{}, nil},
		{"team admin is a member", []string{"steward-users", "platform-leads"}, "[platform]", []string{"team_admin:platform"}, nil},
		{"admin and member group of one team", []string{"steward-users", "platform-leads", "team-platform"}, "[platform]", []string{"team_admin:platform"}, nil},
		{"org admin", []string{"steward-users", "steward-admins"}, "[]", []string{"org_admin"}, nil},
		{"org admin and team admin", []string{"steward-users", "steward-admins", "platform-leads"}, "[platform]", []string{"org_admin", "team_admin:platform"}, nil},
		{"two teams", []string{"steward-users", "team-data", "team-platform"}, "[data platform]", []string{}, nil},
		{"admin of one team, member of another", []string{"steward-users", "team-data", "platform-leads"}, "[data platform]", []string{"team_admin:platform"}, nil},
		{"unknown groups ignored", []string{"steward-users", "other"}, "[]", []string{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			teams, roles, err := cfg.Map(tt.groups)
			if !errors.Is(err, tt.wantErr) || fmt.Sprint(teams) != tt.wantTeams || !slices.Equal(roles, tt.wantRoles) {
				t.Errorf("Map = %v %v %v; want %s %v %v", teams, roles, err, tt.wantTeams, tt.wantRoles, tt.wantErr)
			}
		})
	}
	// A group may map to several teams (ADR-0023).
	shared := RoleConfig{Teams: map[string]TeamGroups{"a": {Members: []string{"g"}}, "b": {Admins: []string{"g"}}}}
	if err := shared.Validate(); err != nil {
		t.Errorf("group in two teams: %v", err)
	}
	if teams, roles, _ := shared.Map([]string{"g"}); fmt.Sprint(teams, roles) != "[a b] [team_admin:b]" {
		t.Errorf("group in two teams: %v %v", teams, roles)
	}
	if _, _, err := (RoleConfig{}).Map(nil); err != nil {
		t.Errorf("no allowed groups means anyone: %v", err)
	}
	for name, bad := range map[string]RoleConfig{
		"bad team id":        {Teams: map[string]TeamGroups{"Platform Team": {Members: []string{"g"}}}},
		"team without group": {Teams: map[string]TeamGroups{"a": {}}},
		"empty group":        {Teams: map[string]TeamGroups{"a": {Members: []string{""}}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
