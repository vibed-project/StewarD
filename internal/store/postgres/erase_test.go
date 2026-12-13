package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/erase"
	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/storetest"
)

func hexOf(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// fillAccount gives owner a row in every table erase must empty.
func fillAccount(t *testing.T, s *Store, owner, subject string) {
	t.Helper()
	if _, err := s.UpsertUser(ctx, store.User{OwnerID: owner, Issuer: "https://idp", Subject: subject, Name: subject}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, store.Session{IDHash: hexOf("session " + subject), OwnerID: owner,
		CreatedAt: s.now(), LastSeenAt: s.now()}); err != nil {
		t.Fatal(err)
	}
	e, err := s.CreateEntry(ctx, owner, profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryContext,
		Value: profile.Value{Text: "secret of " + subject}, Sensitivity: profile.SensitivityNormal, Source: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateEntry(ctx, owner, e.ID, 1, profile.Entry{Scope: e.Scope, Category: e.Category,
		Value: profile.Value{Text: "newer secret of " + subject}, Sensitivity: e.Sensitivity, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	k, err := s.CreateKey(ctx, owner, store.ClientKey{AgentID: "codex", KeyHash: hexOf("key " + subject), Fingerprint: hexOf("fp " + subject)[:16],
		Status: store.KeyApproved, Origin: store.KeyOriginIssued})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateKey(ctx, owner, store.ClientKey{AgentID: "hive-agent", KeyHash: hexOf("hive " + subject),
		Fingerprint: hexOf("hive fp " + subject)[:16], Client: "hived", Status: store.KeyApproved, Origin: store.KeyOriginHived,
		Hived: &store.HivedAgent{Hive: "h", Colony: "c", Agent: subject}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceGrant(ctx, grants.Default("G-"+subject, owner, "codex", s.now())); err != nil {
		t.Fatal(err)
	}
	r, err := rules.New(rules.Input{AgentID: "codex", Kinds: []string{"create"}, Categories: []string{"style"},
		Scopes: []string{"agent"}}, "R-"+subject, owner, s.now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceRule(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRequest(ctx, owner, store.AccessRequest{AgentID: "codex", KeyID: k.ID,
		Categories: []profile.Category{profile.CategoryStyle}, Reason: "r"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProposal(ctx, owner, store.Proposal{AgentID: "codex", KeyID: k.ID, Kind: store.ProposeUpdate,
		TargetEntryID: e.ID, TargetVersion: 2, Reason: "quotes the secret of " + subject,
		Draft: &store.EntryDraft{Scope: e.Scope, Category: e.Category, Value: profile.Value{Text: "x"}, Sensitivity: e.Sensitivity}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddImportedLedger(ctx, owner, store.ImportedLedger{SourceOwnerID: "local", ImportedAt: s.now()}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"one", "two"} {
		if _, err := s.AppendEvent(ctx, ledger.Draft{OwnerID: owner, AgentID: "codex", Client: "codex", Purpose: p,
			Entries: []ledger.EntryRef{{ID: e.ID, Version: 2}}, Decision: ledger.DecisionDelivered}); err != nil {
			t.Fatal(err)
		}
	}
}

// rowsOf counts the owner's rows in every table that holds owner data.
func rowsOf(t *testing.T, s *Store, owner string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"users", "sessions", "entries", "entry_versions", "client_keys", "grants",
		"access_requests", "proposals", "access_events", "imported_ledgers", "rules"} {
		var n int
		if err := s.DB().QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE owner_id = $1`, owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			out[table] = n
		}
	}
	return out
}

func TestEraseAccount(t *testing.T) {
	s := openAt(t, emptySchema(t), storetest.NewClock())
	ada, bo, cy := "user:ada", "user:bo", "user:cy"
	for owner, sub := range map[string]string{ada: "ada", bo: "bo", cy: "cy"} {
		fillAccount(t, s, owner, sub)
	}
	before := rowsOf(t, s, bo)
	if len(before) != 11 {
		t.Fatalf("fixture misses a table: %v", before)
	}

	// Ada erases herself: nothing of hers is left, the users row neither.
	if err := erase.EraseAccount(ctx, s, erase.Account{OwnerID: ada, By: ada}); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(t, s, ada); len(got) != 0 {
		t.Errorf("rows left after self erase: %v", got)
	}

	// An admin may erase only a disabled user, and the row stays disabled.
	if err := erase.EraseAccount(ctx, s, erase.Account{OwnerID: bo, By: cy}); !errors.Is(err, erase.ErrNotDisabled) {
		t.Fatalf("erase an enabled user: %v", err)
	}
	if got := rowsOf(t, s, bo); len(got) != 11 {
		t.Errorf("a refused erase changed rows: %v", got)
	}
	if _, err := s.SetUserDisabled(ctx, bo, true); err != nil {
		t.Fatal(err)
	}
	if err := erase.EraseAccount(ctx, s, erase.Account{OwnerID: bo, By: cy}); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(t, s, bo); len(got) != 1 || got["users"] != 1 {
		t.Errorf("rows left after admin erase: %v", got)
	}
	if u, _ := s.GetUser(ctx, bo); !u.Disabled || u.Name != "" || u.Subject != "bo" {
		t.Errorf("erased user row = %+v", u)
	}

	// Cy's data and chain are untouched.
	if got := rowsOf(t, s, cy); len(got) != 11 {
		t.Errorf("cy's rows: %v", got)
	}
	if r := verifyStored(t, s, cy); !r.OK || r.Count != 2 {
		t.Errorf("cy's chain: %+v", r)
	}
	for owner, by := range map[string]string{ada: ada, bo: cy} {
		var n int
		s.DB().QueryRow(`SELECT COUNT(*) FROM erasures WHERE owner_id = $1 AND erased_by = $2`, owner, by).Scan(&n)
		if n != 1 {
			t.Errorf("erasures of %s by %s = %d", owner, by, n)
		}
	}

	// Refusals: unknown users, spaces.
	if err := erase.EraseAccount(ctx, s, erase.Account{OwnerID: "user:nobody", By: "user:nobody"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown user: %v", err)
	}
	for _, owner := range []string{"org", "team:platform"} {
		if err := erase.EraseAccount(ctx, s, erase.Account{OwnerID: owner, By: cy}); !errors.Is(err, erase.ErrNotUser) {
			t.Errorf("erase %s: %v", owner, err)
		}
	}
}

// The triggers let a delete through only inside steward_erase_owner, for
// that owner: afterwards, and for anyone else, they refuse as before.
func TestEraseKeepsTheTriggers(t *testing.T) {
	s := openAt(t, emptySchema(t), storetest.NewClock())
	fillAccount(t, s, "user:ada", "ada")
	fillAccount(t, s, "user:cy", "cy")
	if err := erase.EraseAccount(ctx, s, erase.Account{OwnerID: "user:ada", By: "user:ada"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DELETE FROM access_events`, `DELETE FROM grants`, `DELETE FROM imported_ledgers`, `UPDATE imported_ledgers SET events = '[]'`,
		`DELETE FROM rules`, `UPDATE rules SET daily_cap = 1`} {
		if _, err := s.DB().Exec(q); err == nil {
			t.Errorf("%s after an erase: no error", q)
		}
	}
	// Setting the variable by hand for another owner does not help with
	// rows of a third; and the function refuses non-user owners.
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	tx.Exec(`SELECT set_config('steward.erase_owner', 'user:ada', true)`)
	if _, err := tx.Exec(`DELETE FROM access_events WHERE owner_id = 'user:cy'`); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("delete cy's events while erasing ada: %v", err)
	}
	tx.Rollback()
	if _, err := s.DB().Exec(`SELECT steward_erase_owner('org')`); err == nil || !strings.Contains(err.Error(), "only user owners") {
		t.Errorf("erase org: %v", err)
	}
	if r := verifyStored(t, s, "user:cy"); !r.OK || r.Count != 2 {
		t.Errorf("cy's chain: %+v", r)
	}
}
