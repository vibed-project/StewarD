package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/oidcfake"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

var roles = identity.RoleConfig{
	AllowedGroups: []string{"steward-users"},
	OrgAdmin:      []string{"steward-admins"},
	Teams: map[string]identity.TeamGroups{
		"platform": {Members: []string{"team-platform"}, Admins: []string{"platform-leads"}},
		"data":     {Members: []string{"team-data"}},
	},
}

type fixture struct {
	idp   *oidcfake.Server
	st    *sqlite.Store
	login *Login
	clock *clock
}

func setup(t *testing.T) fixture { return setupScopes(t, nil) }

// setupScopes requests the extra scopes at login.
func setupScopes(t *testing.T, extra []string) fixture {
	t.Helper()
	idp := oidcfake.New("steward", "s3cret")
	t.Cleanup(idp.Close)
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	// The fake provider signs with the real time; the clock starts there.
	c := &clock{t: time.Now().UTC()}
	l, err := NewLogin(ctx, Config{Issuer: idp.URL, ClientID: "steward", ClientSecret: "s3cret",
		RedirectURL: "https://steward.example.org/v1/auth/callback", Roles: roles, HTTPClient: idp.Client(),
		ExtraScopes: extra}, st, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{idp: idp, st: st, login: l, clock: c}
}

// authorize runs Begin and the provider's authorize step, and returns
// the code and state the callback would receive.
func (f fixture) authorize(t *testing.T) (code, state string) {
	t.Helper()
	to, err := f.login.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := *f.idp.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Get(to)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize: %d %v", resp.StatusCode, err)
	}
	if back.Host != "steward.example.org" || back.Path != "/v1/auth/callback" {
		t.Fatalf("redirected to %s", back)
	}
	return back.Query().Get("code"), back.Query().Get("state")
}

func (f fixture) signIn(t *testing.T, id oidcfake.Identity) (string, store.User, error) {
	t.Helper()
	f.idp.SetUser(id)
	code, state := f.authorize(t)
	return f.login.Finish(ctx, code, state)
}

func TestLoginCreatesUserAndSession(t *testing.T) {
	f := setup(t)
	cookie, u, err := f.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada",
		Groups: []string{"steward-users", "platform-leads", "steward-admins"}})
	if err != nil {
		t.Fatal(err)
	}
	if u.OwnerID != identity.UserOwnerID(f.idp.URL, "ada") || u.Name != "Ada" || u.SoleTeam() != "platform" ||
		!slices.Equal(u.Roles, []string{"org_admin", "team_admin:platform"}) || u.Issuer != f.idp.URL || u.Subject != "ada" {
		t.Fatalf("user = %+v", u)
	}
	if len(cookie) != 43 {
		t.Errorf("cookie value %q", cookie)
	}
	got, err := f.login.Sessions().Lookup(ctx, cookie)
	if err != nil || got.OwnerID != u.OwnerID {
		t.Fatalf("lookup = %+v, %v", got, err)
	}
	// The cookie value itself is not stored.
	if _, err := f.st.GetSession(ctx, cookie); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("session stored under the cookie value: %v", err)
	}

	// A second login updates team and roles from the new groups.
	_, u2, err := f.signIn(t, oidcfake.Identity{Subject: "ada", Claims: map[string]any{"preferred_username": "ada.l"},
		Groups: []string{"steward-users", "team-data"}})
	if err != nil || u2.OwnerID != u.OwnerID || u2.SoleTeam() != "data" || len(u2.Roles) != 0 || u2.Name != "ada.l" {
		t.Errorf("second login = %+v, %v", u2, err)
	}
	// Groups of two teams make a member of both (ADR-0023); leaving one
	// takes effect at the next login.
	_, u3, err := f.signIn(t, oidcfake.Identity{Subject: "ada", Groups: []string{"steward-users", "team-data", "platform-leads"}})
	if err != nil || fmt.Sprint(u3.TeamIDs) != "[data platform]" || fmt.Sprint(u3.Roles) != "[team_admin:platform]" {
		t.Errorf("two teams = %+v, %v", u3, err)
	}
	stored, _ := f.st.GetUser(ctx, u.OwnerID)
	if fmt.Sprint(stored.TeamIDs) != "[data platform]" {
		t.Errorf("stored teams = %v", stored.TeamIDs)
	}
}

