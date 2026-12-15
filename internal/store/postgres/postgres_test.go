package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/seal"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/postgres/pgtest"
	"github.com/vibed-project/StewarD/internal/store/storetest"
)

// The tests need a Postgres server: `make test-pg` starts one in podman
// and sets STEWARD_TEST_DATABASE_URL. Without it they are skipped, so
// `make check` runs without Postgres.
const urlEnv = pgtest.URLEnv

var ctx = context.Background()

func emptySchema(t *testing.T) string { return pgtest.Schema(t) }

func openAt(t *testing.T, dbURL string, clock *storetest.Clock) *Store {
	t.Helper()
	return openWith(t, dbURL, Options{Now: clock.Now})
}

func openWith(t *testing.T, dbURL string, opts Options) *Store {
	t.Helper()
	s, err := Open(ctx, dbURL, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func open(t *testing.T) *Store { return openAt(t, emptySchema(t), storetest.NewClock()) }

func TestConformance(t *testing.T) { conformance(t, nil) }

// The same suite with encryption at rest: nothing above the driver sees
// a difference.
func TestConformanceEncrypted(t *testing.T) { conformance(t, testKeys(t, 1)) }

func conformance(t *testing.T, keys *seal.Keyring) {
	storetest.Run(t, storetest.Harness{
		Open: func(t *testing.T) store.Store {
			return openWith(t, emptySchema(t), Options{Now: storetest.NewClock().Now, Keys: keys})
		},
		OpenHandles: func(t *testing.T, n int) []store.Store {
			dbURL, clock := emptySchema(t), storetest.NewClock()
			out := make([]store.Store, n)
			for i := range out {
				out[i] = openWith(t, dbURL, Options{Now: clock.Now, Keys: keys})
			}
			return out
		},
	})
}

func TestRebind(t *testing.T) {
	got := rebind(`SELECT a FROM t WHERE b = ? AND c IN (?, ?)`)
	if want := `SELECT a FROM t WHERE b = $1 AND c IN ($2, $3)`; got != want {
		t.Errorf("rebind = %q, want %q", got, want)
	}
}

func ev(agent, purpose string) ledger.Draft {
	return ledger.Draft{OwnerID: "local", AgentID: agent, Client: agent, Purpose: purpose,
		Entries: []ledger.EntryRef{{ID: "E1", Version: 1}}, Decision: ledger.DecisionDelivered}
}

func verifyStored(t *testing.T, s store.Store, owner string) ledger.Result {
	t.Helper()
	evs, err := s.ListEvents(ctx, owner, store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return ledger.Verify(evs, nil)
}

func TestAccessEventsAppendOnly(t *testing.T) {
	s := open(t)
	if _, err := s.AppendEvent(ctx, ev("a", "p")); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`UPDATE access_events SET purpose = 'x'`,
		`DELETE FROM access_events`,
	} {
		if _, err := s.DB().Exec(stmt); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", stmt, err)
		}
	}
}

func TestGrantsAreImmutableInTheDatabase(t *testing.T) {
	s := open(t)
	now := storetest.NewClock().Now()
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

// Someone with database access can drop the triggers; the chain still
// shows the change, as with SQLite.
func TestTamperingInTheDatabaseIsDetected(t *testing.T) {
	tests := []struct {
		name       string
		sql        string
		wantBroken int64
	}{
		{"edit purpose", `UPDATE access_events SET purpose = 'nothing to see' WHERE seq = 3`, 3},
		{"edit timestamp", `UPDATE access_events SET ts = '2020-01-01T00:00:00Z' WHERE seq = 1`, 1},
		{"delete middle row", `DELETE FROM access_events WHERE seq = 2`, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := open(t)
			for i := 0; i < 5; i++ {
				if _, err := s.AppendEvent(ctx, ev("claude-code", fmt.Sprintf("p%d", i))); err != nil {
					t.Fatal(err)
				}
			}
			for _, stmt := range []string{
				`ALTER TABLE access_events DISABLE TRIGGER access_events_no_update`,
				`ALTER TABLE access_events DISABLE TRIGGER access_events_no_delete`,
				tt.sql,
			} {
				if _, err := s.DB().Exec(stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			if r := verifyStored(t, s, "local"); r.OK || r.Broken != tt.wantBroken {
				t.Errorf("verify = %+v, want broken at %d", r, tt.wantBroken)
			}
		})
	}
}

// Replicas starting together apply each migration once, and reopening
// applies nothing again.
func TestConcurrentOpenAndReopen(t *testing.T) {
	dbURL, clock := emptySchema(t), storetest.NewClock()
	var wg sync.WaitGroup
	stores := make([]*Store, 4)
	errs := make([]error, 4)
	for i := range stores {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			stores[i], errs[i] = Open(ctx, dbURL, Options{Now: clock.Now})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		t.Cleanup(func() { stores[i].Close() })
	}
	s := openAt(t, dbURL, clock)
	names, _ := migrationFS.ReadDir("migrations")
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(names) {
		t.Errorf("schema_migrations rows = %d (%v), want %d", n, err, len(names))
	}
	if err := s.Ping(ctx); err != nil {
		t.Errorf("ping: %v", err)
	}
}

// Concurrent transactions for several owners, each also reading the shared
// org owner, keep one valid chain per owner.
func TestOwnersDoNotBlockEachOther(t *testing.T) {
	s := open(t)
	if _, err := s.CreateEntry(ctx, "org", profile.Entry{Scope: profile.OrgScope(), Category: profile.CategoryBoundary,
		Value: profile.Value{Text: "No production deploys on Friday."}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			owner := fmt.Sprintf("user:%d", i%4)
			err := s.InTx(ctx, func(tx store.Tx) error {
				if _, err := tx.ListEntries(ctx, "org", store.ListOptions{}); err != nil {
					return err
				}
				d := ev("a", "p")
				d.OwnerID = owner
				_, err := tx.AppendEvent(ctx, d)
				return err
			})
			if err != nil {
				t.Errorf("tx: %v", err)
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 4; i++ {
		if r := verifyStored(t, s, fmt.Sprintf("user:%d", i)); !r.OK || r.Count != 10 {
			t.Errorf("user:%d verify = %+v", i, r)
		}
	}
}

// A database a newer stewardd migrated further is refused (ADR-0018).
func TestOpenRefusesNewerSchema(t *testing.T) {
	dbURL := emptySchema(t)
	s := openAt(t, dbURL, storetest.NewClock())
	if _, err := s.DB().Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (999, now())`); err != nil {
		t.Fatal(err)
	}
	_, err := Open(ctx, dbURL, Options{})
	if !errors.Is(err, store.ErrNewerSchema) || !strings.Contains(err.Error(), "schema version 999") {
		t.Fatalf("Open = %v, want ErrNewerSchema", err)
	}
}
