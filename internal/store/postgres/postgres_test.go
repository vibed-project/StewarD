package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/storetest"
)

// The tests need a Postgres server: `make test-pg` starts one in podman
// and sets STEWARD_TEST_DATABASE_URL. Without it they are skipped, so
// `make check` runs without Postgres.
const urlEnv = "STEWARD_TEST_DATABASE_URL"

var ctx = context.Background()

// emptySchema creates a schema of its own for one test, dropped at the
// end, and returns a URL whose connections use it.
func emptySchema(t *testing.T) string {
	t.Helper()
	base := os.Getenv(urlEnv)
	if base == "" {
		t.Skip(urlEnv + " is not set; run make test-pg")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	name := "st_" + strings.ToLower(ulid.Make().String())
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+name); err != nil {
		admin.Close()
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		admin.ExecContext(context.Background(), `DROP SCHEMA `+name+` CASCADE`)
		admin.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("%s must be a postgres:// URL: %v", urlEnv, err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return u.String()
}

func openAt(t *testing.T, dbURL string, clock *storetest.Clock) *Store {
	t.Helper()
	s, err := Open(ctx, dbURL, Options{Now: clock.Now})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func open(t *testing.T) *Store { return openAt(t, emptySchema(t), storetest.NewClock()) }

func TestConformance(t *testing.T) {
	storetest.Run(t, storetest.Harness{
		Open: func(t *testing.T) store.Store { return open(t) },
		OpenHandles: func(t *testing.T, n int) []store.Store {
			dbURL, clock := emptySchema(t), storetest.NewClock()
			out := make([]store.Store, n)
			for i := range out {
				out[i] = openAt(t, dbURL, clock)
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
