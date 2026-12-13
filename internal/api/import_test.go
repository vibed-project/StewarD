package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/importer"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
)

func exportBody(t *testing.T, e *env) []byte {
	t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/export", nil)
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return b
}

func TestImportLocal(t *testing.T) {
	src := setup(t)
	seedReads(t, src)
	file := exportBody(t, src)

	dst := setup(t)
	var res importer.Result
	if code := dst.do("POST", "/v1/import", json.RawMessage(file), &res); code != 200 || res.Entries == 0 || res.ImportHead == nil {
		t.Fatalf("import: %d %+v", code, res)
	}
	var mine, theirs struct{ Entries []any }
	src.do("GET", "/v1/entries?include_deleted=true", nil, &theirs)
	dst.do("GET", "/v1/entries?include_deleted=true", nil, &mine)
	if len(mine.Entries) != len(theirs.Entries) {
		t.Errorf("entries: %d imported, %d in the source", len(mine.Entries), len(theirs.Entries))
	}
	var imp struct {
		Ledgers []struct {
			OwnerID string `json:"owner_id"`
			Count   int
			Head    *ledger.Head
			Verify  ledger.Result
		}
	}
	if dst.do("GET", "/v1/ledger/imported", nil, &imp); len(imp.Ledgers) != 1 || !imp.Ledgers[0].Verify.OK ||
		*imp.Ledgers[0].Head != (ledger.Head{Seq: res.ImportHead.Seq, Hash: res.ImportHead.Hash}) {
		t.Errorf("imported ledgers = %+v", imp)
	}
	var recs struct{ Events []ledger.Event }
	if dst.do("GET", "/v1/ledger?kind=import", nil, &recs); len(recs.Events) != 1 || recs.Events[0].ImportHead == nil {
		t.Errorf("import records = %+v", recs.Events)
	}

	var eb errBody
	if code := dst.do("POST", "/v1/import", json.RawMessage(file), &eb); code != 409 {
		t.Errorf("second import: %d %+v", code, eb)
	}
	empty := setup(t)
	bad := strings.Replace(string(file), `"purpose": "`, `"purpose": "x`, 1)
	if code := empty.do("POST", "/v1/import", json.RawMessage(bad), &eb); code != 400 || !strings.Contains(eb.Error.Message, "does not verify") {
		t.Errorf("tampered: %d %+v", code, eb)
	}
	if code := empty.do("POST", "/v1/import", json.RawMessage(`{"format":"other"}`), &eb); code != 400 {
		t.Errorf("not an export: %d", code)
	}
}

// In shared mode a user imports into their own profile; org entries in
// the file are skipped and listed.
func TestImportShared(t *testing.T) {
	src := setup(t)
	src.create(entry("user", "style", "tone", "Terse."))
	if _, err := src.st.CreateEntry(ctx, "local", profile.Entry{Scope: profile.OrgScope(), Category: profile.CategoryBoundary,
		Value: profile.Value{Text: "No PII."}, Sensitivity: profile.SensitivityNormal, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	file := exportBody(t, src)

	f := setupSharedAPI(t)
	bo := f.signIn(t, "bo", "team-data")
	m := f.json(t, "POST", "/v1/import", bo, string(file), 200)
	if m["entries"].(float64) != 1 || len(m["skipped"].([]any)) != 1 {
		t.Errorf("result = %v", m)
	}
	f.json(t, "POST", "/v1/import", bo, string(file), 409)
	if es := f.json(t, "GET", "/v1/entries", bo, "", 200)["entries"].([]any); len(es) != 1 {
		t.Errorf("bo's entries = %v", es)
	}

	// The org's entries go in through an org admin; members and team
	// admins may not.
	lead := f.signIn(t, "ada", "team-platform", "team-platform-leads")
	root := f.signIn(t, "root", "steward-admins")
	f.json(t, "POST", "/v1/org/import", bo, string(file), 403)
	f.json(t, "POST", "/v1/org/import", lead, string(file), 403)
	if m := f.json(t, "POST", "/v1/org/import", root, string(file), 200); m["entries"].(float64) != 1 || m["event"] != nil {
		t.Errorf("org import = %v", m)
	}
	if es := f.json(t, "GET", "/v1/org/entries", bo, "", 200)["entries"].([]any); len(es) != 1 {
		t.Errorf("org entries = %v", es)
	}
	f.json(t, "POST", "/v1/org/import", root, string(file), 409)
	// The file has no team entries: the team stays empty, and a member
	// cannot import into it.
	f.json(t, "POST", "/v1/teams/platform/import", root, string(file), 403)
	if m := f.json(t, "POST", "/v1/teams/platform/import", lead, string(file), 200); m["entries"].(float64) != 0 {
		t.Errorf("team import = %v", m)
	}
}
