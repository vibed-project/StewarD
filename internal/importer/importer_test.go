package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
)

func open(t *testing.T) store.Store {
	t.Helper()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "s.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func entry(s profile.Scope, c profile.Category, text string) profile.Entry {
	return profile.Entry{Scope: s, Category: c, Value: profile.Value{Text: text}, Sensitivity: profile.SensitivityNormal, Source: "user"}
}

// source returns a local profile with a user entry (updated, then
// deleted), a live user entry, an org entry and one read, and its export.
func source(t *testing.T) (store.Store, []byte) {
	t.Helper()
	st := open(t)
	a, _ := st.CreateEntry(ctx, "local", entry(profile.UserScope(), profile.CategoryStyle, "short"))
	st.UpdateEntry(ctx, "local", a.ID, 1, entry(profile.UserScope(), profile.CategoryStyle, "shorter"))
	st.DeleteEntry(ctx, "local", a.ID, 2)
	b, _ := st.CreateEntry(ctx, "local", entry(profile.UserScope(), profile.CategoryContext, "Berlin"))
	st.CreateEntry(ctx, "local", entry(profile.OrgScope(), profile.CategoryBoundary, "no Friday deploys"))
	if _, err := st.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "codex", Client: "codex", Purpose: "p",
		Entries: []ledger.EntryRef{{ID: b.ID, Version: 1}}, Decision: ledger.DecisionDelivered}); err != nil {
		t.Fatal(err)
	}
	return st, exportOf(t, st, "local")
}

