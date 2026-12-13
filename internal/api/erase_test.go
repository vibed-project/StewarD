package api

import "testing"

// Erase runs on Postgres (internal/store/postgres, test/e2e); here the
// routes' checks before the store, and SQLite's refusal.
func TestEraseRoutes(t *testing.T) {
	f := setupSharedAPI(t)
	bo := f.signIn(t, "bo", "team-platform")
	root := f.signIn(t, "root", "steward-admins")
	boID := f.json(t, "GET", "/v1/me", bo, "", 200)["user"].(map[string]any)["owner_id"].(string)

	if m := f.json(t, "POST", "/v1/me/erase", bo, `{}`, 400); errCode(m) != "invalid" {
		t.Errorf("no confirm: %v", m)
	}
	f.json(t, "POST", "/v1/me/erase", bo, `{"confirm":"user:someone-else"}`, 400)
	f.json(t, "POST", "/v1/users/"+boID+"/erase", bo, `{"confirm":"`+boID+`"}`, 403)
	f.json(t, "POST", "/v1/users/org/erase", root, `{"confirm":"org"}`, 404)
	if m := f.json(t, "POST", "/v1/me/erase", bo, `{"confirm":"`+boID+`"}`, 501); errCode(m) != "unsupported" {
		t.Errorf("SQLite: %v", m)
	}
	// Nothing happened: bo is still signed in.
	f.json(t, "GET", "/v1/me", bo, "", 200)
}
