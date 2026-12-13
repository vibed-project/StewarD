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
	// migrateTo stops migrations after this version (0: all). Upgrade
	// tests use it to build an older database.
	migrateTo int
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
	// migrateTo: see Options.
	migrateTo int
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
	// Deletes overwrite the freed content (forget, ADR-0017).
	q.Add("_pragma", "secure_delete(1)")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+dbPath+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %s: %w", dbPath, err)
	}
	s := &Store{db: db, now: opts.Now, migrateTo: opts.migrateTo}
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

// Scrub truncates the write-ahead log after a checkpoint, so deleted
// content (already overwritten in the database file by secure_delete)
// leaves no copy in it. A reader that holds a snapshot keeps the log;
// the next checkpoint truncates it.
func (s *Store) Scrub(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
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

// Savepoint on the Store is a transaction of its own.
func (s *Store) Savepoint(ctx context.Context, fn func(store.Tx) error) error { return s.InTx(ctx, fn) }

// Savepoint runs fn inside a SQL savepoint of the write transaction.
func (t *tx) Savepoint(ctx context.Context, fn func(store.Tx) error) error {
	t.savepoints++
	name := fmt.Sprintf("sp%d", t.savepoints)
	if _, err := t.q.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return fmt.Errorf("sqlite: savepoint: %w", err)
	}
	if err := fn(t); err != nil {
		if _, rbErr := t.q.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+name); rbErr != nil {
			return errors.Join(err, fmt.Errorf("sqlite: rollback to savepoint: %w", rbErr))
		}
		if _, rlErr := t.q.ExecContext(ctx, "RELEASE SAVEPOINT "+name); rlErr != nil {
			return errors.Join(err, fmt.Errorf("sqlite: release savepoint: %w", rlErr))
		}
		return err
	}
	if _, err := t.q.ExecContext(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		return fmt.Errorf("sqlite: release savepoint: %w", err)
	}
	return nil
}

// migrate applies migrations/NNNN_*.sql in order. Check and apply run under
// the write lock, so two processes opening a fresh file cannot both apply
// the same migration.
//
// Foreign keys are off on the migrating connection, so a migration may
// rebuild a table that others reference (SQLite cannot alter a CHECK
// constraint); PRAGMA foreign_key_check must find nothing before the
// commit. This is SQLite's documented procedure for such changes.
func (s *Store) migrate(ctx context.Context) error {
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
	}
	// The connection goes back to the pool: foreign keys on again.
	defer conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA foreign_keys = ON`)
	sqlTx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: migrate: begin: %w", err)
	}
	if err := s.applyMigrations(ctx, &tx{q: sqlTx, now: s.now}, names); err != nil {
		_ = sqlTx.Rollback()
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("sqlite: migrate: commit: %w", err)
	}
	return nil
}

func (s *Store) applyMigrations(ctx context.Context, t *tx, names []string) error {
	if _, err := t.q.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL) STRICT`); err != nil {
		return fmt.Errorf("sqlite: create schema_migrations: %w", err)
	}
	var current int
	if err := t.q.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
		return fmt.Errorf("sqlite: read schema version: %w", err)
	}
	if latest := latestMigration(names); current > latest {
		return store.NewerSchema(current, latest)
	}
	for _, name := range names {
		v, err := strconv.Atoi(strings.SplitN(path.Base(name), "_", 2)[0])
		if err != nil {
			return fmt.Errorf("sqlite: bad migration name %s", name)
		}
		if v <= current || s.migrateTo > 0 && v > s.migrateTo {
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
	rows, err := t.q.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("sqlite: foreign key check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("sqlite: a migration broke a foreign key")
	}
	return rows.Err()
}

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// tx implements store.Tx on a querier.
type tx struct {
	q          querier
	now        func() time.Time
	savepoints int // savepoints taken, for unique names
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

// latestMigration is the highest version among the migration files.
func latestMigration(names []string) int {
	latest := 0
	for _, name := range names {
		if v, err := strconv.Atoi(strings.SplitN(path.Base(name), "_", 2)[0]); err == nil && v > latest {
			latest = v
		}
	}
	return latest
}