func TestLoginGroupsClaimForms(t *testing.T) {
	f := setup(t)
	if _, u, err := f.signIn(t, oidcfake.Identity{Subject: "s", Claims: map[string]any{"groups": "steward-users"}}); err != nil || u.Name != "s" {
		t.Errorf("single-string groups claim: %+v %v", u, err)
	}
}

func TestLoginRefusals(t *testing.T) {
	f := setup(t)
	if _, _, err := f.signIn(t, oidcfake.Identity{Subject: "bo", Name: "Bo", Groups: []string{"steward-users"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.SetUserDisabled(ctx, identity.UserOwnerID(f.idp.URL, "bo"), true); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		id   oidcfake.Identity
		code string
	}{
		{"not in allowed groups", oidcfake.Identity{Subject: "eve", Groups: []string{"team-data"}}, "not_allowed"},
		{"no groups claim", oidcfake.Identity{Subject: "eve"}, "not_allowed"},
		{"disabled", oidcfake.Identity{Subject: "bo", Name: "Bo B.", Groups: []string{"steward-users"}}, "disabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := f.signIn(t, tt.id)
			if code, ok := Refusal(err); !ok || code != tt.code {
				t.Errorf("err = %v, want refusal %s", err, tt.code)
			}
		})
	}
	// Refused logins stored nothing: no new users, Bo unchanged.
	users, _ := f.st.ListUsers(ctx)
	if len(users) != 1 || users[0].Name != "Bo" {
		t.Errorf("users = %+v", users)
	}
}

func TestLoginRejectsBadStateAndTokens(t *testing.T) {
	f := setup(t)
	f.idp.SetUser(oidcfake.Identity{Subject: "ada", Groups: []string{"steward-users"}})

	code, state := f.authorize(t)
	if _, _, err := f.login.Finish(ctx, code, "forged"); !errors.Is(err, ErrBadState) {
		t.Errorf("unknown state: %v", err)
	}
	if _, _, err := f.login.Finish(ctx, code, state); err != nil {
		t.Fatalf("good login: %v", err)
	}
	if _, _, err := f.login.Finish(ctx, code, state); !errors.Is(err, ErrBadState) {
		t.Errorf("state reused: %v", err)
	}

	code, state = f.authorize(t)
	f.clock.add(LoginStateTTL)
	if _, _, err := f.login.Finish(ctx, code, state); !errors.Is(err, ErrBadState) {
		t.Errorf("expired state: %v", err)
	}
	f.clock.add(-LoginStateTTL)

	for name, faults := range map[string]oidcfake.Faults{
		"wrong nonce":    {WrongNonce: true},
		"wrong audience": {WrongAudience: true},
		"expired token":  {Expired: true},
	} {
		t.Run(name, func(t *testing.T) {
			f.idp.SetFaults(faults)
			defer f.idp.SetFaults(oidcfake.Faults{})
			code, state := f.authorize(t)
			if _, _, err := f.login.Finish(ctx, code, state); !errors.Is(err, ErrBadToken) {
				t.Errorf("err = %v, want ErrBadToken", err)
			}
		})
	}
	// The provider checks PKCE: a code exchanged without the right
	// verifier fails, so a stolen code alone is useless.
	code, _ = f.authorize(t)
	if _, err := f.login.oauth.Exchange(ctx, code); err == nil {
		t.Error("code exchanged without the PKCE verifier")
	}
	if users, _ := f.st.ListUsers(ctx); len(users) != 1 {
		t.Errorf("users = %+v", users)
	}
}

func TestSessionExpiry(t *testing.T) {
	f := setup(t)
	s := f.login.Sessions()
	cookie, u, err := f.signIn(t, oidcfake.Identity{Subject: "ada", Groups: []string{"steward-users"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup(ctx, ""); !errors.Is(err, ErrNoSession) {
		t.Errorf("empty cookie: %v", err)
	}
	if _, err := s.Lookup(ctx, "not-a-session"); !errors.Is(err, ErrNoSession) {
		t.Errorf("unknown cookie: %v", err)
	}

	// Used every 90 minutes, it stays alive until 12 hours after login.
	for i := 0; i < 7; i++ {
		f.clock.add(90 * time.Minute)
		if _, err := s.Lookup(ctx, cookie); err != nil {
			t.Fatalf("lookup after %d×90m: %v", i+1, err)
		}
	}
	f.clock.add(90 * time.Minute) // 12h after login
	if _, err := s.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Errorf("past the absolute limit: %v", err)
	}

	// Idle for two hours ends it.
	cookie, _, _ = f.signIn(t, oidcfake.Identity{Subject: "ada", Groups: []string{"steward-users"}})
	f.clock.add(SessionIdle)
	if _, err := s.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Errorf("idle session: %v", err)
	}

	// End and disabling end it.
	cookie, _, _ = f.signIn(t, oidcfake.Identity{Subject: "ada", Groups: []string{"steward-users"}})
	if err := s.End(ctx, cookie); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Errorf("ended session: %v", err)
	}
	cookie, _, _ = f.signIn(t, oidcfake.Identity{Subject: "ada", Groups: []string{"steward-users"}})
	if _, err := f.st.SetUserDisabled(ctx, u.OwnerID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Errorf("disabled user's session: %v", err)
	}
}

func TestCleanup(t *testing.T) {
	f := setup(t)
	s := f.login.Sessions()
	if _, _, err := f.signIn(t, oidcfake.Identity{Subject: "ada", Groups: []string{"steward-users"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.login.Begin(ctx); err != nil { // an abandoned login
		t.Fatal(err)
	}
	f.clock.add(SessionIdle)
	if err := s.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.st.DeleteSessions(ctx, f.clock.Now().Add(time.Hour), f.clock.Now().Add(time.Hour)); n != 0 {
		t.Errorf("%d sessions left after cleanup", n)
	}
	if n, _ := f.st.DeleteLoginStates(ctx, f.clock.Now().Add(time.Hour)); n != 0 {
		t.Errorf("%d login states left after cleanup", n)
	}
}

// A provider that sends groups only for the "groups" scope (Dex, Okta)
// needs it in ExtraScopes; without it, nobody gets past allowed_groups.
func TestLoginExtraScopes(t *testing.T) {
	ada := oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"steward-users", "steward-admins", "team-data"}}

	without := setup(t)
	without.idp.SetFaults(oidcfake.Faults{GroupsNeedScope: true})
	if _, _, err := without.signIn(t, ada); !errors.Is(err, identity.ErrNotAllowed) {
		t.Errorf("without the groups scope: %v", err)
	}

	with := setupScopes(t, []string{"groups", "openid", "email"})
	with.idp.SetFaults(oidcfake.Faults{GroupsNeedScope: true})
	to, err := with.login.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(to)
	if got := u.Query().Get("scope"); got != "openid profile groups email" {
		t.Errorf("scope = %q", got)
	}
	_, user, err := with.signIn(t, ada)
	if err != nil || user.SoleTeam() != "data" || !slices.Equal(user.Roles, []string{"org_admin"}) {
		t.Errorf("with the groups scope = %+v, %v", user, err)
	}
}

func TestCheckScopes(t *testing.T) {
	if err := CheckScopes([]string{"groups", "offline_access", "api://x/.default"}); err != nil {
		t.Error(err)
	}
	for _, bad := range [][]string{{""}, {"a b"}, {`a"b`}, {`a\b`}, {"grüße"}, {"groups", "groups"}, {strings.Repeat("a", 129)}} {
		if err := CheckScopes(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestNewLoginChecksConfig(t *testing.T) {
	idp := oidcfake.New("steward", "x")
	defer idp.Close()
	st, _ := sqlite.Open(ctx, filepath.Join(t.TempDir(), "s.db"), sqlite.Options{})
	defer st.Close()
	bad := roles
	bad.Teams = map[string]identity.TeamGroups{"a": {Members: []string{""}}}
	for name, cfg := range map[string]Config{
		"no issuer":       {ClientID: "steward", RedirectURL: "https://x/cb"},
		"no redirect":     {Issuer: idp.URL, ClientID: "steward"},
		"bad roles":       {Issuer: idp.URL, ClientID: "steward", RedirectURL: "https://x/cb", Roles: bad, HTTPClient: idp.Client()},
		"issuer mismatch": {Issuer: idp.URL + "/other", ClientID: "steward", RedirectURL: "https://x/cb", HTTPClient: idp.Client()},
		"bad scope":       {Issuer: idp.URL, ClientID: "steward", RedirectURL: "https://x/cb", HTTPClient: idp.Client(), ExtraScopes: []string{"a b"}},
	} {
		if _, err := NewLogin(ctx, cfg, st, nil); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
