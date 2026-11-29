package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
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

func TestCreateGetList(t *testing.T) {
	s := open(t)
	e, err := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "Be brief."))
	if err != nil {
		t.Fatal(err)
	}
	if e.ID == "" || e.OwnerID != "local" || e.Version != 1 || e.CreatedAt.IsZero() || !e.CreatedAt.Equal(e.UpdatedAt) {
		t.Fatalf("created = %+v", e)
	}
	got, err := s.GetEntry(ctx, "local", e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != e.ID || got.Scope != e.Scope || !reflect.DeepEqual(got.Value, e.Value) || !got.CreatedAt.Equal(e.CreatedAt) || got.Schema != nil {
		t.Errorf("get = %+v, want %+v", got, e)
	}
	list, err := s.ListEntries(ctx, "local", store.ListOptions{})
	if err != nil || len(list) != 1 || list[0].ID != e.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestCreateValidates(t *testing.T) {
	s := open(t)
	_, err := s.CreateEntry(ctx, "local", content(profile.UserScope(), "mood", "", "x"))
	if !errors.Is(err, profile.ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
	if _, err := s.CreateEntry(ctx, "", content(profile.UserScope(), profile.CategoryStyle, "", "x")); err == nil {
		t.Fatal("empty owner accepted")
	}
}

func TestMergeKeyUniqueness(t *testing.T) {
	tests := []struct {
		name    string
		first   profile.Entry
		second  profile.Entry
		wantDup bool
	}{
		{"same scope, category and key", content(profile.UserScope(), profile.CategoryStyle, "tone", "a"), content(profile.UserScope(), profile.CategoryStyle, "tone", "b"), true},
		{"same key boundary at same scope", content(profile.UserScope(), profile.CategoryBoundary, "git", "a"), content(profile.UserScope(), profile.CategoryBoundary, "git", "b"), true},
		{"different scope", content(profile.UserScope(), profile.CategoryStyle, "tone", "a"), content(profile.AgentScope("x"), profile.CategoryStyle, "tone", "b"), false},
		{"different agent", content(profile.AgentScope("x"), profile.CategoryStyle, "tone", "a"), content(profile.AgentScope("y"), profile.CategoryStyle, "tone", "b"), false},
		{"different category", content(profile.UserScope(), profile.CategoryStyle, "k", "a"), content(profile.UserScope(), profile.CategoryBoundary, "k", "b"), false},
		{"unkeyed never collide", content(profile.UserScope(), profile.CategoryStyle, "", "a"), content(profile.UserScope(), profile.CategoryStyle, "", "a"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := open(t)
			if _, err := s.CreateEntry(ctx, "local", tt.first); err != nil {
				t.Fatal(err)
			}
			_, err := s.CreateEntry(ctx, "local", tt.second)
			if tt.wantDup != errors.Is(err, store.ErrDuplicateKey) || (!tt.wantDup && err != nil) {
				t.Fatalf("second create error = %v, wantDup %v", err, tt.wantDup)
			}
		})
	}
}

func TestDuplicateKeyAllowedAfterDeleteAndAcrossOwners(t *testing.T) {
	s := open(t)
	c := content(profile.UserScope(), profile.CategoryStyle, "tone", "a")
	e, err := s.CreateEntry(ctx, "local", c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEntry(ctx, "other", c); err != nil {
		t.Fatalf("other owner: %v", err)
	}
	if _, err := s.DeleteEntry(ctx, "local", e.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEntry(ctx, "local", c); err != nil {
		t.Fatalf("recreate after delete: %v", err)
	}
}

func TestUpdate(t *testing.T) {
	s := open(t)
	e, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "v1"))

	in := content(profile.AgentScope("codex"), profile.CategoryStyle, "tone", "v2")
	in.Source = "agent_proposal:codex" // the writer states the source (ADR-0011)
	up, err := s.UpdateEntry(ctx, "local", e.ID, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	if up.Version != 2 || up.Value.Text != "v2" || up.Scope != profile.AgentScope("codex") || up.Source != "agent_proposal:codex" {
		t.Errorf("updated = %+v", up)
	}
	if !up.UpdatedAt.After(up.CreatedAt) || !up.CreatedAt.Equal(e.CreatedAt) {
		t.Errorf("timestamps: created %v updated %v (orig created %v)", up.CreatedAt, up.UpdatedAt, e.CreatedAt)
	}

	if _, err := s.UpdateEntry(ctx, "local", e.ID, 1, in); !errors.Is(err, store.ErrConflict) {
		t.Errorf("stale version: error = %v, want ErrConflict", err)
	}
	if _, err := s.UpdateEntry(ctx, "local", "nope", 1, in); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing: error = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateEntry(ctx, "other", e.ID, 2, in); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: error = %v, want ErrNotFound", err)
	}
	bad := in
	bad.Value.Text = ""
	if _, err := s.UpdateEntry(ctx, "local", e.ID, 2, bad); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("invalid: error = %v, want ErrInvalid", err)
	}
}

func TestUpdateIntoDuplicateKey(t *testing.T) {
	s := open(t)
	s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "a"))
	b, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "length", "b"))
	_, err := s.UpdateEntry(ctx, "local", b.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "b"))
	if !errors.Is(err, store.ErrDuplicateKey) {
		t.Fatalf("error = %v, want ErrDuplicateKey", err)
	}
	if got, _ := s.GetEntry(ctx, "local", b.ID); got.Version != 1 || got.Key != "length" {
		t.Errorf("failed update changed the entry: %+v", got)
	}
}

