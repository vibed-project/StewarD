package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportCommand(t *testing.T) {
	src := seed(t)
	file := filepath.Join(t.TempDir(), "export.json")
	if code, _, e := runCmd(t, "export", "--db", src, "--out", file); code != 0 {
		t.Fatalf("export: %d %s", code, e)
	}
	db := filepath.Join(t.TempDir(), "new", "steward.db")
	code, out, e := runCmd(t, "import", file, "--db", db)
	if code != 0 || !strings.Contains(out, "Imported 1 entry (1 version) from local.") ||
		!strings.Contains(out, "Kept 1 ledger read-only") || !strings.Contains(out, "Import record #1 links to local record #") {
		t.Fatalf("import: %d %q %q", code, out, e)
	}
	code, out, _ = runCmd(t, "ledger", "verify", "--db", db)
	if code != 0 || !strings.Contains(out, "OK: 1 records verified.") || !strings.Contains(out, "OK: imported ledger of local, ") {
		t.Errorf("verify: %d %q", code, out)
	}
	code, out, _ = runCmd(t, "ledger", "verify", "--db", db, "--json")
	var res struct {
		OK       bool `json:"ok"`
		Imported []struct {
			OwnerID string `json:"owner_id"`
			OK      bool   `json:"ok"`
		} `json:"imported"`
	}
	if err := json.Unmarshal([]byte(out), &res); code != 0 || err != nil || !res.OK || len(res.Imported) != 1 ||
		res.Imported[0].OwnerID != "local" || !res.Imported[0].OK {
		t.Errorf("verify --json: %d %v %s", code, err, out)
	}
	if code, _, e := runCmd(t, "import", file, "--db", db); code != 1 || !strings.Contains(e, "needs an empty profile") {
		t.Errorf("second import: %d %q", code, e)
	}
	if code, _, e := runCmd(t, "import", "--db", db); code != 2 || !strings.Contains(e, "usage: stewardd import") {
		t.Errorf("no file: %d %q", code, e)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte(`{"format":"steward-export/1","space":"user","owner_id":"local"}`), 0o600)
	if code, _, e := runCmd(t, "import", bad, "--db", filepath.Join(t.TempDir(), "x.db")); code != 1 || !strings.Contains(e, "invalid export") {
		t.Errorf("bad file: %d %q", code, e)
	}
}

// An imported ledger that is removed (or swapped) no longer matches the
// import record that names it.
func TestLedgerVerifyImportLink(t *testing.T) {
	src := seed(t)
	file := filepath.Join(t.TempDir(), "export.json")
	if code, _, e := runCmd(t, "export", "--db", src, "--out", file); code != 0 {
		t.Fatalf("export: %d %s", code, e)
	}
	db := filepath.Join(t.TempDir(), "steward.db")
	if code, _, e := runCmd(t, "import", file, "--db", db); code != 0 {
		t.Fatalf("import: %d %s", code, e)
	}
	st, err := openStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TRIGGER imported_ledgers_no_delete`, `DELETE FROM imported_ledgers`} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	code, out, _ := runCmd(t, "ledger", "verify", "--db", db)
	if code != 1 || !strings.Contains(out, "BROKEN at seq 1: the import record names local's head") {
		t.Errorf("verify: %d %q", code, out)
	}
}
