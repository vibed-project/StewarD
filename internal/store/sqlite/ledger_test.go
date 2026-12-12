package sqlite

import (
	"fmt"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

func ev(agent, purpose string, refs ...ledger.EntryRef) ledger.Draft {
	return ledger.Draft{OwnerID: "local", AgentID: agent, Client: agent, Purpose: purpose, Entries: refs, Decision: ledger.DecisionDelivered}
}

func verifyStored(t *testing.T, s *Store, owner string) ledger.Result {
	t.Helper()
	evs, err := s.ListEvents(ctx, owner, store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return ledger.Verify(evs, nil)
}

// An attacker with write access to the file can drop the triggers; the
// chain still shows the change.
func TestTamperingInTheDatabaseIsDetected(t *testing.T) {
	tests := []struct {
		name       string
		sql        string
		wantBroken int64
		wantReason string
	}{
		{"edit purpose", `UPDATE access_events SET purpose = 'nothing to see' WHERE seq = 3`, 3, "event modified"},
		{"edit delivered entries", `UPDATE access_events SET entries = '[]' WHERE seq = 2`, 2, "event modified"},
		{"edit agent", `UPDATE access_events SET agent_id = 'someone' WHERE seq = 4`, 4, "event modified"},
		{"edit timestamp", `UPDATE access_events SET ts = '2020-01-01T00:00:00.000Z' WHERE seq = 1`, 1, "event modified"},
		{"delete middle row", `DELETE FROM access_events WHERE seq = 2`, 3, "expected 2"},
		{"swap seq of two rows", `UPDATE access_events SET seq = 100 WHERE seq = 2; UPDATE access_events SET seq = 2 WHERE seq = 3; UPDATE access_events SET seq = 3 WHERE seq = 100`, 2, "prev_hash"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := open(t)
			for i := 0; i < 5; i++ {
				s.AppendEvent(ctx, ev("claude-code", fmt.Sprintf("p%d", i), ledger.EntryRef{ID: "E1", Version: 1}))
			}
			db := s.DB()
			for _, stmt := range []string{`DROP TRIGGER access_events_no_update`, `DROP TRIGGER access_events_no_delete`, tt.sql} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			r := verifyStored(t, s, "local")
			if r.OK || r.Broken != tt.wantBroken || !strings.Contains(r.Reason, tt.wantReason) {
				t.Errorf("verify = %+v, want broken at %d (%q)", r, tt.wantBroken, tt.wantReason)
			}
		})
	}
}