func TestDelete(t *testing.T) {
	s := open(t)
	e, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryBoundary, "git", "Never push to main."))
	if _, err := s.DeleteEntry(ctx, "local", e.ID, 2); !errors.Is(err, store.ErrConflict) {
		t.Errorf("stale delete: error = %v, want ErrConflict", err)
	}
	d, err := s.DeleteEntry(ctx, "local", e.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Deleted() || d.Version != 2 {
		t.Errorf("deleted = %+v", d)
	}
	if list, _ := s.ListEntries(ctx, "local", store.ListOptions{}); len(list) != 0 {
		t.Errorf("deleted entry listed: %+v", list)
	}
	if list, _ := s.ListEntries(ctx, "local", store.ListOptions{IncludeDeleted: true}); len(list) != 1 || !list[0].Deleted() {
		t.Errorf("IncludeDeleted list = %+v", list)
	}
	if _, err := s.DeleteEntry(ctx, "local", e.ID, 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("double delete: error = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateEntry(ctx, "local", e.ID, 2, content(profile.UserScope(), profile.CategoryBoundary, "git", "x")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update deleted: error = %v, want ErrNotFound", err)
	}
}

func TestVersionHistory(t *testing.T) {
	s := open(t)
	e, _ := s.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "tone", "one"))
	s.UpdateEntry(ctx, "local", e.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "two"))
	s.DeleteEntry(ctx, "local", e.ID, 2)

	for v, want := range map[int]string{1: "one", 2: "two", 3: "two"} {
		got, err := s.GetEntryVersion(ctx, "local", e.ID, v)
		if err != nil {
			t.Fatalf("version %d: %v", v, err)
		}
		if got.Version != v || got.Value.Text != want || got.Deleted() != (v == 3) {
			t.Errorf("version %d = %+v", v, got)
		}
	}
	if _, err := s.GetEntryVersion(ctx, "local", e.ID, 4); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("version 4: error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetEntryVersion(ctx, "other", e.ID, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: error = %v, want ErrNotFound", err)
	}
}

func TestInTxRollsBack(t *testing.T) {
	s := open(t)
	boom := errors.New("boom")
	err := s.InTx(ctx, func(tx store.Tx) error {
		if _, err := tx.CreateEntry(ctx, "local", content(profile.UserScope(), profile.CategoryStyle, "", "x")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx error = %v", err)
	}
	if list, _ := s.ListEntries(ctx, "local", store.ListOptions{IncludeDeleted: true}); len(list) != 0 {
		t.Errorf("rolled-back entry visible: %+v", list)
	}
}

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

func TestTypedEntryRoundTrip(t *testing.T) {
	s := open(t)
	e := content(profile.UserScope(), profile.CategoryBoundary, "git", "Never push to main.")
	e.Schema = json.RawMessage(`{ "template": "forbidden_actions" }`)
	e.Value.Data = json.RawMessage(`{"actions":["git.push:main"]}`)
	c, err := s.CreateEntry(ctx, "local", e)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetEntry(ctx, "local", c.ID)
	if string(got.Schema) != `{"template":"forbidden_actions"}` || string(got.Value.Data) != `{"actions":["git.push:main"]}` {
		t.Fatalf("stored schema %s data %s", got.Schema, got.Value.Data)
	}
	// An update back to free text clears schema and data; history keeps both.
	upd := content(profile.UserScope(), profile.CategoryBoundary, "git", "Never push to main (free text).")
	if _, err := s.UpdateEntry(ctx, "local", c.ID, 1, upd); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.GetEntry(ctx, "local", c.ID)
	v1, _ := s.GetEntryVersion(ctx, "local", c.ID, 1)
	if cur.Schema != nil || cur.Value.Data != nil || string(v1.Schema) != `{"template":"forbidden_actions"}` || v1.Value.Data == nil {
		t.Errorf("current %+v, v1 %+v", cur, v1)
	}
	bad := e
	bad.Value.Data = json.RawMessage(`{"actions":[]}`)
	if _, err := s.CreateEntry(ctx, "local", bad); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("invalid typed data: %v", err)
	}
}

func TestUpdateSetsSourceFromWriter(t *testing.T) {
	s := open(t)
	e := content(profile.UserScope(), profile.CategoryStyle, "tone", "v1")
	e.Source = "agent_proposal:codex"
	c, _ := s.CreateEntry(ctx, "local", e)
	// The user's own edit makes the entry the user's again.
	up, err := s.UpdateEntry(ctx, "local", c.ID, 1, content(profile.UserScope(), profile.CategoryStyle, "tone", "v2"))
	if err != nil || up.Source != profile.SourceUser {
		t.Fatalf("user edit: %+v %v", up, err)
	}
	if v1, _ := s.GetEntryVersion(ctx, "local", c.ID, 1); v1.Source != "agent_proposal:codex" {
		t.Errorf("history lost provenance: %s", v1.Source)
	}
	noSource := content(profile.UserScope(), profile.CategoryStyle, "tone", "v3")
	noSource.Source = ""
	if _, err := s.UpdateEntry(ctx, "local", c.ID, 2, noSource); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("update without source: %v", err)
	}
}
