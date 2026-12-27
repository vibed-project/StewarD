// Package storetest is the store conformance suite: driver-neutral tests
// that every store.Store driver must pass (ADR-0016). Each driver's tests
// call Run with a Harness that opens empty stores.
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
)

// Harness opens stores for the suite.
type Harness struct {
	// Open returns an empty store whose clock advances by one second on
	// every call, starting at 2026-11-29T09:00:00Z. The store is closed
	// when the test ends.
	Open func(t *testing.T) store.Store
	// OpenHandles returns n separate handles (connections or pools) on
	// one empty database, with the same clock rules as Open.
	OpenHandles func(t *testing.T, n int) []store.Store
}

// Run runs every conformance test against h.
func Run(t *testing.T, h Harness) {
	for _, tc := range []struct {
		name string
		fn   func(*testing.T, Harness)
	}{
		{"CreateGetList", testCreateGetList},
		{"CreateValidates", testCreateValidates},
		{"MergeKeyUniqueness", testMergeKeyUniqueness},
		{"DuplicateKeyAllowedAfterDeleteAndAcrossOwners", testDuplicateKeyAllowedAfterDeleteAndAcrossOwners},
		{"Update", testUpdate},
		{"UpdateIntoDuplicateKey", testUpdateIntoDuplicateKey},
		{"Delete", testDelete},
		{"VersionHistory", testVersionHistory},
		{"ListEntryVersions", testListEntryVersions},
		{"ForgetEntry", testForgetEntry},
		{"ImportEntryVersions", testImportEntryVersions},
		{"ImportedLedgers", testImportedLedgers},
		{"InTxRollsBack", testInTxRollsBack},
		{"SavepointUndoesOnlyItsWrites", testSavepointUndoesOnlyItsWrites},
		{"TypedEntryRoundTrip", testTypedEntryRoundTrip},
		{"UpdateSetsSourceFromWriter", testUpdateSetsSourceFromWriter},
		{"AppendAndVerifyRoundTrip", testAppendAndVerifyRoundTrip},
		{"AppendRejectsInvalidDraft", testAppendRejectsInvalidDraft},
		{"OwnerEvents", testOwnerEvents},
		{"WithheldEvents", testWithheldEvents},
		{"ChainsArePerOwner", testChainsArePerOwner},
		{"AppendRollsBackWithTx", testAppendRollsBackWithTx},
		{"ConcurrentAppendersKeepOneChain", testConcurrentAppendersKeepOneChain},
		{"ListEventsFilters", testListEventsFilters},
		{"ClientKeyLifecycle", testClientKeyLifecycle},
		{"CreateKeyRules", testCreateKeyRules},
		{"GrantsReplaceAndRevoke", testGrantsReplaceAndRevoke},
		{"AccessRequests", testAccessRequests},
		{"ProposalLifecycle", testProposalLifecycle},
		{"RulesReplaceAndRevoke", testRulesReplaceAndRevoke},
		{"RuleUsage", testRuleUsage},
		{"FindKeyByHashAcrossOwners", testFindKeyByHashAcrossOwners},
		{"ScopeMustFitOwner", testScopeMustFitOwner},
		{"HivedBindings", testHivedBindings},
		{"Users", testUsers},
		{"Sessions", testSessions},
		{"LoginStates", testLoginStates},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, h) })
	}
}

// Clock is a deterministic time source that advances one second per call,
// for harnesses.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

// NewClock returns a Clock starting at 2026-11-29T09:00:00Z.
func NewClock() *Clock { return &Clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)} }

// Now advances the clock by one second and returns the new time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Second)
	return c.t
}

var ctx = context.Background()

func content(s profile.Scope, c profile.Category, key, text string) profile.Entry {
	return profile.Entry{Scope: s, Category: c, Key: key, Value: profile.Value{Text: text},
		Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}
}

func ev(agent, purpose string, refs ...ledger.EntryRef) ledger.Draft {
	return ledger.Draft{OwnerID: "local", AgentID: agent, Client: agent, Purpose: purpose, Entries: refs, Decision: ledger.DecisionDelivered}
}

func verifyStored(t *testing.T, s store.Store, owner string) ledger.Result {
	t.Helper()
	evs, err := s.ListEvents(ctx, owner, store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return ledger.Verify(evs, nil)
}

func hexOf(c byte, n int) string { return strings.Repeat(string(c), n) }

func newKey(agent string, c byte, status store.KeyStatus) store.ClientKey {
	return store.ClientKey{AgentID: agent, KeyHash: hexOf(c, 64), Fingerprint: hexOf(c, 16),
		Status: status, Origin: store.KeyOriginStdio, Client: "claude-code"}
}

func draftOf(text string) *store.EntryDraft {
	return &store.EntryDraft{Scope: profile.UserScope(), Category: profile.CategoryStyle, Key: "tone",
		Value: profile.Value{Text: text}, Sensitivity: profile.SensitivityNormal}
}

func testCreateGetList(t *testing.T, h Harness) {
	s := h.Open(t)
	e, err := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "Be brief."))
	if err != nil {
		t.Fatal(err)
	}
	if e.ID == "" || e.OwnerID != "local" || e.Version != 1 || e.CreatedAt.IsZero() || !e.CreatedAt.Equal(e.UpdatedAt) {
		t.Fatalf("created = %+v", e)
	}
	got, err := s.GetEntry(ctx, "local", e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != e.ID || got.Scope != e.Scope || !reflect.DeepEqual(got.Value, e.Value) || !got.CreatedAt.Equal(e.CreatedAt) || got.Schema != nil {
		t.Errorf("get = %+v, want %+v", got, e)
	}
	list, err := s.ListEntries(ctx, "local", store.ListOptions{})
	if err != nil || len(list) != 1 || list[0].ID != e.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func testCreateValidates(t *testing.T, h Harness) {
	s := h.Open(t)
	_, err := s.CreateEntry(ctx, "local", content(profile.UserScope(), "mood", "", "x"))
	if !errors.Is(err, profile.ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
	if _, err := s.CreateEntry(ctx, "", content(profile.UserScope(), profile.CategoryStyle, "", "x")); err == nil {
		t.Fatal("empty owner accepted")
	}
}

func testMergeKeyUniqueness(t *testing.T, h Harness) {
	tests := []struct {
		name    string
		first   profile.Entry
		second  profile.Entry
		wantDup bool
	}{
		{"same scope, category and key", content(profile.UserScope(), profile.CategoryStyle, "tone", "a"), content(profile.UserScope(), profile.CategoryStyle, "tone", "b"), true},
		{"same key boundary at same scope", content(profile.UserScope(), profile.CategoryBoundary, "git", "a"), content(profile.UserScope(), profile.CategoryBoundary, "git", "b"), true},
		{"different scope", content(profile.UserScope(), profile.CategoryStyle, "tone", "a"), content(profile.AgentScope("x"), profile.CategoryStyle, "tone", "b"), false},
		{"different agent", content(profile.AgentScope("x"), profile.CategoryStyle, "tone", "a"), content(profile.AgentScope("y"), profile.CategoryStyle, "tone", "b"), false},
		{"different category", content(profile.UserScope(), profile.CategoryStyle, "k", "a"), content(profile.UserScope(), profile.CategoryBoundary, "k", "b"), false},
		{"unkeyed never collide", content(profile.UserScope(), profile.CategoryStyle, "", "a"), content(profile.UserScope(), profile.CategoryStyle, "", "a"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := h.Open(t)
			if _, err := s.CreateEntry(ctx, "local", tt.first); err != nil {
				t.Fatal(err)
			}
			_, err := s.CreateEntry(ctx, "local", tt.second)
			if tt.wantDup != errors.Is(err, store.ErrDuplicateKey) || (!tt.wantDup && err != nil) {
				t.Fatalf("second create error = %v, wantDup %v", err, tt.wantDup)
			}
		})
	}
}

func testDuplicateKeyAllowedAfterDeleteAndAcrossOwners(t *testing.T, h Harness) {
	s := h.Open(t)
	c := content(profile.UserScope(), profile.CategoryStyle, "tone", "a")
	e, err := s.CreateEntry(ctx, "local", c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEntry(ctx, "other", c); err != nil {
		t.Fatalf("other owner: %v", err)
	}
	if _, err := s.DeleteEntry(ctx, "local", e.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEntry(ctx, "local", c); err != nil {
		t.Fatalf("recreate after delete: %v", err)
	}
}

func testUpdate(t *testing.T, h Harness) {
	s := h.Open(t)
	e, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "v1"))

	in := content(profile.AgentScope("codex"), profile.CategoryStyle, "tone", "v2")
	in.Source = "agent_proposal:codex" // the writer states the source (ADR-0011)
	up, err := s.UpdateEntry(ctx, "local", e.ID, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	if up.Version != 2 || up.Value.Text != "v2" || up.Scope != profile.AgentScope("codex") || up.Source != "agent_proposal:codex" {
		t.Errorf("updated = %+v", up)
	}
	if !up.UpdatedAt.After(up.CreatedAt) || !up.CreatedAt.Equal(e.CreatedAt) {
		t.Errorf("timestamps: created %v updated %v (orig created %v)", up.CreatedAt, up.UpdatedAt, e.CreatedAt)
	}

	if _, err := s.UpdateEntry(ctx, "local", e.ID, 1, in); !errors.Is(err, store.ErrConflict) {
		t.Errorf("stale version: error = %v, want ErrConflict", err)
	}
	if _, err := s.UpdateEntry(ctx, "local", "nope", 1, in); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing: error = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateEntry(ctx, "other", e.ID, 2, in); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: error = %v, want ErrNotFound", err)
	}
	bad := in
	bad.Value.Text = ""
	if _, err := s.UpdateEntry(ctx, "local", e.ID, 2, bad); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("invalid: error = %v, want ErrInvalid", err)
	}
}

func testUpdateIntoDuplicateKey(t *testing.T, h Harness) {
	s := h.Open(t)
	s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "a"))
	b, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "length", "b"))
	_, err := s.UpdateEntry(ctx, "local", b.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "b"))
	if !errors.Is(err, store.ErrDuplicateKey) {
		t.Fatalf("error = %v, want ErrDuplicateKey", err)
	}
	if got, _ := s.GetEntry(ctx, "local", b.ID); got.Version != 1 || got.Key != "length" {
		t.Errorf("failed update changed the entry: %+v", got)
	}
}

