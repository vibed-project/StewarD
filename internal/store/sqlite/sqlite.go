// Package sqlite implements store.Store on an embedded SQLite file
// (modernc.org/sqlite, no CGO). Several processes may open the same file:
// WAL mode lets readers run alongside one writer, and every transaction
// starts with BEGIN IMMEDIATE so writers serialize instead of failing on
// lock upgrades (ADR-0004, ADR-0005).
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/vibed-project/StewarD/internal/store"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Options configures Open.
type Options struct {
	// Now returns the current time; defaults to time.Now. Tests inject a clock.
	Now func() time.Time
	// BusyTimeout is how long a writer waits for the lock; default 5s.
	BusyTimeout time.Duration
}

// Store is the SQLite implementation of store.Store.
type Store struct {
	db  *sql.DB
	now func() time.Time
	// writeMu queues this process's write transactions. SQLite's busy
	// handler is not fair, so without it a stream of resolves on other
	// connections could starve a revocation past the busy timeout. Other
	// processes still wait on the database lock (busy_timeout).
	writeMu sync.Mutex
}

var _ store.Store = (*Store)(nil)

// Open opens (creating if needed) the database file at dbPath and applies
// pending migrations.
func Open(ctx context.Context, dbPath string, opts Options) (*Store, error) {
	if dbPath == "" {
		return nil, errors.New("sqlite: empty database path")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.BusyTimeout == 0 {
		opts.BusyTimeout = 5 * time.Second
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout("+strconv.FormatInt(opts.BusyTimeout.Milliseconds(), 10)+")")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+dbPath+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %s: %w", dbPath, err)
	}
	s := &Store{db: db, now: opts.Now}
	if err := s.migrateWithRetry(ctx, opts.BusyTimeout); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrateWithRetry retries migrate on SQLITE_BUSY until busyTimeout has
// passed. When several processes open a fresh file at once, one of them
// switches it to WAL mode; during that switch SQLite can return
// SQLITE_BUSY without invoking the busy handler (it does so whenever
// waiting could deadlock), so the busy_timeout pragma alone is not enough.
// Once the file is in WAL mode, BEGIN IMMEDIATE waits normally.
func (s *Store) migrateWithRetry(ctx context.Context, busyTimeout time.Duration) error {
	deadline := time.Now().Add(busyTimeout)
	for {
		err := s.migrate(ctx)
		if err == nil || !isBusy(err) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(10+rand.IntN(40)) * time.Millisecond):
		}
	}
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks that the database is usable (readiness).
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// DB exposes the raw handle. Production code must not use it; tests use it
// to tamper with rows and to check the append-only triggers.
func (s *Store) DB() *sql.DB { return s.db }

// InTx runs fn in one BEGIN IMMEDIATE transaction.
func (s *Store) InTx(ctx context.Context, fn func(store.Tx) error) error {
	return s.inTx(ctx, func(t *tx) error { return fn(t) })
}

func (s *Store) inTx(ctx context.Context, fn func(*tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin: %w", err)
	}
	if err := fn(&tx{q: sqlTx, now: s.now}); err != nil {
		_ = sqlTx.Rollback()
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("sqlite: commit: %w", err)
	}
	return nil
}

// reader runs reads outside a write transaction.
func (s *Store) reader() *tx { return &tx{q: s.db, now: s.now} }

// migrate applies migrations/NNNN_*.sql in order. Check and apply run under
// the write lock, so two processes opening a fresh file cannot both apply
// the same migration.
func (s *Store) migrate(ctx context.Context) error {
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	return s.inTx(ctx, func(t *tx) error {
		if _, err := t.q.ExecContext(ctx,
			`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL) STRICT`); err != nil {
			return fmt.Errorf("sqlite: create schema_migrations: %w", err)
		}
		var current int
		if err := t.q.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
			return fmt.Errorf("sqlite: read schema version: %w", err)
		}
		for _, name := range names {
			v, err := strconv.Atoi(strings.SplitN(path.Base(name), "_", 2)[0])
			if err != nil {
				return fmt.Errorf("sqlite: bad migration name %s", name)
			}
			if v <= current {
				continue
			}
			body, err := migrationFS.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := t.q.ExecContext(ctx, string(body)); err != nil {
				return fmt.Errorf("sqlite: apply %s: %w", name, err)
			}
			if _, err := t.q.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
				v, formatTime(t.now())); err != nil {
				return fmt.Errorf("sqlite: record %s: %w", name, err)
			}
		}
		return nil
	})
}

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// tx implements store.Tx on a querier.
type tx struct {
	q   querier
	now func() time.Time
}

// Timestamps are stored as fixed-width UTC text with millisecond precision,
// so they sort lexically and match the ledger's precision (spec/ledger.md).
const tsLayout = "2006-01-02T15:04:05.000Z"

func formatTime(t time.Time) string { return t.UTC().Format(tsLayout) }

func parseTime(s string) (time.Time, error) { return time.Parse(tsLayout, s) }

// sqliteCoder is implemented by modernc.org/sqlite's *Error.
type sqliteCoder interface{ Code() int }

const (
	sqliteConstraintUnique     = 2067 // SQLITE_CONSTRAINT_UNIQUE
	sqliteConstraintPrimaryKey = 1555 // SQLITE_CONSTRAINT_PRIMARYKEY
)

const sqliteBusy = 5 // SQLITE_BUSY; extended codes keep it in the low byte

func isBusy(err error) bool {
	var c sqliteCoder
	return errors.As(err, &c) && c.Code()&0xff == sqliteBusy
}

func isUniqueViolation(err error) bool {
	var c sqliteCoder
	return errors.As(err, &c) && (c.Code() == sqliteConstraintUnique || c.Code() == sqliteConstraintPrimaryKey)
}
