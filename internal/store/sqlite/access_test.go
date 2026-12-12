package sqlite

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

// Grants are immutable apart from revoked_at, enforced by triggers.
func TestGrantsAreImmutableInTheDatabase(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, g := range []grants.Grant{
		grants.Default("G1", "local", "claude-code", now),
		grants.Default("G2", "local", "claude-code", now), // revokes G1
		grants.Default("G3", "local", "codex", now),
	} {
		if _, err := s.ReplaceGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	for name, q := range map[string]string{
		"change categories": `UPDATE grants SET categories = '["boundary"]' WHERE id = 'G3'`,
		"unrevoke":          `UPDATE grants SET revoked_at = NULL WHERE id = 'G1'`,
		"delete":            `DELETE FROM grants WHERE id = 'G3'`,
	} {
		if _, err := s.DB().Exec(q); err == nil || !strings.Contains(err.Error(), "grants") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDecisionAndKeyIDRoundTrip(t *testing.T) {
	s := open(t)
	g := "G1"
	for _, d := range []ledger.Draft{
		{OwnerID: "local", AgentID: "a", Purpose: "p", Decision: ledger.DecisionDenied},
		{OwnerID: "local", AgentID: "a", Purpose: "p", Decision: ledger.DecisionPending, KeyID: "K1"},
		{OwnerID: "local", AgentID: "a", Purpose: "p", Decision: ledger.DecisionDelivered, KeyID: "K1", GrantID: &g, IdentityVerified: true,
			Entries: []ledger.EntryRef{{ID: "E1", Version: 1}}},
	} {
		if _, err := s.AppendEvent(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	evs, _ := s.ListEvents(ctx, "local", store.LedgerFilter{})
	if evs[0].Decision != ledger.DecisionDenied || evs[0].KeyID != "" || evs[1].KeyID != "K1" ||
		evs[2].Decision != ledger.DecisionDelivered || *evs[2].GrantID != "G1" {
		t.Errorf("round trip: %+v", evs)
	}
	if r := verifyStored(t, s, "local"); !r.OK {
		t.Errorf("verify: %+v", r)
	}
	if _, err := s.DB().Exec(`DROP TRIGGER access_events_no_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE access_events SET decision = 'delivered' WHERE seq = 1`); err != nil {
		t.Fatal(err)
	}
	if r := verifyStored(t, s, "local"); r.OK || r.Broken != 1 {
		t.Errorf("tampered decision not detected: %+v", r)
	}
}

// An M1 database upgraded by migration 0002 keeps a valid chain, and new
// records continue it.
func TestUpgradeFromM1KeepsChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	m1, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	schema, _ := migrationFS.ReadFile("migrations/0001_init.sql")
	ts := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	ev := ledger.Event{ID: "EV1", OwnerID: "local", Seq: 1, TS: ts, AgentID: "claude-code", Client: "claude-code",
		SessionID: "s1", Purpose: "m1 read", Entries: []ledger.EntryRef{{ID: "E1", Version: 1}}, PrevHash: ledger.GenesisHash}
	if ev.Hash, err = ledger.ComputeHash(ev); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL) STRICT`,
		string(schema),
		`INSERT INTO schema_migrations VALUES (1, '2026-11-28T09:00:00.000Z')`,
	} {
		if _, err := m1.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m1.Exec(`INSERT INTO access_events (id, owner_id, seq, ts, agent_id, identity_verified, client, session_id,
		workspace_id, purpose, entries, grant_id, prev_hash, hash) VALUES (?, 'local', 1, ?, 'claude-code', 0, 'claude-code', 's1', '',
		'm1 read', '[{"id":"E1","version":1}]', NULL, ?, ?)`, ev.ID, formatTime(ts), ev.PrevHash, ev.Hash); err != nil {
		t.Fatal(err)
	}
	m1.Close()

	s := openAt(t, path)
	if r := verifyStored(t, s, "local"); !r.OK || r.Count != 1 {
		t.Fatalf("M1 chain after upgrade: %+v", r)
	}
	if _, err := s.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "claude-code", Purpose: "m2 read",
		Decision: ledger.DecisionPending, KeyID: "K1"}); err != nil {
		t.Fatal(err)
	}
	if r := verifyStored(t, s, "local"); !r.OK || r.Count != 2 {
		t.Fatalf("mixed chain: %+v", r)
	}
	evs, _ := s.ListEvents(ctx, "local", store.LedgerFilter{})
	if evs[0].Decision != "" || evs[1].Decision != ledger.DecisionPending {
		t.Errorf("decisions = %q %q", evs[0].Decision, evs[1].Decision)
	}
}