func testDelete(t *testing.T, h Harness) {
	s := h.Open(t)
	e, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryBoundary, "git", "Never push to main."))
	if _, err := s.DeleteEntry(ctx, "local", e.ID, 2); !errors.Is(err, store.ErrConflict) {
		t.Errorf("stale delete: error = %v, want ErrConflict", err)
	}
	d, err := s.DeleteEntry(ctx, "local", e.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Deleted() || d.Version != 2 {
		t.Errorf("deleted = %+v", d)
	}
	if list, _ := s.ListEntries(ctx, "local", store.ListOptions{}); len(list) != 0 {
		t.Errorf("deleted entry listed: %+v", list)
	}
	if list, _ := s.ListEntries(ctx, "local", store.ListOptions{IncludeDeleted: true}); len(list) != 1 || !list[0].Deleted() {
		t.Errorf("IncludeDeleted list = %+v", list)
	}
	if _, err := s.DeleteEntry(ctx, "local", e.ID, 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("double delete: error = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateEntry(ctx, "local", e.ID, 2, content(profile.UserScope(), profile.CategoryBoundary, "git", "x")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update deleted: error = %v, want ErrNotFound", err)
	}
}

func testVersionHistory(t *testing.T, h Harness) {
	s := h.Open(t)
	e, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "one"))
	s.UpdateEntry(ctx, "local", e.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "two"))
	s.DeleteEntry(ctx, "local", e.ID, 2)

	for v, want := range map[int]string{1: "one", 2: "two", 3: "two"} {
		got, err := s.GetEntryVersion(ctx, "local", e.ID, v)
		if err != nil {
			t.Fatalf("version %d: %v", v, err)
		}
		if got.Version != v || got.Value.Text != want || got.Deleted() != (v == 3) {
			t.Errorf("version %d = %+v", v, got)
		}
	}
	if _, err := s.GetEntryVersion(ctx, "local", e.ID, 4); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("version 4: error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetEntryVersion(ctx, "other", e.ID, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: error = %v, want ErrNotFound", err)
	}
}

func testListEntryVersions(t *testing.T, h Harness) {
	s := h.Open(t)
	a, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "one"))
	s.UpdateEntry(ctx, "local", a.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "two"))
	s.DeleteEntry(ctx, "local", a.ID, 2)
	b, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryContext, "", "b"))
	s.CreateEntry(ctx, "other", content(profile.UserScope(), profile.CategoryContext, "", "not mine"))

	got, err := s.ListEntryVersions(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	type idv struct {
		id string
		v  int
	}
	var seq []idv
	for _, e := range got {
		if e.OwnerID != "local" {
			t.Errorf("version of owner %q listed", e.OwnerID)
		}
		seq = append(seq, idv{e.ID, e.Version})
	}
	want := []idv{{a.ID, 1}, {a.ID, 2}, {a.ID, 3}, {b.ID, 1}}
	if a.ID > b.ID {
		want = []idv{{b.ID, 1}, {a.ID, 1}, {a.ID, 2}, {a.ID, 3}}
	}
	if fmt.Sprint(seq) != fmt.Sprint(want) {
		t.Errorf("versions = %v, want %v", seq, want)
	}
	if got[len(got)-1].Deleted() != (a.ID > b.ID) {
		t.Errorf("deleted flag wrong on last version: %+v", got[len(got)-1])
	}
	none, err := s.ListEntryVersions(ctx, "nobody")
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("empty owner = %v, %v; want [] and no error", none, err)
	}
}

func testForgetEntry(t *testing.T, h Harness) {
	s := h.Open(t)
	k, err := s.CreateKey(ctx, "local", newKey("claude-code", 'f', store.KeyApproved))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "secret one"))
	s.UpdateEntry(ctx, "local", a.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "secret two"))
	keep, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryContext, "", "kept"))
	other, _ := s.CreateEntry(ctx, "other", content(profile.UserScope(), profile.CategoryContext, "", "other's"))
	target, err := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeUpdate,
		TargetEntryID: a.ID, TargetVersion: 2, Draft: draftOf("secret three"), Reason: "r"})
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeDelete,
		TargetEntryID: keep.ID, TargetVersion: 1, Reason: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvent(ctx, ev("claude-code", "p", ledger.EntryRef{ID: a.ID, Version: 2})); err != nil {
		t.Fatal(err)
	}

	if _, err := s.ForgetEntry(ctx, "local", a.ID, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf("stale version: %v", err)
	}
	if _, err := s.ForgetEntry(ctx, "other", a.ID, 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: %v", err)
	}
	last, err := s.ForgetEntry(ctx, "local", a.ID, 2)
	if err != nil || last.Version != 2 || last.Value.Text != "secret two" {
		t.Fatalf("forget = %+v, %v", last, err)
	}
	if _, err := s.GetEntry(ctx, "local", a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("entry after forget: %v", err)
	}
	for v := 1; v <= 2; v++ {
		if _, err := s.GetEntryVersion(ctx, "local", a.ID, v); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("version %d after forget: %v", v, err)
		}
	}
	if _, err := s.GetProposal(ctx, "local", target.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("proposal on the entry after forget: %v", err)
	}
	if _, err := s.GetProposal(ctx, "local", unrelated.ID); err != nil {
		t.Errorf("unrelated proposal: %v", err)
	}
	if _, err := s.GetEntry(ctx, "local", keep.ID); err != nil {
		t.Errorf("other entry: %v", err)
	}
	if _, err := s.GetEntry(ctx, "other", other.ID); err != nil {
		t.Errorf("other owner's entry: %v", err)
	}
	if r := verifyStored(t, s, "local"); !r.OK || r.Count != 1 {
		t.Errorf("ledger after forget: %+v", r)
	}
	// A deleted entry can be forgotten at its deletion version.
	d, _ := s.DeleteEntry(ctx, "local", keep.ID, 1)
	if _, err := s.ForgetEntry(ctx, "local", keep.ID, d.Version); err != nil {
		t.Errorf("forget a deleted entry: %v", err)
	}
	if vs, _ := s.ListEntryVersions(ctx, "local"); len(vs) != 0 {
		t.Errorf("versions left: %+v", vs)
	}
	if err := s.Scrub(ctx); err != nil {
		t.Errorf("scrub: %v", err)
	}
}

