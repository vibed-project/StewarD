package erase

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

const marker = "zebra-umbrella-7731"

func entry(text string) profile.Entry {
	return profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryContext, Value: profile.Value{Text: text},
		Sensitivity: profile.SensitivityRestricted, Source: profile.SourceUser}
}

// onDisk reports whether any file of the database holds b.
func onDisk(t *testing.T, dir string, b []byte) []string {
	t.Helper()
	var hits []string
	files, _ := filepath.Glob(filepath.Join(dir, "steward.db*"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, b) {
			hits = append(hits, filepath.Base(f))
		}
	}
	return hits
}

// The value of a forgotten entry is in no file of the database
// afterwards: not in the database, not in the write-ahead log.
func TestForgetLeavesNoBytes(t *testing.T) {
	dir := t.TempDir()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Some unrelated rows on the same pages.
	for i := 0; i < 20; i++ {
		if _, err := st.CreateEntry(ctx, "local", entry("filler entry with some text to share a page")); err != nil {
			t.Fatal(err)
		}
	}
	e, err := st.CreateEntry(ctx, "local", entry("v1 "+marker))
	if err != nil {
		t.Fatal(err)
	}
	if e, err = st.UpdateEntry(ctx, "local", e.ID, 1, entry("v2 "+marker)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "a", Client: "a", Purpose: "p",
		Decision: ledger.DecisionDelivered, Entries: []ledger.EntryRef{{ID: e.ID, Version: 2}}}); err != nil {
		t.Fatal(err)
	}
	if hits := onDisk(t, dir, []byte(marker)); len(hits) == 0 {
		t.Fatal("the marker is not on disk before forgetting; the test proves nothing")
	}

	last, err := ForgetEntry(ctx, st, Forget{OwnerID: "local", EntryID: e.ID, Version: 2, Record: true, Client: ledger.ClientCLI})
	if err != nil || last.Version != 2 {
		t.Fatalf("forget = %+v, %v", last, err)
	}
	if hits := onDisk(t, dir, []byte(marker)); len(hits) != 0 {
		t.Errorf("the forgotten value is still in %v", hits)
	}

	evs, _ := st.ListEvents(ctx, "local", store.LedgerFilter{})
	if len(evs) != 2 {
		t.Fatalf("events = %d", len(evs))
	}
	f := evs[1]
	if f.Kind != ledger.KindForget || f.AgentID != ledger.OwnerAgent || len(f.Entries) != 1 || f.Entries[0] != (ledger.EntryRef{ID: e.ID, Version: 2}) {
		t.Errorf("forget event = %+v", f)
	}
	if r := ledger.Verify(evs, nil); !r.OK {
		t.Errorf("verify: %+v", r)
	}
}

func TestForgetWithoutRecordAndRefusals(t *testing.T) {
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e, _ := st.CreateEntry(ctx, "org", profile.Entry{Scope: profile.OrgScope(), Category: profile.CategoryBoundary,
		Value: profile.Value{Text: "no PII"}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if _, err := ForgetEntry(ctx, st, Forget{OwnerID: "org", EntryID: e.ID, Version: 2}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("wrong version: %v", err)
	}
	if _, err := ForgetEntry(ctx, st, Forget{OwnerID: "org", EntryID: e.ID, Version: 1}); err != nil {
		t.Fatal(err)
	}
	if evs, _ := st.ListEvents(ctx, "org", store.LedgerFilter{}); len(evs) != 0 {
		t.Errorf("a space forget was recorded: %+v", evs)
	}
	if _, err := ForgetEntry(ctx, st, Forget{OwnerID: "org", EntryID: e.ID, Version: 1}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("forget twice: %v", err)
	}
	// A bad record rolls the forget back.
	k, _ := st.CreateEntry(ctx, "local", entry("kept"))
	if _, err := ForgetEntry(ctx, st, Forget{OwnerID: "local", EntryID: k.ID, Version: 1, Record: true, Client: "claude-code"}); err == nil {
		t.Error("invalid client accepted")
	}
	if _, err := st.GetEntry(ctx, "local", k.ID); err != nil {
		t.Errorf("entry gone after a refused forget: %v", err)
	}
}
