package main

import (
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
	if code, out, _ := runCmd(t, "ledger", "verify", "--db", db); code != 0 || !strings.Contains(out, "OK: 1 records verified.") {
		t.Errorf("verify: %d %q", code, out)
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