func testInTxRollsBack(t *testing.T, h Harness) {
	s := h.Open(t)
	boom := errors.New("boom")
	err := s.InTx(ctx, func(tx store.Tx) error {
		if _, err := tx.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "", "x")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx error = %v", err)
	}
	if list, _ := s.ListEntries(ctx, "local", store.ListOptions{IncludeDeleted: true}); len(list) != 0 {
		t.Errorf("rolled-back entry visible: %+v", list)
	}
}

// A failed write inside a savepoint (a duplicate merge key, which aborts
// the statement in both drivers) undoes only the savepoint's writes, and
// the transaction goes on and commits.
func testSavepointUndoesOnlyItsWrites(t *testing.T, h Harness) {
	s := h.Open(t)
	var kept, gone profile.Entry
	err := s.InTx(ctx, func(tx store.Tx) error {
		var err error
		if kept, err = tx.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "brief")); err != nil {
			return err
		}
		err = tx.Savepoint(ctx, func(tx store.Tx) error {
			var err error
			if gone, err = tx.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "format", "tables")); err != nil {
				return err
			}
			_, err = tx.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "long"))
			return err
		})
		if !errors.Is(err, store.ErrDuplicateKey) {
			t.Errorf("Savepoint error = %v, want ErrDuplicateKey", err)
		}
		// The transaction is still usable, and a later savepoint commits.
		return tx.Savepoint(ctx, func(tx store.Tx) error {
			_, err := tx.UpdateEntry(ctx, "local", kept.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "very brief"))
			return err
		})
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
	list, _ := s.ListEntries(ctx, "local", store.ListOptions{IncludeDeleted: true})
	if len(list) != 1 || list[0].ID != kept.ID || list[0].Version != 2 || list[0].Value.Text != "very brief" {
		t.Fatalf("entries = %+v, want only %s at version 2", list, kept.ID)
	}
	vs, err := s.ListEntryVersions(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if v.ID != kept.ID {
			t.Errorf("history of the undone entry %s kept: %+v", gone.ID, v)
		}
	}
	if len(vs) != 2 {
		t.Errorf("history has %d versions, want 2", len(vs))
	}
	// On the Store, a savepoint is a transaction of its own.
	boom := errors.New("boom")
	if err := s.Savepoint(ctx, func(tx store.Tx) error {
		if _, err := tx.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "", "x")); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("Store.Savepoint error = %v", err)
	}
	if list, _ := s.ListEntries(ctx, "local", store.ListOptions{IncludeDeleted: true}); len(list) != 1 {
		t.Errorf("Store.Savepoint left %d entries, want 1", len(list))
	}
}

func testTypedEntryRoundTrip(t *testing.T, h Harness) {
	s := h.Open(t)
	e := content(profile.UserScope(), profile.CategoryBoundary, "git", "Never push to main.")
	e.Schema = json.RawMessage(`{ "template": "forbidden_actions" }`)
	e.Value.Data = json.RawMessage(`{"actions":["git.push:main"]}`)
	c, err := s.CreateEntry(ctx, "local", e)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetEntry(ctx, "local", c.ID)
	if string(got.Schema) != `{"template":"forbidden_actions"}` || string(got.Value.Data) != `{"actions":["git.push:main"]}` {
		t.Fatalf("stored schema %s data %s", got.Schema, got.Value.Data)
	}
	// An update back to free text clears schema and data; history keeps both.
	upd := content(profile.UserScope(), profile.CategoryBoundary, "git", "Never push to main (free text).")
	if _, err := s.UpdateEntry(ctx, "local", c.ID, 1, upd); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.GetEntry(ctx, "local", c.ID)
	v1, _ := s.GetEntryVersion(ctx, "local", c.ID, 1)
	if cur.Schema != nil || cur.Value.Data != nil || string(v1.Schema) != `{"template":"forbidden_actions"}` || v1.Value.Data == nil {
		t.Errorf("current %+v, v1 %+v", cur, v1)
	}
	bad := e
	bad.Value.Data = json.RawMessage(`{"actions":[]}`)
	if _, err := s.CreateEntry(ctx, "local", bad); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("invalid typed data: %v", err)
	}
}

func testUpdateSetsSourceFromWriter(t *testing.T, h Harness) {
	s := h.Open(t)
	e := content(profile.UserScope(), profile.CategoryStyle, "tone", "v1")
	e.Source = "agent_proposal:codex"
	c, _ := s.CreateEntry(ctx, "local", e)
	// The user's own edit makes the entry the user's again.
	up, err := s.UpdateEntry(ctx, "local", c.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "v2"))
	if err != nil || up.Source != profile.SourceUser {
		t.Fatalf("user edit: %+v %v", up, err)
	}
	if v1, _ := s.GetEntryVersion(ctx, "local", c.ID, 1); v1.Source != "agent_proposal:codex" {
		t.Errorf("history lost provenance: %s", v1.Source)
	}
	noSource := content(profile.UserScope(), profile.CategoryStyle, "tone", "v3")
	noSource.Source = ""
	if _, err := s.UpdateEntry(ctx, "local", c.ID, 2, noSource); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("update without source: %v", err)
	}
}

func testAppendAndVerifyRoundTrip(t *testing.T, h Harness) {
	s := h.Open(t)
	if head, err := s.HeadEvent(ctx, "local"); err != nil || head != nil {
		t.Fatalf("empty head = %v, %v", head, err)
	}
	gid := "G1"
	for i := 0; i < 5; i++ {
		d := ev("claude-code", fmt.Sprintf("task %d", i), ledger.EntryRef{ID: "E1", Version: i + 1})
		if i == 3 {
			d.GrantID = &gid
			d.Purpose = "unicode   <&> ünïcode"
		}
		if i == 4 {
			d.Entries = nil
		}
		if _, err := s.AppendEvent(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	r := verifyStored(t, s, "local")
	if !r.OK || r.Count != 5 || r.Head.Seq != 5 {
		t.Fatalf("verify = %+v", r)
	}
	head, _ := s.HeadEvent(ctx, "local")
	if head.Hash != r.Head.Hash || head.Entries == nil {
		t.Errorf("head = %+v", head)
	}
}

func testAppendRejectsInvalidDraft(t *testing.T, h Harness) {
	s := h.Open(t)
	if _, err := s.AppendEvent(ctx, ev("claude-code", "")); err == nil {
		t.Fatal("blank purpose accepted")
	}
	if h, _ := s.HeadEvent(ctx, "local"); h != nil {
		t.Error("invalid draft was stored")
	}
}

// A read's withheld groups (ADR-0022) round-trip and keep the chain
// verifying; a read without them stores none.
func testWithheldEvents(t *testing.T, h Harness) {
	s := h.Open(t)
	plain, err := s.AppendEvent(ctx, ev("claude-code", "p"))
	if err != nil {
		t.Fatal(err)
	}
	d := ev("claude-code", "q")
	d.Decision, d.Entries = ledger.DecisionDenied, nil
	d.Withheld = []ledger.Withheld{
		{Category: "boundary", Scope: "org", Entries: []ledger.EntryRef{{ID: "E1", Version: 2}}, Reason: "No."},
		{Category: "style", Scope: "agent:codex", Entries: []ledger.EntryRef{{ID: "E2", Version: 1}, {ID: "E3", Version: 4}}, Reason: "Not now."},
	}
	w, err := s.AppendEvent(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := s.ListEvents(ctx, "local", store.LedgerFilter{})
	if err != nil || len(evs) != 2 {
		t.Fatalf("events = %d, %v", len(evs), err)
	}
	if evs[0].Withheld != nil || evs[0].Hash != plain.Hash {
		t.Errorf("plain read = %+v", evs[0])
	}
	if !reflect.DeepEqual(evs[1].Withheld, d.Withheld) || evs[1].Hash != w.Hash {
		t.Errorf("stored withheld = %+v", evs[1].Withheld)
	}
	if r := verifyStored(t, s, "local"); !r.OK {
		t.Errorf("verify: %+v", r)
	}
}

func testOwnerEvents(t *testing.T, h Harness) {
	s := h.Open(t)
	if _, err := s.AppendEvent(ctx, ev("claude-code", "p")); err != nil {
		t.Fatal(err)
	}
	exp, err := s.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: ledger.OwnerAgent, Client: ledger.ClientREST,
		Purpose: "export", Kind: ledger.KindExport})
	if err != nil {
		t.Fatalf("export event: %v", err)
	}
	evs, err := s.ListEvents(ctx, "local", store.LedgerFilter{})
	if err != nil || len(evs) != 2 {
		t.Fatalf("events = %d, %v", len(evs), err)
	}
	got := evs[1]
	if got.Kind != ledger.KindExport || got.AgentID != ledger.OwnerAgent || got.Decision != "" || got.Hash != exp.Hash {
		t.Errorf("stored export event = %+v", got)
	}
	if _, err := s.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: ledger.OwnerAgent, Client: ledger.ClientCLI,
		Purpose: "forget", Kind: ledger.KindForget, Entries: []ledger.EntryRef{{ID: "E1", Version: 2}}}); err != nil {
		t.Fatalf("forget event: %v", err)
	}
	if r := verifyStored(t, s, "local"); !r.OK || r.Count != 3 {
		t.Errorf("verify: %+v", r)
	}
}

