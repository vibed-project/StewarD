package export

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

var t0 = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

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

// seed gives "local" two entries (one updated and deleted), a key, a
// grant, an access request, a proposal and one read.
func seed(t *testing.T, st store.Store) {
	t.Helper()
	a, err := st.CreateEntry(ctx, "local", entry(profile.UserScope(), profile.CategoryStyle, "short answers"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateEntry(ctx, "local", a.ID, 1, entry(profile.UserScope(), profile.CategoryStyle, "shorter answers")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteEntry(ctx, "local", a.ID, 2); err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateEntry(ctx, "local", entry(profile.OrgScope(), profile.CategoryContext, "we ship on Fridays"))
	if err != nil {
		t.Fatal(err)
	}
	k, err := st.CreateKey(ctx, "local", store.ClientKey{AgentID: "claude-code", KeyHash: strings.Repeat("a", 64),
		Fingerprint: strings.Repeat("a", 16), Status: store.KeyApproved, Origin: store.KeyOriginIssued, Client: "claude-code"})
	if err != nil {
		t.Fatal(err)
	}
	g, err := st.ReplaceGrant(ctx, grants.Default("G1", "local", "claude-code", t0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "claude-code", KeyID: k.ID,
		Categories: []profile.Category{profile.CategoryContext}, Reason: "need context"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate,
		Draft: &store.EntryDraft{Scope: profile.UserScope(), Category: profile.CategoryPreference, Value: profile.Value{Text: "tabs"},
			Sensitivity: profile.SensitivityNormal}, Reason: "you said so"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "claude-code", IdentityVerified: true,
		Client: "claude-code", SessionID: "s1", Purpose: "write code", Entries: []ledger.EntryRef{{ID: b.ID, Version: 1}},
		GrantID: &g.ID, Decision: ledger.DecisionDelivered, KeyID: k.ID}); err != nil {
		t.Fatal(err)
	}
}

func userOpts() Options {
	return Options{Mode: "local", Space: SpaceUser, OwnerID: "local", Client: ledger.ClientCLI, ServerVersion: "test", Now: t0}
}

func encode(t *testing.T, d *Document) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := Write(&buf, d); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// specSchema loads spec/export.schema.json, with profile.schema.json for
// its $ref.
func specSchema(t *testing.T) *jsonschema.Resolved {
	t.Helper()
	load := func(name string) *jsonschema.Schema {
		b, err := os.ReadFile(filepath.Join("..", "..", "spec", name))
		if err != nil {
			t.Fatal(err)
		}
		var s jsonschema.Schema
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return &s
	}
	root := load("export.schema.json")
	rs, err := root.Resolve(&jsonschema.ResolveOptions{Loader: func(u *url.URL) (*jsonschema.Schema, error) {
		return load(filepath.Base(u.Path)), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func validate(t *testing.T, rs *jsonschema.Resolved, b []byte) error {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return rs.Validate(v)
}

func TestUserExport(t *testing.T) {
	st := open(t)
	seed(t, st)
	d, err := Build(ctx, st, userOpts())
	if err != nil {
		t.Fatal(err)
	}
	b := encode(t, d)
	if err := validate(t, specSchema(t), b); err != nil {
		t.Fatalf("export does not match spec/export.schema.json: %v\n%s", err, b)
	}

	// The schema is not vacuous.
	rs := specSchema(t)
	for name, f := range map[string]func(d map[string]any){
		"unknown field":   func(d map[string]any) { d["extra"] = 1 },
		"user, no ledger": func(d map[string]any) { delete(d, "ledger") },
		"key hash":        func(d map[string]any) { d["keys"].([]any)[0].(map[string]any)["key_hash"] = "x" },
		"bad entry":       func(d map[string]any) { d["entry_versions"].([]any)[0].(map[string]any)["category"] = "mood" },
		"bad event kind":  func(d map[string]any) { events(d)[0].(map[string]any)["kind"] = "write" },
		"org with ledger": func(d map[string]any) { d["space"] = "org" },
	} {
		if err := validate(t, rs, mutate(t, b, f)); err == nil {
			t.Errorf("schema accepted: %s", name)
		}
	}

	if len(d.EntryVersions) != 4 {
		t.Errorf("entry versions = %d, want 4 (3 of the deleted entry, 1 of the other)", len(d.EntryVersions))
	}
	if len(d.Keys) != 1 || len(d.Grants) != 1 || len(d.AccessRequests) != 1 || len(d.Proposals) != 1 {
		t.Errorf("keys %d grants %d requests %d proposals %d, want 1 each", len(d.Keys), len(d.Grants), len(d.AccessRequests), len(d.Proposals))
	}
	if bytes.Contains(b, []byte(strings.Repeat("a", 64))) || bytes.Contains(b, []byte("key_hash")) {
		t.Error("the export contains a key hash")
	}
	for _, want := range []string{`"owner_id": "local"`, `"imported_ledgers": []`, `"format": "steward-export/1"`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("export lacks %s", want)
		}
	}

	// The export event is appended first, so it is the head.
	evs := d.Ledger.Events
	if len(evs) != 2 || evs[1].Kind != ledger.KindExport || evs[1].AgentID != ledger.OwnerAgent || evs[1].Client != ledger.ClientCLI {
		t.Fatalf("ledger = %+v", evs)
	}
	if d.Ledger.Head == nil || d.Ledger.Head.Seq != 2 || d.Ledger.Head.Hash != evs[1].Hash {
		t.Errorf("head = %+v", d.Ledger.Head)
	}
	stored, _ := st.ListEvents(ctx, "local", store.LedgerFilter{})
	if len(stored) != 2 {
		t.Errorf("stored events = %d, want 2", len(stored))
	}

	rep, err := Verify(bytes.NewReader(b), nil)
	if err != nil || !rep.OK || len(rep.Chains) != 1 || rep.Chains[0].Head.Seq != 2 {
		t.Fatalf("verify = %+v, %v", rep, err)
	}
	if rep, _ := Verify(bytes.NewReader(b), &ledger.Head{Seq: 1, Hash: evs[0].Hash}); !rep.OK {
		t.Errorf("verify with the right recorded head = %+v", rep)
	}
	if rep, _ := Verify(bytes.NewReader(b), &ledger.Head{Seq: 3, Hash: evs[1].Hash}); rep.OK {
		t.Error("a recorded head past the end was accepted")
	}
}

func TestEmptyUserExport(t *testing.T) {
	st := open(t)
	d, err := Build(ctx, st, userOpts())
	if err != nil {
		t.Fatal(err)
	}
	b := encode(t, d)
	if err := validate(t, specSchema(t), b); err != nil {
		t.Fatalf("schema: %v\n%s", err, b)
	}
	for _, want := range []string{`"entry_versions": []`, `"grants": []`, `"keys": []`, `"proposals": []`, `"access_requests": []`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("export lacks %s", want)
		}
	}
	if rep, err := Verify(bytes.NewReader(b), nil); err != nil || !rep.OK {
		t.Errorf("verify = %+v, %v", rep, err)
	}
}

func TestSpaceExport(t *testing.T) {
	st := open(t)
	if _, err := st.CreateEntry(ctx, "org", entry(profile.OrgScope(), profile.CategoryBoundary, "no customer data in prompts")); err != nil {
		t.Fatal(err)
	}
	d, err := Build(ctx, st, Options{Mode: "shared", Space: SpaceOrg, OwnerID: "org", ServerVersion: "test", Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	b := encode(t, d)
	if err := validate(t, specSchema(t), b); err != nil {
		t.Fatalf("schema: %v\n%s", err, b)
	}
	for _, not := range []string{"ledger", "grants", "keys", "proposals", "access_requests"} {
		if bytes.Contains(b, []byte(`"`+not+`"`)) {
			t.Errorf("org export has %s", not)
		}
	}
	if evs, _ := st.ListEvents(ctx, "org", store.LedgerFilter{}); len(evs) != 0 {
		t.Errorf("an org export appended %d events", len(evs))
	}
	rep, err := Verify(bytes.NewReader(b), nil)
	if err != nil || !rep.OK || len(rep.Chains) != 0 {
		t.Errorf("verify = %+v, %v", rep, err)
	}
}

func TestBuildRefusesBadOptions(t *testing.T) {
	st := open(t)
	for name, o := range map[string]Options{
		"mode":   {Mode: "x", Space: SpaceUser, OwnerID: "local", Client: ledger.ClientCLI},
		"space":  {Mode: "local", Space: "all", OwnerID: "local", Client: ledger.ClientCLI},
		"owner":  {Mode: "local", Space: SpaceUser, Client: ledger.ClientCLI},
		"client": {Mode: "local", Space: SpaceUser, OwnerID: "local", Client: "claude-code"},
	} {
		if _, err := Build(ctx, st, o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if evs, _ := st.ListEvents(ctx, "local", store.LedgerFilter{}); len(evs) != 0 {
		t.Errorf("a refused export left %d events", len(evs))
	}
}

// mutate decodes b, applies f to the generic form and encodes it again.
func mutate(t *testing.T, b []byte, f func(d map[string]any)) []byte {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	f(d)
	out, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func events(d map[string]any) []any { return d["ledger"].(map[string]any)["events"].([]any) }

func TestVerifyDetectsTampering(t *testing.T) {
	st := open(t)
	seed(t, st)
	d, err := Build(ctx, st, userOpts())
	if err != nil {
		t.Fatal(err)
	}
	b := encode(t, d)

	for name, f := range map[string]func(d map[string]any){
		"changed purpose":  func(d map[string]any) { events(d)[0].(map[string]any)["purpose"] = "something else" },
		"unknown field":    func(d map[string]any) { events(d)[0].(map[string]any)["note"] = "hi" },
		"removed record":   func(d map[string]any) { d["ledger"].(map[string]any)["events"] = events(d)[1:] },
		"removed newest":   func(d map[string]any) { d["ledger"].(map[string]any)["events"] = events(d)[:1] },
		"head changed":     func(d map[string]any) { d["ledger"].(map[string]any)["head"].(map[string]any)["seq"] = 1 },
		"head removed":     func(d map[string]any) { d["ledger"].(map[string]any)["head"] = nil },
		"other owner":      func(d map[string]any) { d["owner_id"] = "user:x" },
		"record of other":  func(d map[string]any) { events(d)[0].(map[string]any)["owner_id"] = "user:x" },
		"bad ts":           func(d map[string]any) { events(d)[0].(map[string]any)["ts"] = "yesterday" },
		"non-canonical ts": func(d map[string]any) { events(d)[0].(map[string]any)["ts"] = "2026-12-13T09:00:00Z" },
	} {
		t.Run(name, func(t *testing.T) {
			rep, err := Verify(bytes.NewReader(mutate(t, b, f)), nil)
			if err != nil {
				t.Fatalf("error %v, want a broken report", err)
			}
			if rep.OK {
				t.Errorf("accepted: %+v", rep)
			}
		})
	}

	for name, in := range map[string]string{
		"not json":       "hello",
		"other format":   `{"format":"steward-export/2","space":"user","owner_id":"local","ledger":{"owner_id":"local","events":[],"head":null}}`,
		"user no ledger": `{"format":"steward-export/1","space":"user","owner_id":"local"}`,
		"org ledger":     `{"format":"steward-export/1","space":"org","owner_id":"org","ledger":{"owner_id":"org","events":[],"head":null}}`,
	} {
		if _, err := Verify(strings.NewReader(in), nil); !errors.Is(err, ErrNotExport) {
			t.Errorf("%s: error = %v, want ErrNotExport", name, err)
		}
	}
}

// Imported chains are exported as they were imported, after the owner's
// own ledger, and verify on their own.
func TestExportWithImportedLedgers(t *testing.T) {
	src := open(t)
	seed(t, src)
	srcEvents, _ := src.ListEvents(ctx, "local", store.LedgerFilter{})
	st := open(t)
	at := t0.Add(time.Hour)
	if err := st.AddImportedLedger(ctx, "local", store.ImportedLedger{SourceOwnerID: "local", ImportedAt: at, Events: srcEvents}); err != nil {
		t.Fatal(err)
	}
	last := srcEvents[len(srcEvents)-1]
	if _, err := st.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: ledger.OwnerAgent, Client: ledger.ClientCLI,
		Purpose: "import", Kind: ledger.KindImport, ImportHead: &ledger.ImportHead{OwnerID: "local", Seq: last.Seq, Hash: last.Hash}}); err != nil {
		t.Fatal(err)
	}
	d, err := Build(ctx, st, userOpts())
	if err != nil {
		t.Fatal(err)
	}
	b := encode(t, d)
	if err := validate(t, specSchema(t), b); err != nil {
		t.Fatalf("schema: %v\n%s", err, b)
	}
	if len(d.ImportedLedgers) != 1 || d.ImportedLedgers[0].ImportedAt != at.Format(ledger.TimeLayout) || len(d.ImportedLedgers[0].Events) != 1 {
		t.Fatalf("imported ledgers = %+v", d.ImportedLedgers)
	}
	rep, err := Verify(bytes.NewReader(b), nil)
	if err != nil || !rep.OK || len(rep.Chains) != 2 || !rep.Chains[1].Imported {
		t.Errorf("verify = %+v, %v", rep, err)
	}

	// An imported chain swapped for another valid chain, or dropped, no
	// longer matches the import record (spec/export.md, step 3).
	other := open(t)
	if _, err := other.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "codex", Client: "codex",
		Purpose: "other", Decision: ledger.DecisionDenied}); err != nil {
		t.Fatal(err)
	}
	otherEvents, _ := other.ListEvents(ctx, "local", store.LedgerFilter{})
	for name, mut := range map[string]func(*Document){
		"swapped": func(d *Document) {
			d.ImportedLedgers[0].Events = otherEvents
			d.ImportedLedgers[0].Head = &ledger.Head{Seq: otherEvents[0].Seq, Hash: otherEvents[0].Hash}
		},
		"dropped": func(d *Document) { d.ImportedLedgers = nil },
	} {
		t.Run(name, func(t *testing.T) {
			bad := *d
			bad.ImportedLedgers = append([]Chain(nil), d.ImportedLedgers...)
			mut(&bad)
			rep, err := Verify(bytes.NewReader(encode(t, &bad)), nil)
			if err != nil || rep.OK || rep.Chains[0].OK || !strings.Contains(rep.Chains[0].Reason, "no imported chain ends there") {
				t.Errorf("verify = %+v, %v", rep, err)
			}
		})
	}
}
