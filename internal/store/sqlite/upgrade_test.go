package sqlite

import (
	"path/filepath"
	"testing"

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