func testChainsArePerOwner(t *testing.T, h Harness) {
	s := h.Open(t)
	s.AppendEvent(ctx, ev("a", "p"))
	other := ev("a", "p")
	other.OwnerID = "other"
	e, err := s.AppendEvent(ctx, other)
	if err != nil || e.Seq != 1 || e.PrevHash != ledger.GenesisHash {
		t.Fatalf("other owner's first event = %+v, %v", e, err)
	}
	if r := verifyStored(t, s, "other"); !r.OK || r.Count != 1 {
		t.Errorf("verify other = %+v", r)
	}
}

func testAppendRollsBackWithTx(t *testing.T, h Harness) {
	s := h.Open(t)
	boom := errors.New("boom")
	err := s.InTx(ctx, func(tx store.Tx) error {
		if _, err := tx.AppendEvent(ctx, ev("a", "p")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if h, _ := s.HeadEvent(ctx, "local"); h != nil {
		t.Error("rolled-back event is visible")
	}
}

// Several processes append through separate handles (stdio processes on
// one file, ADR-0005; replicas on one database, ADR-0016); the chain must
// stay linear.
func testConcurrentAppendersKeepOneChain(t *testing.T, h Harness) {
	handles := h.OpenHandles(t, 3)
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := handles[i%3].AppendEvent(ctx, ev(fmt.Sprintf("agent-%d", i%3), "p")); err != nil {
				t.Errorf("append: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if r := verifyStored(t, handles[0], "local"); !r.OK || r.Count != 60 {
		t.Fatalf("verify = %+v", r)
	}
}

func testListEventsFilters(t *testing.T, h Harness) {
	s := h.Open(t)
	var ts []time.Time // the clock advances one second per call
	for _, d := range []ledger.Draft{
		ev("claude-code", "p1", ledger.EntryRef{ID: "E1", Version: 1}, ledger.EntryRef{ID: "E2", Version: 1}),
		ev("codex", "p2", ledger.EntryRef{ID: "E2", Version: 2}),
		ev("claude-code", "p3"),
	} {
		e, err := s.AppendEvent(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		ts = append(ts, e.TS)
	}
	at := func(seq int) time.Time { return ts[seq-1] } // ts of the event with this seq
	tests := []struct {
		name string
		f    store.LedgerFilter
		want []int64
	}{
		{"no filter", store.LedgerFilter{}, []int64{1, 2, 3}},
		{"by agent", store.LedgerFilter{AgentID: "claude-code"}, []int64{1, 3}},
		{"by entry, any version", store.LedgerFilter{EntryID: "E2"}, []int64{1, 2}},
		{"by entry not delivered", store.LedgerFilter{EntryID: "E9"}, nil},
		{"from inclusive", store.LedgerFilter{From: at(2)}, []int64{2, 3}},
		{"to exclusive", store.LedgerFilter{To: at(2)}, []int64{1}},
		{"combined", store.LedgerFilter{AgentID: "claude-code", EntryID: "E1", From: at(1), To: at(3)}, []int64{1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			evs, err := s.ListEvents(ctx, "local", tt.f)
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, e := range evs {
				got = append(got, e.Seq)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("seqs = %v, want %v", got, tt.want)
			}
		})
	}
}

func testClientKeyLifecycle(t *testing.T, h Harness) {
	s := h.Open(t)
	k, err := s.CreateKey(ctx, "local", newKey("claude-code", 'a', store.KeyPending))
	if err != nil {
		t.Fatal(err)
	}
	if k.ID == "" || k.Status != store.KeyPending || k.ApprovedAt != nil || k.CreatedAt.IsZero() {
		t.Fatalf("created %+v", k)
	}
	byHash, err := s.GetKeyByHash(ctx, "local", hexOf('a', 64))
	if err != nil || byHash.ID != k.ID {
		t.Fatalf("by hash: %+v %v", byHash, err)
	}
	if _, err := s.GetKeyByHash(ctx, "other-owner", hexOf('a', 64)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner sees key: %v", err)
	}
	if _, err := s.CreateKey(ctx, "local", newKey("codex", 'a', store.KeyPending)); !errors.Is(err, store.ErrDuplicateKey) {
		t.Errorf("reused hash: %v", err)
	}

	if err := s.TouchKey(ctx, "local", k.ID, "claude-code 2.1"); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchKey(ctx, "local", k.ID, ""); err != nil {
		t.Fatal(err)
	}
	touched, _ := s.GetKey(ctx, "local", k.ID)
	if touched.LastUsedAt == nil || touched.Client != "claude-code 2.1" {
		t.Errorf("touch: %+v", touched)
	}

	ap, err := s.ApproveKey(ctx, "local", k.ID)
	if err != nil || ap.Status != store.KeyApproved || ap.ApprovedAt == nil {
		t.Fatalf("approve: %+v %v", ap, err)
	}
	if _, err := s.ApproveKey(ctx, "local", k.ID); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("approve twice: %v", err)
	}
	rv, err := s.RevokeKey(ctx, "local", k.ID)
	if err != nil || rv.Status != store.KeyRevoked || rv.RevokedAt == nil {
		t.Fatalf("revoke: %+v %v", rv, err)
	}
	for name, f := range map[string]func() error{
		"approve revoked": func() error { _, err := s.ApproveKey(ctx, "local", k.ID); return err },
		"revoke revoked":  func() error { _, err := s.RevokeKey(ctx, "local", k.ID); return err },
	} {
		if err := f(); !errors.Is(err, store.ErrInvalidState) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.ApproveKey(ctx, "local", "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing key: %v", err)
	}
}

func testCreateKeyRules(t *testing.T, h Harness) {
	s := h.Open(t)
	issued := newKey("http-agent", 'b', store.KeyApproved)
	issued.Origin = store.KeyOriginIssued
	k, err := s.CreateKey(ctx, "local", issued)
	if err != nil || k.ApprovedAt == nil {
		t.Fatalf("issued approved key: %+v %v", k, err)
	}
	for name, mut := range map[string]func(*store.ClientKey){
		"revoked status": func(k *store.ClientKey) { k.Status = store.KeyRevoked },
		"bad agent":      func(k *store.ClientKey) { k.AgentID = "a b" },
		"short hash":     func(k *store.ClientKey) { k.KeyHash = "ab" },
		"bad origin":     func(k *store.ClientKey) { k.Origin = "web" },
	} {
		k := newKey("x", 'c', store.KeyPending)
		mut(&k)
		if _, err := s.CreateKey(ctx, "local", k); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	all, err := s.ListKeys(ctx, "local", "")
	if err != nil || len(all) != 1 {
		t.Errorf("list: %d %v", len(all), err)
	}
}

func testGrantsReplaceAndRevoke(t *testing.T, h Harness) {
	s := h.Open(t)
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	if g, err := s.CurrentGrant(ctx, "local", "claude-code"); err != nil || g != nil {
		t.Fatalf("no grant yet: %v %v", g, err)
	}
	g1 := grants.Default("G1", "local", "claude-code", now)
	if _, err := s.ReplaceGrant(ctx, g1); err != nil {
		t.Fatal(err)
	}
	exp := now.Add(time.Hour)
	g2, err := grants.New(grants.Input{Categories: []string{"style"}, Scopes: []string{"user", "workspace:kontor"},
		IncludeRestricted: true, ExpiresAt: &exp}, "G2", "local", "claude-code", now)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.ReplaceGrant(ctx, g2)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.IncludeRestricted || stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(exp) ||
		len(stored.Categories) != 2 || stored.Scopes[1] != "workspace:kontor" {
		t.Errorf("round trip: %+v", stored)
	}
	cur, _ := s.CurrentGrant(ctx, "local", "claude-code")
	if cur == nil || cur.ID != "G2" {
		t.Fatalf("current = %+v", cur)
	}
	old, _ := s.GetGrant(ctx, "local", "G1")
	if old.RevokedAt == nil {
		t.Error("replaced grant was not revoked")
	}
	if list, _ := s.ListGrants(ctx, "local", "claude-code"); len(list) != 2 {
		t.Errorf("list = %d", len(list))
	}

	// A grant for another agent is independent.
	if _, err := s.ReplaceGrant(ctx, grants.Default("G3", "local", "codex", now)); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.CurrentGrant(ctx, "local", "claude-code"); cur == nil || cur.ID != "G2" {
		t.Error("another agent's grant replaced this one")
	}

	rv, err := s.RevokeGrant(ctx, "local", "G2")
	if err != nil || rv.RevokedAt == nil {
		t.Fatalf("revoke: %+v %v", rv, err)
	}
	if _, err := s.RevokeGrant(ctx, "local", "G2"); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("revoke twice: %v", err)
	}
	if cur, _ := s.CurrentGrant(ctx, "local", "claude-code"); cur != nil {
		t.Errorf("current after revoke = %+v", cur)
	}

	invalid := g1
	invalid.ID, invalid.Categories = "G4", []profile.Category{profile.CategoryStyle}
	if _, err := s.ReplaceGrant(ctx, invalid); !errors.Is(err, grants.ErrInvalid) {
		t.Errorf("invalid grant: %v", err)
	}
}

func testAccessRequests(t *testing.T, h Harness) {
	s := h.Open(t)
	k, _ := s.CreateKey(ctx, "local", newKey("claude-code", 'a', store.KeyPending))
	r1, err := s.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "claude-code", KeyID: k.ID,
		Categories: []profile.Category{profile.CategoryStyle}, Reason: "tone"})
	if err != nil || r1.Status != store.RequestOpen {
		t.Fatalf("create: %+v %v", r1, err)
	}
	r2, err := s.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "claude-code", KeyID: k.ID,
		Categories: []profile.Category{profile.CategoryContext}, Reason: "time zone"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetRequest(ctx, "local", r1.ID); got.Status != store.RequestSuperseded || got.DecidedAt == nil {
		t.Errorf("first request = %+v, want superseded", got)
	}
	open, _ := s.ListRequests(ctx, "local", store.RequestOpen)
	if len(open) != 1 || open[0].ID != r2.ID {
		t.Errorf("open = %+v", open)
	}
	if _, err := s.DecideRequest(ctx, "local", r1.ID, store.RequestApproved); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("decide superseded: %v", err)
	}
	if _, err := s.DecideRequest(ctx, "local", r2.ID, store.RequestSuperseded); err == nil {
		t.Error("decide to superseded accepted")
	}
	d, err := s.DecideRequest(ctx, "local", r2.ID, store.RequestRejected)
	if err != nil || d.Status != store.RequestRejected {
		t.Fatalf("reject: %+v %v", d, err)
	}
	if all, _ := s.ListRequests(ctx, "local", ""); len(all) != 2 || all[0].ID != r2.ID {
		t.Errorf("all newest first = %+v", all)
	}
	if _, err := s.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "claude-code", KeyID: "nope",
		Categories: []profile.Category{profile.CategoryStyle}, Reason: "x"}); err == nil {
		t.Error("request for an unknown key accepted")
	}
}

