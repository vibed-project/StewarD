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

// Migration 0008 rebuilds proposals to add decided_by and the undone
// status; earlier proposals keep every field, have no decided_by (the
// user decided them, spec/proposals.md), and foreign keys still hold.
func TestUpgradeRebuildsProposals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	old, err := Open(ctx, path, Options{migrateTo: 7})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO client_keys (id, owner_id, agent_id, key_hash, fingerprint, status, origin, client, created_at)
		 VALUES ('k1', 'local', 'claude-code', '` + hex('a', 64) + `', '` + hex('a', 16) + `', 'approved', 'stdio', 'claude-code', '2026-12-13T09:00:00.000Z')`,
		`INSERT INTO proposals (id, owner_id, agent_id, key_id, kind, draft, reason, status, created_at)
		 VALUES ('p1', 'local', 'claude-code', 'k1', 'create', '{"scope":"user","category":"style","value":{"text":"t"},"sensitivity":"normal"}', 'r', 'pending', '2026-12-13T10:00:00.000Z')`,
		`INSERT INTO proposals (id, owner_id, agent_id, key_id, kind, target_entry_id, target_version, reason, status, created_at, decided_at)
		 VALUES ('p2', 'local', 'claude-code', 'k1', 'delete', 'E1', 2, 'gone', 'rejected', '2026-12-13T10:00:01.000Z', '2026-12-13T11:00:00.000Z')`,
	} {
		if _, err := old.DB().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	p1, err := s.GetProposal(ctx, "local", "p1")
	if err != nil || p1.Status != store.ProposalPending || p1.Draft == nil || p1.Draft.Value.Text != "t" || p1.DecidedBy != "" {
		t.Fatalf("p1 after upgrade = %+v, %v", p1, err)
	}
	p2, err := s.GetProposal(ctx, "local", "p2")
	if err != nil || p2.Status != store.ProposalRejected || p2.TargetEntryID != "E1" || p2.TargetVersion != 2 ||
		p2.DecidedAt == nil || p2.DecidedBy != "" {
		t.Fatalf("p2 after upgrade = %+v, %v", p2, err)
	}
	if n, _ := s.CountPending(ctx, "local", "claude-code"); n != 1 {
		t.Errorf("pending = %d", n)
	}
	rows, err := s.DB().QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Error("foreign key violations after the upgrade")
	}
	// The rebuilt table still enforces the shape rules, and knows undone.
	if _, err := s.DB().ExecContext(ctx, `UPDATE proposals SET draft = NULL WHERE id = 'p1'`); err == nil {
		t.Error("create without a draft accepted")
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE proposals SET status = 'undone', decided_by = 'rule:R1' WHERE id = 'p1'`); err != nil {
		t.Errorf("undone: %v", err)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE proposals SET decided_by = 'rule:' WHERE id = 'p1'`); err == nil {
		t.Error("decided_by without a rule id accepted")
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

// Migration 0010 carries each user's one team over into user_teams
// (ADR-0023); users without a team get none.
func TestUpgradeFillsUserTeams(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	old, err := Open(ctx, path, Options{migrateTo: 9})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []struct{ owner, team string }{{"user:a", "platform"}, {"user:b", ""}} {
		var team any
		if u.team != "" {
			team = u.team
		}
		if _, err := old.DB().ExecContext(ctx, `INSERT INTO users (owner_id, issuer, subject, name, team_id, roles, disabled, created_at, last_login_at)
			VALUES (?, 'https://idp', ?, 'x', ?, '[]', 0, '2026-12-13T09:00:00.000Z', '2026-12-13T09:00:00.000Z')`, u.owner, u.owner, team); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	a, _ := s.GetUser(ctx, "user:a")
	b, _ := s.GetUser(ctx, "user:b")
	if fmt.Sprint(a.TeamIDs) != "[platform]" || b.TeamIDs == nil || len(b.TeamIDs) != 0 {
		t.Errorf("after upgrade: a %v, b %v", a.TeamIDs, b.TeamIDs)
	}
}

// Migration 0011 lets each owner bind the same hiveD agent (ADR-0015,
// amended): a binding made before survives, and a second owner can then
// bind the agent, but not the same owner twice.
func TestUpgradeBindingsPerOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	old, err := Open(ctx, path, Options{migrateTo: 10})
	if err != nil {
		t.Fatal(err)
	}
	agent := store.HivedAgent{Hive: "acme", Colony: "research", Agent: "profile-lane"}
	bind := func(s *Store, owner string, c byte) (store.ClientKey, error) {
		a := agent
		return s.CreateKey(ctx, owner, store.ClientKey{AgentID: "mind-profile", KeyHash: hex(c, 64), Fingerprint: hex(c, 16),
			Status: store.KeyApproved, Origin: store.KeyOriginHived, Client: "hived", Hived: &a})
	}
	a, err := bind(old, "user:a", 'a')
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bind(old, "user:b", 'b'); !errors.Is(err, store.ErrDuplicateKey) {
		t.Fatalf("before 0011, a second owner: %v", err)
	}
	old.Close()
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	if _, err := bind(s, "user:b", 'c'); err != nil {
		t.Errorf("after 0011, a second owner: %v", err)
	}
	if _, err := bind(s, "user:a", 'd'); !errors.Is(err, store.ErrDuplicateKey) {
		t.Errorf("after 0011, the same owner twice: %v", err)
	}
	if ks, err := s.ListBindings(ctx, agent); err != nil || len(ks) != 2 || ks[1].ID != a.ID {
		t.Errorf("bindings = %+v, %v", ks, err)
	}
}
