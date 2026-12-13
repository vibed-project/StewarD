package api

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
)

func TestForgetLocal(t *testing.T) {
	e := setup(t)
	a := e.create(entry("user", "style", "tone", "Terse."))
	var upd profile.Entry
	if code := e.do("PUT", "/v1/entries/"+a.ID, map[string]any{"scope": "user", "category": "style", "key": "tone",
		"value": map[string]any{"text": "Terser."}, "version": 1}, &upd); code != 200 {
		t.Fatalf("update: %d", code)
	}

	var eb errBody
	if code := e.do("DELETE", "/v1/entries/"+a.ID+"?version=1&forget=true", nil, &eb); code != http.StatusConflict {
		t.Errorf("stale version: %d %+v", code, eb)
	}
	if code := e.do("DELETE", "/v1/entries/"+a.ID+"?version=2&forget=maybe", nil, nil); code != 400 {
		t.Errorf("forget=maybe: %d", code)
	}
	var out struct {
		Forgotten ledger.EntryRef
		Scrubbed  bool
	}
	if code := e.do("DELETE", "/v1/entries/"+a.ID+"?version=2&forget=true", nil, &out); code != 200 ||
		out.Forgotten != (ledger.EntryRef{ID: a.ID, Version: 2}) || !out.Scrubbed {
		t.Fatalf("forget: %d %+v", code, out)
	}
	for _, path := range []string{"/v1/entries/" + a.ID, "/v1/entries/" + a.ID + "/versions/1"} {
		if code := e.do("GET", path, nil, nil); code != 404 {
			t.Errorf("GET %s after forget: %d", path, code)
		}
	}
	var f struct{ Events []ledger.Event }
	if e.do("GET", "/v1/ledger?kind=forget", nil, &f); len(f.Events) != 1 || f.Events[0].Entries[0].ID != a.ID {
		t.Errorf("forget records: %+v", f.Events)
	}

	// A soft-deleted entry is forgotten at its deletion version.
	b := e.create(entry("user", "context", "", "Old job."))
	var del profile.Entry
	e.do("DELETE", "/v1/entries/"+b.ID+"?version=1", nil, &del)
	if code := e.do("DELETE", "/v1/entries/"+b.ID+"?version="+strconv.Itoa(del.Version)+"&forget=true", nil, &out); code != 200 {
		t.Errorf("forget a deleted entry: %d", code)
	}
	var r ledger.Result
	if e.do("GET", "/v1/ledger/verify", nil, &r); !r.OK || r.Count != 2 {
		t.Errorf("verify: %+v", r)
	}
}

func TestForgetShared(t *testing.T) {
	f := setupSharedAPI(t)
	ada := f.signIn(t, "ada", "team-platform", "team-platform-leads")
	bo := f.signIn(t, "bo", "team-platform")
	root := f.signIn(t, "root", "steward-admins")
	org := f.json(t, "POST", "/v1/org/entries", root, `{"scope":"org","category":"boundary","key":"pii","value":{"text":"No PII."}}`, 201)
	team := f.json(t, "POST", "/v1/teams/platform/entries", ada, `{"scope":"team","category":"context","value":{"text":"Go shop."}}`, 201)
	own := f.json(t, "POST", "/v1/entries", bo, `{"scope":"user","category":"style","value":{"text":"Mine."}}`, 201)
	id := func(m map[string]any) string { return m["id"].(string) }

	// Members cannot forget space entries; another user cannot forget bo's.
	f.json(t, "DELETE", "/v1/org/entries/"+id(org)+"?version=1&forget=true", ada, "", 403)
	f.json(t, "DELETE", "/v1/teams/platform/entries/"+id(team)+"?version=1&forget=true", bo, "", 403)
	f.json(t, "DELETE", "/v1/entries/"+id(own)+"?version=1&forget=true", ada, "", 404)

	f.json(t, "DELETE", "/v1/org/entries/"+id(org)+"?version=1&forget=true", root, "", 200)
	f.json(t, "DELETE", "/v1/teams/platform/entries/"+id(team)+"?version=1&forget=true", ada, "", 200)
	f.json(t, "GET", "/v1/org/entries/"+id(org), root, "", 404)
	f.json(t, "GET", "/v1/teams/platform/entries/"+id(team)+"/versions/1", ada, "", 404)
	// Space forgets go to no ledger.
	for _, c := range []string{root, ada} {
		if evs := f.json(t, "GET", "/v1/ledger", c, "", 200)["events"].([]any); len(evs) != 0 {
			t.Errorf("ledger after a space forget: %v", evs)
		}
	}
	f.json(t, "DELETE", "/v1/entries/"+id(own)+"?version=1&forget=true", bo, "", 200)
	if evs := f.json(t, "GET", "/v1/ledger?kind=forget", bo, "", 200)["events"].([]any); len(evs) != 1 {
		t.Errorf("bo's forget records: %v", evs)
	}
}
