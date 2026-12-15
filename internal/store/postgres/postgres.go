// Package postgres implements store.Store on PostgreSQL with pgx, for the
// shared service (ADR-0016). It mirrors the SQLite driver: the same
// tables, the same rules and the conformance suite in store/storetest.
//
// Concurrency: transactions run at READ COMMITTED. Inside a write
// transaction, every operation on an owner's rows first takes a
// transaction-level advisory lock for that owner, so the writes of one
// owner are serialized exactly as SQLite serializes all writes, and a
// ledger append reads the head and inserts its successor under that lock
// (ADR-0004). Reads of the shared org and team owners take no lock, so
// resolves for different users never wait on each other.
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver

	"github.com/vibed-project/StewarD/internal/seal"
	"github.com/vibed-project/StewarD/internal/store"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Options configures Open.
type Options struct {
	// Now returns the current time; defaults to time.Now. Tests inject a clock.
	Now func() time.Time
	// MaxOpenConns caps the pool; 0 means 10.
	MaxOpenConns int
	// Keys turns on encryption at rest (spec/encryption.md). Without them
	// an encrypted database is refused.
	Keys *seal.Keyring
}

// Store is the PostgreSQL implementation of store.Store.
type Store struct {
	db   *sql.DB
	now  func() time.Time
	keys *seal.Keyring // nil: plain text
}

var _ store.Store = (*Store)(nil)

