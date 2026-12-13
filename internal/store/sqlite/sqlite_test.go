package sqlite

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// clock is a deterministic, advancing time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Second)
	return c.t
}

func openAt(t *testing.T, path string) *Store {
	t.Helper()
	c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	s, err := Open(context.Background(), path, Options{Now: c.Now})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func open(t *testing.T) *Store { return openAt(t, filepath.Join(t.TempDir(), "steward.db")) }

func content(s profile.Scope, c profile.Category, key, text string) profile.Entry {
	return profile.Entry{Scope: s, Category: c, Key: key, Value: profile.Value{Text: text},
		Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}
}

var ctx = context.Background()

func TestAccessEventsAppendOnly(t *testing.T) {
	s := open(t)
	db := s.DB()
	_, err := db.Exec(`INSERT INTO access_events (id, owner_id, seq, ts, agent_id, identity_verified, client, session_id, workspace_id, purpose, entries, grant_id, prev_hash, hash)
		VALUES ('e1', 'local', 1, '2026-11-29T09:00:00.000Z', 'a', 0, 'c', '', '', 'p', '[]', NULL, 'x', 'y')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	for _, stmt := range []string{
		`UPDATE access_events SET purpose = 'changed' WHERE id = 'e1'`,
		`DELETE FROM access_events WHERE id = 'e1'`,
	} {
		if _, err := db.Exec(stmt); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: error = %v, want append-only", stmt, err)
		}
	}
	_, err = db.Exec(`INSERT INTO access_events (id, owner_id, seq, ts, agent_id, identity_verified, client, session_id, workspace_id, purpose, entries, grant_id, prev_hash, hash)
		VALUES ('e2', 'local', 1, '2026-11-29T09:00:00.000Z', 'a', 0, 'c', '', '', 'p', '[]', NULL, 'x', 'y')`)
	if err == nil {
		t.Error("duplicate (owner_id, seq) accepted")
	}
}

func TestReopenKeepsDataAndSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	s1, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := s1.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "", "x"))
	s1.Close()
	s2 := openAt(t, path)
	if _, err := s2.GetEntry(ctx, "local", e.ID); err != nil {
		t.Fatalf("after reopen: %v", err)
	}
	var n int
	s2.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n)
	if want := len(mustGlob(t, "migrations/*.sql")); n != want {
		t.Errorf("schema_migrations rows = %d, want %d (each migration once)", n, want)
	}
	var mode string
	s2.DB().QueryRow(`PRAGMA journal_mode`).Scan(&mode)
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
}

// Several processes share one file in local mode (ADR-0005). Two Store
// handles stand in for two processes.
func TestConcurrentOpenOfFreshFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(ctx, path, Options{})
			if err == nil {
				s.Close()
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Open: %v", err)
		}
	}
}

func TestConcurrentWritersAcrossHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	a, b := openAt(t, path), openAt(t, path)
	handles := []*Store{a, b}

	var ok, dup atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(s *Store) {
			defer wg.Done()
			_, err := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "x"))
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, store.ErrDuplicateKey):
				dup.Add(1)
			default:
				t.Errorf("create: %v", err)
			}
		}(handles[i%2])
	}
	wg.Wait()
	if ok.Load() != 1 || dup.Load() != 19 {
		t.Fatalf("creates: %d ok, %d duplicate; want 1 and 19", ok.Load(), dup.Load())
	}

	list, _ := a.ListEntries(ctx, "local", store.ListOptions{})
	id := list[0].ID
	ok.Store(0)
	var conflict atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(s *Store) {
			defer wg.Done()
			_, err := s.UpdateEntry(ctx, "local", id, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "y"))
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, store.ErrConflict):
				conflict.Add(1)
			default:
				t.Errorf("update: %v", err)
			}
		}(handles[i%2])
	}
	wg.Wait()
	if ok.Load() != 1 || conflict.Load() != 19 {
		t.Fatalf("updates: %d ok, %d conflict; want 1 and 19", ok.Load(), conflict.Load())
	}
}

func mustGlob(t *testing.T, pattern string) []string {
	t.Helper()
	names, err := fs.Glob(migrationFS, pattern)
	if err != nil || len(names) == 0 {
		t.Fatalf("glob %s: %v %v", pattern, names, err)
	}
	return names
}

func TestImportedLedgersReadOnly(t *testing.T) {
	s := open(t)
	if err := s.AddImportedLedger(ctx, "local", store.ImportedLedger{SourceOwnerID: "user:old", ImportedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE imported_ledgers SET events = '[]'`, `DELETE FROM imported_ledgers`} {
		if _, err := s.DB().Exec(q); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("%s: %v", q, err)
		}
	}
}
