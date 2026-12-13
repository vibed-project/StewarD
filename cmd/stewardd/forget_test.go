package main

import (
	"context"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

func entryID(t *testing.T, db string) string {
	t.Helper()
	st, err := sqlite.Open(context.Background(), db, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	es, err := st.ListEntries(context.Background(), ownerID, store.ListOptions{IncludeDeleted: true})
	if err != nil || len(es) != 1 {
		t.Fatalf("entries = %v, %v", es, err)
	}
	return es[0].ID
}

func TestForgetCommand(t *testing.T) {
	db := seed(t)
	id := entryID(t, db)

	withTerminal(t, false, "forget\n")
	if code, _, e := runCmd(t, "forget", id, "--db", db); code != 1 || !strings.Contains(e, "needs you at a terminal") {
		t.Errorf("without a terminal: %d %q", code, e)
	}
	withTerminal(t, true, "yes\n")
	if code, _, e := runCmd(t, "forget", id, "--db", db); code != 1 || !strings.Contains(e, "nothing was forgotten") {
		t.Errorf("wrong answer: %d %q", code, e)
	}
	if code, _, e := runCmd(t, "forget", "--db", db); code != 2 || !strings.Contains(e, "usage: stewardd forget") {
		t.Errorf("no id: %d %q", code, e)
	}
	if code, _, e := runCmd(t, "forget", "NOPE", "--db", db); code != 1 || !strings.Contains(e, `no entry "NOPE"`) {
		t.Errorf("unknown id: %d %q", code, e)
	}

	withTerminal(t, true, "forget\n")
	code, out, e := runCmd(t, "forget", id, "--db", db)
	if code != 0 || !strings.Contains(out, `"Brief."`) || !strings.Contains(out, "Forgot entry "+id+" (1 version(s))") {
		t.Fatalf("forget: %d %q %q", code, out, e)
	}
	st, _ := sqlite.Open(context.Background(), db, sqlite.Options{})
	defer st.Close()
	if _, err := st.GetEntry(context.Background(), ownerID, id); err != store.ErrNotFound {
		t.Errorf("entry after forget: %v", err)
	}
	evs, _ := st.ListEvents(context.Background(), ownerID, store.LedgerFilter{})
	if last := evs[len(evs)-1]; last.Kind != ledger.KindForget || last.Client != ledger.ClientCLI {
		t.Errorf("last event = %+v", last)
	}
	if code, out, _ := runCmd(t, "ledger", "verify", "--db", db); code != 0 || !strings.Contains(out, "OK: 3 records verified.") {
		t.Errorf("verify: %d %q", code, out)
	}
}