func testProposalLifecycle(t *testing.T, h Harness) {
	s := h.Open(t)
	k, _ := s.CreateKey(ctx, "local", newKey("claude-code", 'a', store.KeyApproved))
	create, err := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate,
		Draft: draftOf("Answer in German."), Reason: "you wrote in German twice"})
	if err != nil || create.Status != store.ProposalPending || create.ID == "" {
		t.Fatalf("create: %+v %v", create, err)
	}
	got, _ := s.GetProposal(ctx, "local", create.ID)
	if got.Draft == nil || got.Draft.Value.Text != "Answer in German." || got.Draft.Scope != profile.UserScope() || got.TargetEntryID != "" {
		t.Fatalf("round trip = %+v", got)
	}

	upd1, _ := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeUpdate,
		TargetEntryID: "E1", TargetVersion: 3, Draft: draftOf("v4"), Reason: "r1"})
	upd2, _ := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeDelete,
		TargetEntryID: "E1", TargetVersion: 3, Reason: "r2"})
	if p, _ := s.GetProposal(ctx, "local", upd1.ID); p.Status != store.ProposalSuperseded || p.DecidedAt == nil {
		t.Errorf("same-target proposal not superseded: %+v", p)
	}
	if n, _ := s.CountPending(ctx, "local", "claude-code"); n != 2 {
		t.Errorf("pending = %d, want 2", n)
	}
	if l, _ := s.ListProposals(ctx, "local", store.ProposalFilter{Status: store.ProposalPending}); len(l) != 2 || l[0].ID != upd2.ID {
		t.Errorf("pending list = %+v", l)
	}

	stale, err := s.SetProposalStatus(ctx, "local", upd2.ID, store.ProposalStale, "", "", 0, store.ProposalPending)
	if err != nil || stale.Status != store.ProposalStale || stale.DecidedAt != nil {
		t.Fatalf("stale: %+v %v", stale, err)
	}
	ap, err := s.SetProposalStatus(ctx, "local", create.ID, store.ProposalApproved, "rule:R1", "E9", 1, store.ProposalPending, store.ProposalStale)
	if err != nil || ap.ResultEntryID != "E9" || ap.ResultVersion != 1 || ap.DecidedAt == nil || ap.DecidedBy != "rule:R1" {
		t.Fatalf("approve: %+v %v", ap, err)
	}
	if _, err := s.SetProposalStatus(ctx, "local", create.ID, store.ProposalRejected, store.DecidedByUser, "", 0, store.ProposalPending, store.ProposalStale); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("decide twice: %v", err)
	}
	if _, err := s.SetProposalStatus(ctx, "local", upd2.ID, store.ProposalApproved, store.DecidedByUser, "", 0, store.ProposalStale); err == nil {
		t.Error("approved without a result entry")
	}
	if _, err := s.SetProposalStatus(ctx, "local", upd2.ID, store.ProposalRejected, "agent", "", 0, store.ProposalStale); err == nil {
		t.Error("decided_by agent accepted")
	}
	// Undo keeps who decided and the entry the rule wrote (ADR-0019).
	un, err := s.SetProposalStatus(ctx, "local", create.ID, store.ProposalUndone, "", "", 0, store.ProposalApproved)
	if err != nil || un.Status != store.ProposalUndone || un.DecidedBy != "rule:R1" || un.ResultEntryID != "E9" || un.ResultVersion != 1 ||
		un.DecidedAt == nil || !un.DecidedAt.Equal(*ap.DecidedAt) {
		t.Fatalf("undo: %+v %v", un, err)
	}
	rej, err := s.SetProposalStatus(ctx, "local", upd2.ID, store.ProposalRejected, store.DecidedByUser, "", 0, store.ProposalStale)
	if err != nil || rej.DecidedBy != store.DecidedByUser {
		t.Fatalf("reject: %+v %v", rej, err)
	}
	if p, _ := s.GetProposal(ctx, "local", upd1.ID); p.DecidedBy != "" {
		t.Errorf("superseded proposal has decided_by %q", p.DecidedBy)
	}
	if _, err := s.GetProposal(ctx, "other", create.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: %v", err)
	}

	for name, p := range map[string]store.Proposal{
		"create with target": {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate, TargetEntryID: "E1", TargetVersion: 1, Draft: draftOf("x"), Reason: "r"},
		"update no target":   {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeUpdate, Draft: draftOf("x"), Reason: "r"},
		"update no version":  {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeUpdate, TargetEntryID: "E1", Draft: draftOf("x"), Reason: "r"},
		"delete with draft":  {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeDelete, TargetEntryID: "E1", TargetVersion: 1, Draft: draftOf("x"), Reason: "r"},
		"create no draft":    {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate, Reason: "r"},
		"no reason":          {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate, Draft: draftOf("x")},
		"unknown key":        {AgentID: "claude-code", KeyID: "nope", Kind: store.ProposeCreate, Draft: draftOf("x"), Reason: "r"},
		"unknown kind":       {AgentID: "claude-code", KeyID: k.ID, Kind: "merge", Draft: draftOf("x"), Reason: "r"},
	} {
		if _, err := s.CreateProposal(ctx, "local", p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Shared mode finds the owner from the presented key alone (ADR-0014).
func testFindKeyByHashAcrossOwners(t *testing.T, h Harness) {
	s := h.Open(t)
	a, err := s.CreateKey(ctx, "user:a", newKey("claude-code", 'a', store.KeyApproved))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateKey(ctx, "user:b", newKey("claude-code", 'b', store.KeyPending))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []store.ClientKey{a, b} {
		got, err := s.FindKeyByHash(ctx, want.KeyHash)
		if err != nil || got.ID != want.ID || got.OwnerID != want.OwnerID || got.Status != want.Status {
			t.Errorf("find %s = %+v, %v; want %+v", want.KeyHash[:4], got, err, want)
		}
	}
	if _, err := s.FindKeyByHash(ctx, hexOf('c', 64)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown hash: %v", err)
	}
	if _, err := s.CreateKey(ctx, "user:b", newKey("codex", 'a', store.KeyPending)); !errors.Is(err, store.ErrDuplicateKey) {
		t.Errorf("hash reused by another owner: %v", err)
	}
	err = s.InTx(ctx, func(tx store.Tx) error {
		got, err := tx.FindKeyByHash(ctx, a.KeyHash)
		if err == nil && got.ID != a.ID {
			err = fmt.Errorf("in tx: %+v", got)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

func testUsers(t *testing.T, h Harness) {
	s := h.Open(t)
	if _, err := s.GetUser(ctx, "user:a"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	u, err := s.UpsertUser(ctx, store.User{OwnerID: "user:a", Issuer: "https://idp", Subject: "a", Name: "Ada",
		TeamIDs: []string{"platform", "data"}, Roles: []string{"team_admin:platform"}})
	if err != nil {
		t.Fatal(err)
	}
	if u.Disabled || fmt.Sprint(u.TeamIDs) != "[data platform]" || u.SoleTeam() != "" || len(u.Roles) != 1 || u.CreatedAt.IsZero() || !u.CreatedAt.Equal(u.LastLoginAt) {
		t.Fatalf("created = %+v", u)
	}
	if _, err := s.SetUserDisabled(ctx, "user:a", true); err != nil {
		t.Fatal(err)
	}
	// A later login updates name, teams (as a set), roles and last login;
	// it keeps created_at and the disabled flag.
	one, err := s.UpsertUser(ctx, store.User{OwnerID: "user:a", Issuer: "https://idp", Subject: "a", Name: "Ada", TeamIDs: []string{"data"}})
	if err != nil || fmt.Sprint(one.TeamIDs) != "[data]" || one.SoleTeam() != "data" {
		t.Fatalf("left platform = %+v %v", one, err)
	}
	again, err := s.UpsertUser(ctx, store.User{OwnerID: "user:a", Issuer: "https://idp", Subject: "a", Name: "Ada L."})
	if err != nil {
		t.Fatal(err)
	}
	if again.Name != "Ada L." || again.TeamIDs == nil || len(again.TeamIDs) != 0 || len(again.Roles) != 0 || again.Roles == nil ||
		!again.Disabled || !again.CreatedAt.Equal(u.CreatedAt) || !again.LastLoginAt.After(u.LastLoginAt) {
		t.Errorf("updated = %+v", again)
	}
	if _, err := s.UpsertUser(ctx, store.User{OwnerID: "user:b", Issuer: "https://idp", Subject: "b", Name: "Bo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUser(ctx, store.User{OwnerID: "user:b", Issuer: "https://idp", Subject: "b", Name: "Bo", TeamIDs: []string{"sec", "data"}}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListUsers(ctx)
	if err != nil || len(list) != 2 || list[0].OwnerID != "user:b" || fmt.Sprint(list[0].TeamIDs) != "[data sec]" ||
		list[1].TeamIDs == nil || len(list[1].TeamIDs) != 0 {
		t.Errorf("list = %+v, %v", list, err)
	}
	if _, err := s.UpsertUser(ctx, store.User{OwnerID: "user:c", Issuer: "https://idp", Subject: "a", Name: "x"}); !errors.Is(err, store.ErrDuplicateKey) {
		t.Errorf("same issuer and subject under another owner: %v", err)
	}
	if _, err := s.UpsertUser(ctx, store.User{OwnerID: "user:d", Issuer: "https://idp", Subject: "d"}); err == nil {
		t.Error("user without a name accepted")
	}
	if _, err := s.SetUserDisabled(ctx, "user:nobody", true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("disable missing user: %v", err)
	}
}

func testSessions(t *testing.T, h Harness) {
	s := h.Open(t)
	clock := NewClock()
	for _, o := range []string{"user:a", "user:b"} {
		if _, err := s.UpsertUser(ctx, store.User{OwnerID: o, Issuer: "https://idp", Subject: o, Name: o}); err != nil {
			t.Fatal(err)
		}
	}
	t0 := clock.Now()
	mk := func(c byte, owner string, created time.Time) store.Session {
		sess := store.Session{IDHash: hexOf(c, 64), OwnerID: owner, CreatedAt: created, LastSeenAt: created}
		if err := s.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		return sess
	}
	a := mk('a', "user:a", t0)
	mk('b', "user:b", t0)
	mk('c', "user:a", t0.Add(time.Hour))
	if err := s.CreateSession(ctx, store.Session{IDHash: hexOf('d', 64), OwnerID: "user:nobody", CreatedAt: t0, LastSeenAt: t0}); err == nil {
		t.Error("session for an unknown user accepted")
	}
	got, err := s.GetSession(ctx, a.IDHash)
	if err != nil || got.OwnerID != "user:a" || !got.CreatedAt.Equal(t0) {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if err := s.TouchSession(ctx, a.IDHash, t0.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetSession(ctx, a.IDHash); !got.LastSeenAt.Equal(t0.Add(30 * time.Minute)) {
		t.Errorf("touched = %+v", got)
	}
	if err := s.TouchSession(ctx, hexOf('e', 64), t0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("touch missing: %v", err)
	}
	// Idle before t0+10m removes b (last seen t0); created before t0 removes nothing more.
	if n, err := s.DeleteSessions(ctx, t0.Add(10*time.Minute), t0); err != nil || n != 1 {
		t.Errorf("delete idle = %d, %v", n, err)
	}
	if _, err := s.GetSession(ctx, hexOf('b', 64)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("idle session kept: %v", err)
	}
	// Disabling a user ends their sessions.
	if _, err := s.SetUserDisabled(ctx, "user:a", true); err != nil {
		t.Fatal(err)
	}
	for _, c := range []byte{'a', 'c'} {
		if _, err := s.GetSession(ctx, hexOf(c, 64)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("session %c of a disabled user kept: %v", c, err)
		}
	}
	mk('f', "user:b", t0)
	if err := s.DeleteSession(ctx, hexOf('f', 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(ctx, hexOf('f', 64)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted session kept: %v", err)
	}
}

func testLoginStates(t *testing.T, h Harness) {
	s := h.Open(t)
	t0 := NewClock().Now()
	st := store.LoginState{StateHash: hexOf('a', 64), Nonce: "n", Verifier: "v", CreatedAt: t0}
	if err := s.PutLoginState(ctx, st); err != nil {
		t.Fatal(err)
	}
	if err := s.PutLoginState(ctx, store.LoginState{StateHash: hexOf('b', 64), Nonce: "n", Verifier: "v", CreatedAt: t0.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutLoginState(ctx, st); !errors.Is(err, store.ErrDuplicateKey) {
		t.Errorf("reused state: %v", err)
	}
	got, err := s.TakeLoginState(ctx, st.StateHash)
	if err != nil || got.Nonce != "n" || got.Verifier != "v" || !got.CreatedAt.Equal(t0) {
		t.Fatalf("take = %+v, %v", got, err)
	}
	if _, err := s.TakeLoginState(ctx, st.StateHash); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("state taken twice: %v", err)
	}
	if n, err := s.DeleteLoginStates(ctx, t0); err != nil || n != 1 {
		t.Errorf("delete old = %d, %v", n, err)
	}
}

// Org and team entries live under their own owners, never restricted;
// users hold only their own scopes (ADR-0013).
func testScopeMustFitOwner(t *testing.T, h Harness) {
	s := h.Open(t)
	org := content(profile.OrgScope(), profile.CategoryBoundary, "deploys", "No deploys on Friday.")
	if _, err := s.CreateEntry(ctx, "org", org); err != nil {
		t.Fatal(err)
	}
	team, err := s.CreateEntry(ctx, "team:platform", content(profile.TeamScope(), profile.CategoryStyle, "tone", "Terse."))
	if err != nil {
		t.Fatal(err)
	}
	restricted := org
	restricted.Key, restricted.Sensitivity = "r", profile.SensitivityRestricted
	for name, f := range map[string]func() error{
		"org entry under a user": func() error { _, err := s.CreateEntry(ctx, "user:a", org); return err },
		"user entry under org": func() error {
			_, err := s.CreateEntry(ctx, "org", content(profile.UserScope(), profile.CategoryStyle, "x", "x"))
			return err
		},
		"team entry under org": func() error {
			_, err := s.CreateEntry(ctx, "org", content(profile.TeamScope(), profile.CategoryStyle, "x", "x"))
			return err
		},
		"restricted org entry": func() error { _, err := s.CreateEntry(ctx, "org", restricted); return err },
		"team entry moved to user scope": func() error {
			_, err := s.UpdateEntry(ctx, "team:platform", team.ID, team.Version, content(profile.UserScope(), profile.CategoryStyle, "tone", "x"))
			return err
		},
		"team entry made restricted": func() error {
			r := content(profile.TeamScope(), profile.CategoryStyle, "tone", "x")
			r.Sensitivity = profile.SensitivityRestricted
			_, err := s.UpdateEntry(ctx, "team:platform", team.ID, team.Version, r)
			return err
		},
	} {
		if err := f(); !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := s.CreateEntry(ctx, "local", restricted); err != nil {
		t.Errorf("local mode holds any scope: %v", err)
	}
}

// Each owner has at most one binding of a hiveD agent that is not
// revoked, and several owners may bind the same agent (ADR-0015,
// amended). ListBindings returns them across owners, those not revoked
// first, then newest first.
func testHivedBindings(t *testing.T, h Harness) {
	s := h.Open(t)
	agent := store.HivedAgent{Hive: "acme", Colony: "research", Agent: "profile-lane"}
	bind := func(owner string, c byte) (store.ClientKey, error) {
		a := agent
		return s.CreateKey(ctx, owner, store.ClientKey{AgentID: "mind-profile", KeyHash: hexOf(c, 64), Fingerprint: hexOf(c, 16),
			Status: store.KeyApproved, Origin: store.KeyOriginHived, Client: "hived", Hived: &a})
	}
	ids := func() []string {
		t.Helper()
		ks, err := s.ListBindings(ctx, agent)
		if err != nil || ks == nil {
			t.Fatalf("list bindings: %v, %v", ks, err)
		}
		out := []string{}
		for _, k := range ks {
			out = append(out, k.ID)
		}
		return out
	}
	if got := ids(); len(got) != 0 {
		t.Fatalf("unbound: %v", got)
	}
	a, err := bind("user:a", 'a')
	if err != nil {
		t.Fatal(err)
	}
	ks, err := s.ListBindings(ctx, agent)
	if err != nil || len(ks) != 1 || ks[0].ID != a.ID || ks[0].OwnerID != "user:a" || ks[0].Hived == nil || *ks[0].Hived != agent || ks[0].Origin != store.KeyOriginHived {
		t.Fatalf("list = %+v, %v", ks, err)
	}
	if k, _ := s.GetKey(ctx, "user:a", a.ID); k.Hived == nil || *k.Hived != agent {
		t.Errorf("GetKey lost the binding: %+v", k)
	}
	if _, err := bind("user:a", 'b'); !errors.Is(err, store.ErrDuplicateKey) {
		t.Errorf("second active binding of one owner: %v", err)
	}
	b, err := bind("user:b", 'c')
	if err != nil {
		t.Fatalf("another owner binds the same agent: %v", err)
	}
	if got := ids(); len(got) != 2 || got[0] != b.ID || got[1] != a.ID {
		t.Errorf("two owners, newest first: %v", got)
	}
	other := agent
	other.Agent = "other"
	if _, err := s.CreateKey(ctx, "user:b", store.ClientKey{AgentID: "x", KeyHash: hexOf('f', 64), Fingerprint: hexOf('f', 16),
		Status: store.KeyApproved, Origin: store.KeyOriginHived, Client: "hived", Hived: &other}); err != nil {
		t.Errorf("another agent: %v", err)
	}
	for name, k := range map[string]store.ClientKey{
		"hived without agent": {AgentID: "x", KeyHash: hexOf('d', 64), Fingerprint: hexOf('d', 16), Status: store.KeyApproved, Origin: store.KeyOriginHived},
		"issued with agent":   {AgentID: "x", KeyHash: hexOf('d', 64), Fingerprint: hexOf('d', 16), Status: store.KeyApproved, Origin: store.KeyOriginIssued, Hived: &other},
		"bad hive":            {AgentID: "x", KeyHash: hexOf('d', 64), Fingerprint: hexOf('d', 16), Status: store.KeyApproved, Origin: store.KeyOriginHived, Hived: &store.HivedAgent{Hive: "../x", Colony: "c", Agent: "a"}},
	} {
		if _, err := s.CreateKey(ctx, "user:b", k); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := s.RevokeKey(ctx, "user:b", b.ID); err != nil {
		t.Fatal(err)
	}
	if got := ids(); len(got) != 2 || got[0] != a.ID || got[1] != b.ID {
		t.Errorf("not revoked first: %v", got)
	}
	e, err := bind("user:b", 'e')
	if err != nil {
		t.Fatalf("rebind after revoke: %v", err)
	}
	if got := ids(); len(got) != 3 || got[0] != e.ID || got[1] != a.ID || got[2] != b.ID {
		t.Errorf("after rebind: %v", got)
	}
	if ks, _ := s.ListKeys(ctx, "user:a", ""); len(ks) != 1 || ks[0].Hived == nil {
		t.Errorf("list = %+v", ks)
	}
}

// testImportEntryVersions moves an owner's versions to another owner
// with ids, versions and timestamps kept.
func testImportEntryVersions(t *testing.T, h Harness) {
	src, dst := h.Open(t), h.Open(t)
	a, _ := src.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "one"))
	src.UpdateEntry(ctx, "local", a.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "two"))
	b, _ := src.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryContext, "", "gone"))
	src.DeleteEntry(ctx, "local", b.ID, 1)
	versions, err := src.ListEntryVersions(ctx, "local")
	if err != nil || len(versions) != 4 {
		t.Fatalf("versions = %d, %v", len(versions), err)
	}
	if err := dst.ImportEntryVersions(ctx, "user:x", versions); err != nil {
		t.Fatal(err)
	}
	got, err := dst.ListEntryVersions(ctx, "user:x")
	if err != nil || len(got) != 4 {
		t.Fatalf("imported versions = %d, %v", len(got), err)
	}
	for i := range got {
		w := versions[i]
		w.OwnerID = "user:x"
		if !reflect.DeepEqual(normEntry(got[i]), normEntry(w)) {
			t.Errorf("version %d:\n got %+v\nwant %+v", i, got[i], w)
		}
	}
	cur, err := dst.GetEntry(ctx, "user:x", a.ID)
	if err != nil || cur.Version != 2 || cur.Value.Text != "two" || !cur.CreatedAt.Equal(a.CreatedAt) {
		t.Errorf("current a = %+v, %v", cur, err)
	}
	if del, _ := dst.GetEntry(ctx, "user:x", b.ID); !del.Deleted() || del.Version != 2 {
		t.Errorf("current b = %+v", del)
	}
	// It keeps working as an entry: the next update is version 3.
	if up, err := dst.UpdateEntry(ctx, "user:x", a.ID, 2, content(profile.UserScope(), profile.CategoryStyle, "tone", "three")); err != nil || up.Version != 3 {
		t.Errorf("update after import: %+v, %v", up, err)
	}
	// Ids are unique across owners: the same file again is refused whole.
	if err := dst.ImportEntryVersions(ctx, "user:y", versions); !errors.Is(err, store.ErrConflict) {
		t.Errorf("second import: %v", err)
	}
	if es, _ := dst.ListEntries(ctx, "user:y", store.ListOptions{IncludeDeleted: true}); len(es) != 0 {
		t.Errorf("a refused import left %d entries", len(es))
	}
}

func normEntry(e profile.Entry) profile.Entry {
	e.CreatedAt, e.UpdatedAt = e.CreatedAt.UTC(), e.UpdatedAt.UTC()
	if e.DeletedAt != nil {
		d := e.DeletedAt.UTC()
		e.DeletedAt = &d
	}
	if len(e.Schema) == 0 {
		e.Schema = nil
	}
	return e
}

func testImportedLedgers(t *testing.T, h Harness) {
	s := h.Open(t)
	var evs []ledger.Event
	for _, p := range []string{"one", "two"} {
		e, err := s.AppendEvent(ctx, ev("codex", p))
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	if ls, err := s.ListImportedLedgers(ctx, "user:x"); err != nil || len(ls) != 0 {
		t.Fatalf("none yet: %v, %v", ls, err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, l := range []store.ImportedLedger{
		{SourceOwnerID: "local", ImportedAt: at, Events: evs},
		{SourceOwnerID: "user:old", ImportedAt: at, Events: nil},
	} {
		if err := s.AddImportedLedger(ctx, "user:x", l); err != nil {
			t.Fatal(err)
		}
	}
	ls, err := s.ListImportedLedgers(ctx, "user:x")
	if err != nil || len(ls) != 2 || ls[0].SourceOwnerID != "local" || ls[1].SourceOwnerID != "user:old" ||
		!ls[0].ImportedAt.Equal(at) || len(ls[1].Events) != 0 {
		t.Fatalf("imported = %+v, %v", ls, err)
	}
	if r := ledger.Verify(ls[0].Events, &ledger.Head{Seq: 2, Hash: evs[1].Hash}); !r.OK {
		t.Errorf("imported chain no longer verifies: %+v", r)
	}
	if other, _ := s.ListImportedLedgers(ctx, "local"); len(other) != 0 {
		t.Errorf("another owner sees %d imported chains", len(other))
	}
	// An import record with a head round-trips.
	e, err := s.AppendEvent(ctx, ledger.Draft{OwnerID: "user:x", AgentID: ledger.OwnerAgent, Client: ledger.ClientCLI,
		Purpose: "import", Kind: ledger.KindImport, ImportHead: &ledger.ImportHead{OwnerID: "local", Seq: 2, Hash: evs[1].Hash}})
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := s.ListEvents(ctx, "user:x", store.LedgerFilter{})
	if len(stored) != 1 || stored[0].ImportHead == nil || *stored[0].ImportHead != *e.ImportHead || stored[0].Hash != e.Hash {
		t.Errorf("stored import record = %+v", stored)
	}
	if r := verifyStored(t, s, "user:x"); !r.OK {
		t.Errorf("verify: %+v", r)
	}
}

func newRule(t *testing.T, id, owner, agent string, cats ...string) rules.Rule {
	t.Helper()
	r, err := rules.New(rules.Input{AgentID: agent, Kinds: []string{"create", "update"}, Categories: cats,
		Scopes: []string{"agent", "workspace:*"}, DailyCap: 3}, id, owner, time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Rules are immutable, one unrevoked per agent; a new one revokes the old
// one in the same transaction (ADR-0019).
func testRulesReplaceAndRevoke(t *testing.T, h Harness) {
	s := h.Open(t)
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	r1 := newRule(t, "R1", "local", "claude-code", "style")
	r1.ExpiresAt = &exp
	got, err := s.ReplaceRule(ctx, r1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, r1) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, r1)
	}
	if cur, _ := s.CurrentRule(ctx, "local", "claude-code"); cur == nil || cur.ID != "R1" {
		t.Fatalf("current = %+v", cur)
	}
	r2, err := s.ReplaceRule(ctx, newRule(t, "R2", "local", "claude-code", "style", "preference"))
	if err != nil {
		t.Fatal(err)
	}
	if old, _ := s.GetRule(ctx, "local", "R1"); old.RevokedAt == nil {
		t.Error("previous rule not revoked")
	}
	if cur, _ := s.CurrentRule(ctx, "local", "claude-code"); cur == nil || cur.ID != r2.ID {
		t.Errorf("current after replace = %+v", cur)
	}
	if _, err := s.ReplaceRule(ctx, newRule(t, "R3", "local", "codex", "context")); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListRules(ctx, "local", ""); len(all) != 3 || all[0].ID != "R3" {
		t.Errorf("all newest first = %+v", all)
	}
	if mine, _ := s.ListRules(ctx, "local", "claude-code"); len(mine) != 2 || mine[0].ID != "R2" || mine[1].ID != "R1" {
		t.Errorf("claude-code = %+v", mine)
	}
	rv, err := s.RevokeRule(ctx, "local", "R2")
	if err != nil || rv.RevokedAt == nil {
		t.Fatalf("revoke: %+v %v", rv, err)
	}
	if _, err := s.RevokeRule(ctx, "local", "R2"); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("revoke twice: %v", err)
	}
	if cur, _ := s.CurrentRule(ctx, "local", "claude-code"); cur != nil {
		t.Errorf("current after revoke = %+v", cur)
	}
	if _, err := s.GetRule(ctx, "other", "R3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: %v", err)
	}
	if _, err := s.RevokeRule(ctx, "other", "R3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("revoke other owner's: %v", err)
	}
	if l, _ := s.ListRules(ctx, "other", ""); len(l) != 0 {
		t.Errorf("other owner lists %+v", l)
	}
	bad := newRule(t, "R4", "local", "claude-code", "style")
	bad.Categories = []profile.Category{profile.CategoryBoundary}
	if _, err := s.ReplaceRule(ctx, bad); !errors.Is(err, rules.ErrInvalid) {
		t.Errorf("boundary rule stored: %v", err)
	}
	// A failed replace leaves the agent's rule as it was.
	if _, err := s.ReplaceRule(ctx, newRule(t, "R5", "local", "codex", "style")); err != nil {
		t.Fatal(err)
	}
	if err := s.InTx(ctx, func(tx store.Tx) error {
		if _, err := tx.ReplaceRule(ctx, newRule(t, "R6", "local", "codex", "style")); err != nil {
			return err
		}
		return errors.New("roll back")
	}); err == nil {
		t.Fatal("tx did not fail")
	}
	if cur, _ := s.CurrentRule(ctx, "local", "codex"); cur == nil || cur.ID != "R5" {
		t.Errorf("after rollback current = %+v", cur)
	}
}

// RuleUsage counts a rule's approvals since a time and finds the last one.
func testRuleUsage(t *testing.T, h Harness) {
	s := h.Open(t)
	if _, err := s.ReplaceRule(ctx, newRule(t, "R1", "local", "claude-code", "style")); err != nil {
		t.Fatal(err)
	}
	u, err := s.RuleUsage(ctx, "local", "R1", time.Time{})
	if err != nil || u.Approved != 0 || u.LastUsedAt != nil {
		t.Fatalf("unused = %+v %v", u, err)
	}
	k, _ := s.CreateKey(ctx, "local", newKey("claude-code", 'a', store.KeyApproved))
	var decided []time.Time
	for i, by := range []string{"rule:R1", "rule:R1", store.DecidedByUser, "rule:R2"} {
		p, err := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate,
			Draft: draftOf(fmt.Sprint(i)), Reason: "r"})
		if err != nil {
			t.Fatal(err)
		}
		p, err = s.SetProposalStatus(ctx, "local", p.ID, store.ProposalApproved, by, fmt.Sprintf("E%d", i), 1, store.ProposalPending)
		if err != nil {
			t.Fatal(err)
		}
		decided = append(decided, *p.DecidedAt)
	}
	u, err = s.RuleUsage(ctx, "local", "R1", time.Time{})
	if err != nil || u.Approved != 2 || u.LastUsedAt == nil || !u.LastUsedAt.Equal(decided[1]) {
		t.Fatalf("all time = %+v %v, want 2 and last %v", u, err, decided[1])
	}
	// Only decisions after since count; the last use is still reported.
	if u, _ = s.RuleUsage(ctx, "local", "R1", decided[0]); u.Approved != 1 || u.LastUsedAt == nil {
		t.Errorf("since first = %+v", u)
	}
	if u, _ = s.RuleUsage(ctx, "local", "R1", decided[1]); u.Approved != 0 || u.LastUsedAt == nil {
		t.Errorf("since last = %+v", u)
	}
	if u, _ = s.RuleUsage(ctx, "other", "R1", time.Time{}); u.Approved != 0 || u.LastUsedAt != nil {
		t.Errorf("other owner = %+v", u)
	}
}
