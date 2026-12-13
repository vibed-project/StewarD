//go:build e2e

package e2e

import (
	"net/http"
	"testing"

	"github.com/vibed-project/StewarD/internal/oidcfake"
)

func ownerOf(t *testing.T, s sharedServer, session string) string {
	t.Helper()
	var me struct{ User struct{ OwnerID string `json:"owner_id"` } }
	if code := s.call(t, "GET", "/v1/me", session, nil, &me); code != 200 {
		t.Fatalf("GET /v1/me: %d", code)
	}
	return me.User.OwnerID
}

// signInRefused runs a login that must end without a session.
func signInRefused(t *testing.T, s sharedServer, id oidcfake.Identity) int {
	t.Helper()
	s.idp.SetUser(id)
	resp, err := noRedirect.Get(s.base + "/v1/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp, err = noRedirect.Get(resp.Header.Get("Location")); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp, err = noRedirect.Get(resp.Header.Get("Location")); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == "steward_session" && c.Value != "" {
			t.Errorf("%s got a session", id.Subject)
		}
	}
	return resp.StatusCode
}

// M5: a user erases their own account; an org admin offboards a
// disabled user. The real binary on Postgres, through the HTTP API.
func TestM5EraseAccounts(t *testing.T) {
	s := startShared(t)
	adaID := oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"steward-admins"}}
	boID := oidcfake.Identity{Subject: "bo", Name: "Bo", Groups: []string{"team-data"}}
	cyID := oidcfake.Identity{Subject: "cy", Name: "Cy", Groups: []string{"team-data"}}
	ada, bo, cy := s.signIn(t, adaID), s.signIn(t, boID), s.signIn(t, cyID)
	for _, u := range []string{ada, bo, cy} {
		s.mustCreate(t, "/v1/entries", u, map[string]any{"scope": "user", "category": "context", "value": map[string]any{"text": "mine"}})
		if code := s.call(t, "POST", "/v1/export", u, nil, nil); code != 200 {
			t.Fatalf("export: %d", code)
		}
	}
	bob, cyOwner := ownerOf(t, s, bo), ownerOf(t, s, cy)

	// Bo erases himself: signed out, and signing in again starts empty.
	if code := s.call(t, "POST", "/v1/me/erase", bo, map[string]any{"confirm": "user:wrong"}, nil); code != 400 {
		t.Errorf("wrong confirm: %d", code)
	}
	if code := s.call(t, "POST", "/v1/me/erase", bo, map[string]any{"confirm": bob}, nil); code != http.StatusNoContent {
		t.Fatalf("erase bo: %d", code)
	}
	if code := s.call(t, "GET", "/v1/me", bo, nil, nil); code != 401 {
		t.Errorf("bo's old session after erase: %d", code)
	}
	bo = s.signIn(t, boID)
	var list struct{ Entries []any }
	var led struct{ Events []any }
	s.call(t, "GET", "/v1/entries", bo, nil, &list)
	s.call(t, "GET", "/v1/ledger", bo, nil, &led)
	if ownerOf(t, s, bo) != bob || len(list.Entries) != 0 || len(led.Events) != 0 {
		t.Errorf("bo after erase: %d entries, %d records", len(list.Entries), len(led.Events))
	}

	// Ada offboards Cy: only once Cy is disabled; Cy cannot sign in again.
	if code := s.call(t, "POST", "/v1/users/"+cyOwner+"/erase", ada, map[string]any{"confirm": cyOwner}, nil); code != 409 {
		t.Errorf("erase an enabled user: %d", code)
	}
	if code := s.call(t, "POST", "/v1/users/"+cyOwner+"/erase", bo, map[string]any{"confirm": cyOwner}, nil); code != 403 {
		t.Errorf("a non-admin erases cy: %d", code)
	}
	if code := s.call(t, "POST", "/v1/users/"+cyOwner+"/disable", ada, nil, nil); code != 200 {
		t.Fatalf("disable cy: %d", code)
	}
	if code := s.call(t, "POST", "/v1/users/"+cyOwner+"/erase", ada, map[string]any{"confirm": cyOwner}, nil); code != http.StatusNoContent {
		t.Fatalf("erase cy: %d", code)
	}
	var users struct {
		Users []struct {
			OwnerID  string `json:"owner_id"`
			Name     string
			Disabled bool
		}
	}
	s.call(t, "GET", "/v1/users", ada, nil, &users)
	for _, u := range users.Users {
		if u.OwnerID == cyOwner && (!u.Disabled || u.Name != "") {
			t.Errorf("cy after erase: %+v", u)
		}
	}
	signInRefused(t, s, cyID)

	// Ada's own data and chain are untouched.
	var r struct {
		OK    bool
		Count int
	}
	if s.call(t, "GET", "/v1/ledger/verify", ada, nil, &r); !r.OK || r.Count != 1 {
		t.Errorf("ada's chain: %+v", r)
	}
	if s.call(t, "GET", "/v1/entries", ada, nil, &list); len(list.Entries) != 1 {
		t.Errorf("ada's entries: %v", list.Entries)
	}
}
