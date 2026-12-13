package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
)

func TestExportLocal(t *testing.T) {
	e := setup(t)
	seedReads(t, e)

	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/export", nil)
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("export: %d %s", resp.StatusCode, b)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="steward-export-user-`) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("export may be cached")
	}
	var d export.Document
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if d.Mode != "local" || d.Space != export.SpaceUser || d.OwnerID != "local" || len(d.Ledger.Events) != 4 {
		t.Fatalf("export = %+v", d)
	}
	last := d.Ledger.Events[3]
	if last.Kind != ledger.KindExport || last.Client != ledger.ClientREST {
		t.Errorf("last event = %+v", last)
	}
	if rep, err := export.Verify(bytes.NewReader(b), nil); err != nil || !rep.OK {
		t.Errorf("verify = %+v, %v", rep, err)
	}

	// The export shows in the ledger under its kind, not as an agent.
	var f struct{ Events []ledger.Event }
	if e.do("GET", "/v1/ledger?kind=export", nil, &f); len(f.Events) != 1 {
		t.Errorf("kind=export: %d events", len(f.Events))
	}
	if e.do("GET", "/v1/ledger?kind=check", nil, &f); len(f.Events) != 0 {
		t.Errorf("kind=check lists the export: %+v", f.Events)
	}
	if e.do("GET", "/v1/ledger?kind=read", nil, &f); len(f.Events) != 3 {
		t.Errorf("kind=read: %d events", len(f.Events))
	}
	if code := e.do("GET", "/v1/ledger?kind=write", nil, nil); code != 400 {
		t.Errorf("kind=write: %d", code)
	}
	var ag struct{ Agents []consent.Agent }
	e.do("GET", "/v1/agents", nil, &ag)
	for _, a := range ag.Agents {
		if a.AgentID == ledger.OwnerAgent {
			t.Errorf("the owner is listed as an agent: %+v", a)
		}
	}
	var r ledger.Result
	if e.do("GET", "/v1/ledger/verify", nil, &r); !r.OK || r.Head.Seq != 4 {
		t.Errorf("verify after export: %+v", r)
	}

	// GET is not an export, and the admin token is required.
	if code := e.do("GET", "/v1/export", nil, nil); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Errorf("GET /v1/export: %d", code)
	}
	noAuth, _ := http.Post(e.srv.URL+"/v1/export", "application/json", nil)
	noAuth.Body.Close()
	if noAuth.StatusCode != 401 {
		t.Errorf("export without token: %d", noAuth.StatusCode)
	}
}

func TestExportShared(t *testing.T) {
	f := setupSharedAPI(t)
	ada := f.signIn(t, "ada", "team-platform", "team-platform-leads")
	bo := f.signIn(t, "bo", "team-data")
	root := f.signIn(t, "root", "steward-admins")
	f.json(t, "POST", "/v1/entries", ada, `{"scope":"user","category":"style","key":"tone","value":{"text":"Terse."}}`, 201)
	f.json(t, "POST", "/v1/entries", bo, `{"scope":"user","category":"style","key":"tone","value":{"text":"Long."}}`, 201)
	f.json(t, "POST", "/v1/org/entries", root, `{"scope":"org","category":"boundary","key":"pii","value":{"text":"No PII."}}`, 201)
	f.json(t, "POST", "/v1/teams/platform/entries", ada, `{"scope":"team","category":"context","value":{"text":"Go shop."}}`, 201)

	own := func(cookie string) export.Document {
		resp := f.req(t, "POST", "/v1/export", cookie, "")
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("export: %d %s", resp.StatusCode, b)
		}
		var d export.Document
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		if rep, err := export.Verify(bytes.NewReader(b), nil); err != nil || !rep.OK {
			t.Errorf("verify = %+v, %v", rep, err)
		}
		return d
	}
	d := own(ada)
	if d.Mode != "shared" || d.OwnerID != identity.UserOwnerID(f.idp.URL, "ada") || len(d.EntryVersions) != 1 ||
		d.EntryVersions[0].Value.Text != "Terse." || len(d.Ledger.Events) != 1 {
		t.Errorf("ada's export = %+v", d)
	}
	if evs := f.json(t, "GET", "/v1/ledger", bo, "", 200)["events"].([]any); len(evs) != 0 {
		t.Errorf("ada's export landed in bo's ledger: %v", evs)
	}

	space := func(path, cookie string, want int) export.Document {
		resp := f.req(t, "POST", path, cookie, "")
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s: %d %s, want %d", path, resp.StatusCode, b, want)
		}
		var d export.Document
		if want == 200 {
			json.Unmarshal(b, &d)
		}
		return d
	}
	if d := space("/v1/org/export", root, 200); d.Space != export.SpaceOrg || d.OwnerID != "org" || len(d.EntryVersions) != 1 || d.Ledger != nil {
		t.Errorf("org export = %+v", d)
	}
	if d := space("/v1/teams/platform/export", ada, 200); d.Space != export.SpaceTeam || d.OwnerID != "team:platform" || len(d.EntryVersions) != 1 {
		t.Errorf("team export = %+v", d)
	}
	space("/v1/org/export", ada, 403)             // a member, not an org admin
	space("/v1/teams/platform/export", root, 403) // org admins do not administer teams
	space("/v1/teams/data/export", bo, 403)       // a member of data, not its admin
	space("/v1/export", "", 401)
	// Space exports leave no ledger events, and the admin's own ledger stays empty.
	if evs := f.json(t, "GET", "/v1/ledger", root, "", 200)["events"].([]any); len(evs) != 0 {
		t.Errorf("root's ledger after an org export = %v", evs)
	}
}