func exportOf(t *testing.T, st store.Store, owner string) []byte {
	t.Helper()
	mode := "local"
	if owner != "local" {
		mode = "shared"
	}
	d, err := export.Build(ctx, st, export.Options{Mode: mode, Space: export.SpaceUser, OwnerID: owner,
		Client: ledger.ClientCLI, ServerVersion: "test", Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	export.Write(&buf, d)
	return buf.Bytes()
}

func opts(owner string) Options {
	return Options{OwnerID: owner, Client: ledger.ClientREST, Now: t0.Add(time.Hour)}
}

func TestImportIntoLocal(t *testing.T) {
	src, file := source(t)
	dst := open(t)
	res, err := Import(ctx, dst, file, opts("local"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Entries != 3 || res.Versions != 5 || len(res.Skipped) != 0 || res.Ledgers != 1 || res.ImportHead == nil {
		t.Errorf("result = %+v", res)
	}
	want, _ := src.ListEntryVersions(ctx, "local")
	got, _ := dst.ListEntryVersions(ctx, "local")
	wb, _ := json.Marshal(want)
	gb, _ := json.Marshal(got)
	if !bytes.Equal(wb, gb) {
		t.Errorf("versions differ:\n%s\n%s", wb, gb)
	}
	// The source's chain ends with its export record; the import record
	// names that head.
	srcEvents, _ := src.ListEvents(ctx, "local", store.LedgerFilter{})
	last := srcEvents[len(srcEvents)-1]
	if *res.ImportHead != (ledger.ImportHead{OwnerID: "local", Seq: last.Seq, Hash: last.Hash}) {
		t.Errorf("import head = %+v, source head %d %s", res.ImportHead, last.Seq, last.Hash)
	}
	evs, _ := dst.ListEvents(ctx, "local", store.LedgerFilter{})
	if len(evs) != 1 || evs[0].Kind != ledger.KindImport || evs[0].Client != ledger.ClientREST {
		t.Errorf("target ledger = %+v", evs)
	}

	// A second import into the same profile is refused, and writes nothing.
	if _, err := Import(ctx, dst, file, opts("local")); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("second import: %v", err)
	}
	if evs, _ := dst.ListEvents(ctx, "local", store.LedgerFilter{}); len(evs) != 1 {
		t.Errorf("a refused import added records: %d", len(evs))
	}
	// Another owner in the same database: the ids exist already.
	if _, err := Import(ctx, dst, file, opts("user:x")); !errors.Is(err, store.ErrConflict) {
		t.Errorf("same ids again: %v", err)
	}
	if es, _ := dst.ListEntries(ctx, "user:x", store.ListOptions{IncludeDeleted: true}); len(es) != 0 {
		t.Errorf("a refused import left entries")
	}
}

// local → user:b → user:c: each import keeps the earlier chains, and
// the last export still verifies every chain offline.
func TestImportChains(t *testing.T) {
	_, file := source(t)
	b := open(t)
	res, err := Import(ctx, b, file, opts("user:b"))
	if err != nil {
		t.Fatal(err)
	}
	// A personal profile in shared mode takes no org entries.
	if res.Entries != 2 || len(res.Skipped) != 1 || res.Skipped[0].Scope.Kind != profile.ScopeOrg {
		t.Errorf("result = %+v", res)
	}
	fileB := exportOf(t, b, "user:b")
	c := open(t)
	res, err = Import(ctx, c, fileB, opts("user:c"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Ledgers != 2 || res.ImportHead.OwnerID != "user:b" {
		t.Errorf("second hop = %+v", res)
	}
	ls, _ := c.ListImportedLedgers(ctx, "user:c")
	if len(ls) != 2 || ls[0].SourceOwnerID != "local" || ls[1].SourceOwnerID != "user:b" {
		t.Fatalf("imported ledgers = %+v", ls)
	}
	rep, err := export.Verify(bytes.NewReader(exportOf(t, c, "user:c")), nil)
	if err != nil || !rep.OK || len(rep.Chains) != 3 {
		t.Errorf("verify the last export = %+v, %v", rep, err)
	}
}

func TestImportRefusesBadFiles(t *testing.T) {
	_, file := source(t)
	edit := func(f func(d map[string]any)) []byte {
		var d map[string]any
		json.Unmarshal(file, &d)
		f(d)
		b, _ := json.Marshal(d)
		return b
	}
	versions := func(d map[string]any) []any { return d["entry_versions"].([]any) }
	for name, raw := range map[string][]byte{
		"not json":     []byte("{"),
		"other format": edit(func(d map[string]any) { d["format"] = "steward-export/2" }),
		"tampered ledger": edit(func(d map[string]any) {
			d["ledger"].(map[string]any)["events"].([]any)[0].(map[string]any)["purpose"] = "changed"
		}),
		"org export":    edit(func(d map[string]any) { d["space"] = "org"; delete(d, "ledger"); delete(d, "imported_ledgers") }),
		"bad category":  edit(func(d map[string]any) { versions(d)[0].(map[string]any)["category"] = "secrets" }),
		"version gap":   edit(func(d map[string]any) { versions(d)[1].(map[string]any)["version"] = 3 }),
		"scope changes": edit(func(d map[string]any) { versions(d)[1].(map[string]any)["scope"] = "agent:codex" }),
		"bad id":        edit(func(d map[string]any) { versions(d)[0].(map[string]any)["id"] = "../x" }),
	} {
		t.Run(name, func(t *testing.T) {
			st := open(t)
			_, err := Import(ctx, st, raw, opts("local"))
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("err = %v", err)
			}
			if evs, _ := st.ListEvents(ctx, "local", store.LedgerFilter{}); len(evs) != 0 {
				t.Errorf("refused import wrote %d records", len(evs))
			}
			if name == "tampered ledger" && !strings.Contains(err.Error(), "does not verify") {
				t.Errorf("message: %v", err)
			}
		})
	}
}

// The local → shared move: the user imports their own entries, an org
// admin the org's, a team admin the team's, from the same file.
func TestImportSpaces(t *testing.T) {
	src, file := source(t)
	src.CreateEntry(ctx, "local", entry(profile.TeamScope(), profile.CategoryStyle, "Go, not Python"))
	file = exportOf(t, src, "local")

	dst := open(t)
	if _, err := Import(ctx, dst, file, opts("user:b")); err != nil {
		t.Fatal(err)
	}
	org, err := ImportSpace(ctx, dst, file, "org")
	if err != nil || org.Entries != 1 || org.Versions != 1 || len(org.Skipped) != 5 || org.Event != nil {
		t.Fatalf("org: %+v, %v", org, err)
	}
	team, err := ImportSpace(ctx, dst, file, "team:platform")
	if err != nil || team.Entries != 1 {
		t.Fatalf("team: %+v, %v", team, err)
	}
	es, _ := dst.ListEntries(ctx, "team:platform", store.ListOptions{})
	if len(es) != 1 || es[0].Value.Text != "Go, not Python" || es[0].OwnerID != "team:platform" {
		t.Errorf("team entries = %+v", es)
	}
	// Spaces have no ledger: nothing is recorded anywhere for them.
	for _, owner := range []string{"org", "team:platform"} {
		if evs, _ := dst.ListEvents(ctx, owner, store.LedgerFilter{}); len(evs) != 0 {
			t.Errorf("%s has %d records", owner, len(evs))
		}
	}
	if _, err := ImportSpace(ctx, dst, file, "org"); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("second org import: %v", err)
	}
	if _, err := ImportSpace(ctx, dst, file, "user:b"); err == nil {
		t.Error("ImportSpace into a user")
	}

	// A restricted org entry refuses the whole file.
	r := open(t)
	e := entry(profile.OrgScope(), profile.CategoryContext, "salary bands")
	e.Sensitivity = profile.SensitivityRestricted
	r.CreateEntry(ctx, "local", e)
	if _, err := ImportSpace(ctx, open(t), exportOf(t, r, "local"), "org"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "restricted") {
		t.Errorf("restricted: %v", err)
	}
}
