package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

func hexOf(c byte, n int) string { return strings.Repeat(string(c), n) }

func newKey(agent string, c byte, status store.KeyStatus) store.ClientKey {
	return store.ClientKey{AgentID: agent, KeyHash: hexOf(c, 64), Fingerprint: hexOf(c, 16),
		Status: status, Origin: store.KeyOriginStdio, Client: "claude-code"}
}

func TestClientKeyLifecycle(t *testing.T) {
	s := open(t)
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

func TestCreateKeyRules(t *testing.T) {
	s := open(t)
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

func TestGrantsReplaceRevokeAndImmutability(t *testing.T) {
	s := open(t)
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

func TestAccessRequests(t *testing.T) {
	s := open(t)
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