// Open connects to the database at url (a postgres:// URL or key=value
// string), applies pending migrations and checks the encryption keys
// against the database (ErrEncryption).
func Open(ctx context.Context, url string, opts Options) (*Store, error) {
	if url == "" {
		return nil, errors.New("postgres: empty database url")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxOpenConns == 0 {
		opts.MaxOpenConns = 10
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, fmt.Errorf("postgres: open: %w", err)
	}
	db.SetMaxOpenConns(opts.MaxOpenConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s := &Store{db: db, now: opts.Now, keys: opts.Keys}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.initEncryption(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the pool.
func (s *Store) Close() error { return s.db.Close() }

// Scrub does nothing: Postgres keeps deleted rows until VACUUM and in
// backups, which StewarD does not reach (ADR-0017).
func (s *Store) Scrub(context.Context) error { return nil }

// DB exposes the raw handle. Production code must not use it; tests use it
// to tamper with rows and to check the triggers.
func (s *Store) DB() *sql.DB { return s.db }

// Ping checks that the database is reachable (readiness).
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// InTx runs fn in one READ COMMITTED transaction with owner locks.
func (s *Store) InTx(ctx context.Context, fn func(store.Tx) error) error {
	return s.inTx(ctx, func(t *tx) error { return fn(t) })
}

func (s *Store) inTx(ctx context.Context, fn func(*tx) error) error {
	sqlTx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("postgres: begin: %w", err)
	}
	if err := fn(&tx{q: rebinder{sqlTx}, now: s.now, keys: s.keys, write: true, locked: map[string]bool{}}); err != nil {
		_ = sqlTx.Rollback()
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("postgres: commit: %w", err)
	}
	return nil
}

// reader runs reads outside a write transaction; it takes no locks.
func (s *Store) reader() *tx { return &tx{q: rebinder{s.db}, now: s.now, keys: s.keys} }

// Savepoint on the Store is a transaction of its own.
func (s *Store) Savepoint(ctx context.Context, fn func(store.Tx) error) error { return s.InTx(ctx, fn) }

// Savepoint runs fn inside a SQL savepoint of the write transaction. A
// failed statement in fn aborts only the savepoint, so the transaction
// goes on. Locks fn took and data keys it created are gone with it, so
// they are forgotten.
func (t *tx) Savepoint(ctx context.Context, fn func(store.Tx) error) error {
	t.savepoints++
	name := fmt.Sprintf("sp%d", t.savepoints)
	if _, err := t.q.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return fmt.Errorf("postgres: savepoint: %w", err)
	}
	locked, writeKeys, readKeys := maps.Clone(t.locked), maps.Clone(t.writeKeys), maps.Clone(t.readKeys)
	if err := fn(t); err != nil {
		t.locked, t.writeKeys, t.readKeys = locked, writeKeys, readKeys
		if _, rbErr := t.q.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+name); rbErr != nil {
			return errors.Join(err, fmt.Errorf("postgres: rollback to savepoint: %w", rbErr))
		}
		if _, rlErr := t.q.ExecContext(ctx, "RELEASE SAVEPOINT "+name); rlErr != nil {
			return errors.Join(err, fmt.Errorf("postgres: release savepoint: %w", rlErr))
		}
		return err
	}
	if _, err := t.q.ExecContext(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		return fmt.Errorf("postgres: release savepoint: %w", err)
	}
	return nil
}

// migrationLock is the advisory lock key that serializes migrations
// across processes ("steward migrations").
const migrationLock = 0x5374_6577_4d69_6772

// migrate applies migrations/NNNN_*.sql in order, in one transaction under
// an advisory lock, so replicas starting together apply each migration
// once. Postgres DDL is transactional: a failed migration leaves nothing.
func (s *Store) migrate(ctx context.Context) error {
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	return s.inTx(ctx, func(t *tx) error {
		if _, err := t.q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?)`, int64(migrationLock)); err != nil {
			return fmt.Errorf("postgres: migration lock: %w", err)
		}
		if _, err := t.q.ExecContext(ctx,
			`CREATE TABLE IF NOT EXISTS schema_migrations (version integer PRIMARY KEY, applied_at timestamptz NOT NULL)`); err != nil {
			return fmt.Errorf("postgres: create schema_migrations: %w", err)
		}
		var current int
		if err := t.q.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
			return fmt.Errorf("postgres: read schema version: %w", err)
		}
		if latest := latestMigration(names); current > latest {
			return store.NewerSchema(current, latest)
		}
		for _, name := range names {
			v, err := strconv.Atoi(strings.SplitN(path.Base(name), "_", 2)[0])
			if err != nil {
				return fmt.Errorf("postgres: bad migration name %s", name)
			}
			if v <= current {
				continue
			}
			body, err := migrationFS.ReadFile(name)
			if err != nil {
				return err
			}
			// No arguments: sent as one simple query, so a file may hold
			// several statements and dollar-quoted function bodies.
			if _, err := t.q.q.ExecContext(ctx, string(body)); err != nil {
				return fmt.Errorf("postgres: apply %s: %w", name, err)
			}
			if _, err := t.q.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
				v, ts(t.now())); err != nil {
				return fmt.Errorf("postgres: record %s: %w", name, err)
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

// rebinder turns the ? placeholders the queries are written with into
// Postgres' $1, $2, ... The queries contain no literal question marks.
type rebinder struct{ q querier }

func rebind(query string) string {
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (r rebinder) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return r.q.ExecContext(ctx, rebind(query), args...)
}

func (r rebinder) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return r.q.QueryContext(ctx, rebind(query), args...)
}

func (r rebinder) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return r.q.QueryRowContext(ctx, rebind(query), args...)
}

// tx implements store.Tx on a querier.
type tx struct {
	q      rebinder
	now    func() time.Time
	write  bool            // inside InTx: take owner locks
	locked map[string]bool // owners locked in this transaction
	// savepoints taken, for unique names
	savepoints int
	// keys is nil without encryption. Data keys are kept for this
	// transaction only: by owner for writing, by id for reading.
	keys      *seal.Keyring
	writeKeys map[string]*seal.DataKey
	readKeys  map[string]*seal.DataKey
}

// lock takes the owner's advisory lock for the rest of the transaction.
// forWrite is false for reads: reads of the shared org and team owners
// do not lock (see the package comment). Outside a write transaction it
// does nothing.
func (t *tx) lock(ctx context.Context, ownerID string, forWrite bool) error {
	if !t.write || t.locked[ownerID] {
		return nil
	}
	if !forWrite && (ownerID == "org" || strings.HasPrefix(ownerID, "team:")) {
		return nil
	}
	if _, err := t.q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, "steward:"+ownerID); err != nil {
		return fmt.Errorf("postgres: lock owner: %w", err)
	}
	t.locked[ownerID] = true
	return nil
}

// ts is how a time is stored: UTC, millisecond precision, matching the
// ledger's precision (spec/ledger.md) and the SQLite driver.
func ts(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

func optTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ts(*t)
}

func fromNull(n sql.NullTime) *time.Time {
	if !n.Valid {
		return nil
	}
	t := n.Time.UTC()
	return &t
}

const pgUniqueViolation = "23505"

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation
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
