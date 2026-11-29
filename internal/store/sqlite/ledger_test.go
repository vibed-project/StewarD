package sqlite

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestAppendAndVerifyRoundTrip(t *testing.T) {
	s := open(t)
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

func TestAppendRejectsInvalidDraft(t *testing.T) {
	s := open(t)
	if _, err := s.AppendEvent(ctx, ev("claude-code", "")); err == nil {
		t.Fatal("blank purpose accepted")
	}
	if h, _ := s.HeadEvent(ctx, "local"); h != nil {
		t.Error("invalid draft was stored")
	}
}

func TestChainsArePerOwner(t *testing.T) {
	s := open(t)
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

func TestAppendRollsBackWithTx(t *testing.T) {
	s := open(t)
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

// Several stdio processes append to one file (ADR-0005); the chain must
// stay linear.
func TestConcurrentAppendersKeepOneChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	handles := []*Store{openAt(t, path), openAt(t, path), openAt(t, path)}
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

func TestListEventsFilters(t *testing.T) {
	c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	s, err := Open(ctx, filepath.Join(t.TempDir(), "steward.db"), Options{Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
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
