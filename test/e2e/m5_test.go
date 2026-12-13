//go:build e2e

package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/vibed-project/StewarD/internal/oidcfake"
)

func ownerOf(t *testing.T, s sharedServer, session string) string {
	t.Helper()
	var me struct {
		User struct {
			OwnerID string `json:"owner_id"`
		}
	}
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

// M5: a user exports, erases the account, signs in again and imports the
// file: the entries come back, the old ledger is kept read-only and
// linked from the new one. The real binary on Postgres.
func TestM5ExportEraseImport(t *testing.T) {
	s := startShared(t)
	id := oidcfake.Identity{Subject: "dee", Name: "Dee", Groups: []string{"team-data"}}
	dee := s.signIn(t, id)
	s.mustCreate(t, "/v1/entries", dee, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": "Short."}})
	file := exportFile(t, s, dee)
	owner := ownerOf(t, s, dee)
	if code := s.call(t, "POST", "/v1/me/erase", dee, map[string]any{"confirm": owner}, nil); code != http.StatusNoContent {
		t.Fatalf("erase: %d", code)
	}
	dee = s.signIn(t, id)
	var res struct {
		Entries    int
		ImportHead struct {
			OwnerID string `json:"owner_id"`
			Seq     int
		} `json:"import_head"`
	}
	if code := s.call(t, "POST", "/v1/import", dee, json.RawMessage(file), &res); code != 200 || res.Entries != 1 || res.ImportHead.OwnerID != owner || res.ImportHead.Seq != 1 {
		t.Fatalf("import: %d %+v", code, res)
	}
	var list struct {
		Entries []struct{ Value struct{ Text string } }
	}
	if s.call(t, "GET", "/v1/entries", dee, nil, &list); len(list.Entries) != 1 || list.Entries[0].Value.Text != "Short." {
		t.Errorf("entries after import: %+v", list)
	}
	var imp struct {
		Ledgers []struct {
			Count  int
			Verify struct{ OK bool }
		}
	}
	if s.call(t, "GET", "/v1/ledger/imported", dee, nil, &imp); len(imp.Ledgers) != 1 || imp.Ledgers[0].Count != 1 || !imp.Ledgers[0].Verify.OK {
		t.Errorf("imported ledgers: %+v", imp)
	}
	if code := s.call(t, "POST", "/v1/import", dee, json.RawMessage(file), nil); code != 409 {
		t.Errorf("second import: %d", code)
	}
	// Erasing again removes the imported ledger too.
	if code := s.call(t, "POST", "/v1/me/erase", dee, map[string]any{"confirm": owner}, nil); code != http.StatusNoContent {
		t.Fatalf("second erase: %d", code)
	}
	dee = s.signIn(t, id)
	if s.call(t, "GET", "/v1/ledger/imported", dee, nil, &imp); len(imp.Ledgers) != 0 {
		t.Errorf("imported ledgers after erase: %+v", imp)
	}
}

func exportFile(t *testing.T, s sharedServer, session string) []byte {
	t.Helper()
	req, _ := http.NewRequest("POST", s.base+"/v1/export", nil)
	req.AddCookie(&http.Cookie{Name: "steward_session", Value: session})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("export: %d %s", resp.StatusCode, b)
	}
	return b
}
