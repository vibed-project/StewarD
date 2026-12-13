package sqlite

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

// Migration 0005 rebuilds client_keys; keys that access requests and
// proposals reference must survive with their ids, and foreign keys
// must still hold.
func TestUpgradeRebuildsClientKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	old, err := Open(ctx, path, Options{migrateTo: 4})
	if err != nil {
		t.Fatal(err)
	}
	// Raw inserts: the 0004 schema predates the hived columns the driver now writes.
	k := store.ClientKey{ID: "k1", KeyHash: hex('a', 64)}
	if _, err := old.DB().ExecContext(ctx, `INSERT INTO client_keys (id, owner_id, agent_id, key_hash, fingerprint, status, origin, client, created_at, approved_at)
		VALUES ('k1', 'local', 'claude-code', ?, ?, 'approved', 'stdio', 'claude-code', '2026-12-13T09:00:00.000Z', '2026-12-13T09:00:00.000Z')`,
		k.KeyHash, hex('a', 16)); err != nil {
		t.Fatal(err)
	}
	if _, err := old.DB().ExecContext(ctx, `INSERT INTO access_requests (id, owner_id, agent_id, key_id, categories, reason, status, created_at)
		VALUES ('r1', 'local', 'claude-code', ?, '["context"]', 'time zone', 'open', '2026-12-13T10:00:00.000Z')`, k.ID); err != nil {
		t.Fatal(err)
	}
	old.Close()

	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	got, err := s.GetKey(ctx, "local", k.ID)
	if err != nil || got.KeyHash != k.KeyHash || got.Origin != store.KeyOriginStdio || got.Hived != nil {
		t.Fatalf("key after upgrade = %+v, %v", got, err)
	}
	if r, err := s.GetRequest(ctx, "local", "r1"); err != nil || r.KeyID != k.ID {
		t.Errorf("request after upgrade = %+v, %v", r, err)
	}
	rows, err := s.DB().QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Error("foreign key violations after the upgrade")
	}
	// The rebuilt table still enforces the key rules.
	if _, err := s.CreateKey(ctx, "local", store.ClientKey{AgentID: "x", KeyHash: hex('a', 64), Fingerprint: hex('a', 16),
		Status: store.KeyApproved, Origin: store.KeyOriginIssued}); err != store.ErrDuplicateKey {
		t.Errorf("duplicate hash: %v", err)
	}
}

func hex(c byte, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = c
	}
	return string(b)
}

// Migration 0006 rebuilds access_events; every record, its hash and the
// append-only triggers must survive.
func TestUpgradeRebuildsLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	old, err := Open(ctx, path, Options{migrateTo: 5})
	if err != nil {
		t.Fatal(err)
	}
	g := "G1"
	n := 0
	var (
		head   *ledger.Event
		before []ledger.Event
	)
	for _, d := range []ledger.Draft{
		{OwnerID: "local", AgentID: "claude-code", Client: "claude-code", SessionID: "s1", Purpose: "code", Decision: ledger.DecisionDelivered,
			Entries: []ledger.EntryRef{{ID: "E1", Version: 1}}, GrantID: &g, KeyID: "K1", IdentityVerified: true},
		{OwnerID: "local", AgentID: "claude-code", Client: "claude-code", Purpose: "check_outcome", Kind: ledger.KindCheck,
			Outcome: ledger.OutcomeFail, ErrorCount: &[]int{2}[0], Entries: []ledger.EntryRef{{ID: "E1", Version: 1}}, GrantID: &g, KeyID: "K1"},
		{OwnerID: "local", AgentID: "x", Client: "x", Purpose: "p", Decision: ledger.DecisionDenied},
	} {
		// Written as a version-5 database stores them: no import_head.
		e, err := ledger.Next(head, d, fmt.Sprintf("EV%d", n+1), time.Date(2026, 1, 1, 0, 0, n, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		entries, _ := json.Marshal(e.Entries)
		var kind, outcome, errCount, decision any
		if e.Kind != "" {
			kind, outcome, errCount = string(e.Kind), string(e.Outcome), *e.ErrorCount
		} else {
			decision = string(e.Decision)
		}
		if _, err := old.DB().ExecContext(ctx, `INSERT INTO access_events (id, owner_id, seq, ts, agent_id, identity_verified,
			client, session_id, workspace_id, purpose, entries, grant_id, decision, key_id, kind, outcome, error_count, prev_hash, hash)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.ID, e.OwnerID, e.Seq, formatTime(e.TS), e.AgentID, e.IdentityVerified, e.Client, e.SessionID, e.WorkspaceID,
			e.Purpose, string(entries), e.GrantID, decision, nullStr(e.KeyID), kind, outcome, errCount, e.PrevHash, e.Hash); err != nil {
			t.Fatal(err)
		}
		head = &e
		before = append(before, e)
		n++
	}
	old.Close()

	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	after, err := s.ListEvents(ctx, "local", store.LedgerFilter{})
	if err != nil || len(after) != n {
		t.Fatalf("events after upgrade = %d, %v", len(after), err)
	}
	for i := range before {
		b, _ := json.Marshal(before[i])
		a, _ := json.Marshal(after[i])
		if string(a) != string(b) {
			t.Errorf("event %d changed:\n%s\n%s", i, b, a)
		}
	}
	if r := ledger.Verify(after, nil); !r.OK {
		t.Errorf("verify after upgrade: %+v", r)
	}
	if _, err := s.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: ledger.OwnerAgent, Client: ledger.ClientCLI,
		Purpose: "export", Kind: ledger.KindExport}); err != nil {
		t.Errorf("export event after upgrade: %v", err)
	}
	for _, q := range []string{`UPDATE access_events SET purpose = 'x'`, `DELETE FROM access_events`} {
		if _, err := s.DB().ExecContext(ctx, q); err == nil {
			t.Errorf("%s: allowed after upgrade", q)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO access_events (id, owner_id, seq, ts, agent_id, identity_verified, client,
		session_id, workspace_id, purpose, entries, prev_hash, hash, kind)
		VALUES ('z', 'local', 99, 't', 'a', 0, 'c', '', '', 'p', '[]', 'h', 'h', 'write')`); err == nil {
		t.Error("unknown kind accepted after upgrade")
	}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// A database a newer stewardd migrated further is refused, not opened
// and written with this version's assumptions (ADR-0018).
func TestOpenRefusesNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (999, '2027-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	_, err = Open(ctx, path, Options{})
	if !errors.Is(err, store.ErrNewerSchema) || !strings.Contains(err.Error(), "schema version 999") {
		t.Fatalf("Open = %v, want ErrNewerSchema", err)
	}
}
