// Package store defines the repository interfaces StewarD's services use.
// Drivers live in subpackages (sqlite now, postgres in M4); nothing above
// this package imports a driver (ADR-0001).
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
)

var (
	// ErrNotFound: the entry does not exist for this owner, or is deleted
	// and the operation needs a live entry.
	ErrNotFound = errors.New("not found")
	// ErrConflict: the expected version does not match the stored version.
	ErrConflict = errors.New("version conflict")
	// ErrDuplicateKey: a live entry with the same owner, scope, category
	// and key already exists (spec/merge-rules.md).
	ErrDuplicateKey = errors.New("duplicate merge key at this scope")
	// ErrNewerSchema: a newer StewarD migrated the database further than
	// this one knows. Migrations only go forward, so it refuses to open
	// it (ADR-0018).
	ErrNewerSchema = errors.New("the database was upgraded by a newer stewardd")
)

// NewerSchema returns ErrNewerSchema for a database at schema version
// current when the binary knows up to latest.
func NewerSchema(current, latest int) error {
	return fmt.Errorf("%w (schema version %d, this stewardd knows up to %d): run the newer stewardd, or restore the backup taken before the upgrade",
		ErrNewerSchema, current, latest)
}

// ListOptions filters ListEntries.
type ListOptions struct {
	IncludeDeleted bool
}

// EntryReader reads profile entries.
type EntryReader interface {
	// ListEntries returns the owner's entries ordered by id.
	ListEntries(ctx context.Context, ownerID string, opts ListOptions) ([]profile.Entry, error)
	// GetEntry returns the current state of an entry, including a
	// soft-deleted one (DeletedAt set).
	GetEntry(ctx context.Context, ownerID, id string) (profile.Entry, error)
	// GetEntryVersion returns the entry as it was at the given version.
	GetEntryVersion(ctx context.Context, ownerID, id string, version int) (profile.Entry, error)
	// ListEntryVersions returns every stored version of every entry of the
	// owner, deleted entries included, ordered by id, then version
	// (spec/export.md).
	ListEntryVersions(ctx context.Context, ownerID string) ([]profile.Entry, error)
}

// EntryWriter changes profile entries. Every change increments the version
// and records the new version in the entry's history.
type EntryWriter interface {
	// CreateEntry validates the content fields of e (scope, category, key,
	// value, schema, sensitivity, source) and stores it as version 1. The
	// store assigns id, owner, version and timestamps.
	CreateEntry(ctx context.Context, ownerID string, e profile.Entry) (profile.Entry, error)
	// UpdateEntry replaces the content fields of a live entry if its
	// current version is expectedVersion. Source is set from e: "user"
	// for the user's own edits, agent_proposal:<id> when a proposal is
	// approved (ADR-0011).
	UpdateEntry(ctx context.Context, ownerID, id string, expectedVersion int, e profile.Entry) (profile.Entry, error)
	// DeleteEntry soft-deletes a live entry if its current version is
	// expectedVersion. The deletion is a new version.
	DeleteEntry(ctx context.Context, ownerID, id string, expectedVersion int) (profile.Entry, error)
	// ForgetEntry removes an entry of the owner, live or deleted, with
	// every stored version and every proposal that targets it or created
	// it, if its current version is expectedVersion (spec/export.md,
	// Forget). It returns the entry's last state. The ledger is not
	// touched.
	ForgetEntry(ctx context.Context, ownerID, id string, expectedVersion int) (profile.Entry, error)
	// ImportEntryVersions stores versions under ownerID with their ids,
	// versions and timestamps unchanged (spec/export.md, Import). They
	// come grouped by id, versions ascending from 1, validated by the
	// caller; each id's last version becomes the entry's current state.
	// An id that exists under any owner gives ErrConflict.
	ImportEntryVersions(ctx context.Context, ownerID string, versions []profile.Entry) error
}

// ImportedLedger is a chain brought in by an import, kept read-only
// beside the owner's own chain (ADR-0017).
type ImportedLedger struct {
	SourceOwnerID string // the owner its events were written for
	ImportedAt    time.Time
	Events        []ledger.Event
}

// LedgerFilter narrows ListEvents. Zero fields do not filter.
type LedgerFilter struct {
	AgentID string
	EntryID string    // events that delivered this entry (any version)
	From    time.Time // inclusive
	To      time.Time // exclusive
}

// LedgerReader reads the access ledger.
type LedgerReader interface {
	// ListEvents returns the owner's events in ascending seq order.
	ListEvents(ctx context.Context, ownerID string, f LedgerFilter) ([]ledger.Event, error)
	// HeadEvent returns the owner's last event, or nil for an empty chain.
	HeadEvent(ctx context.Context, ownerID string) (*ledger.Event, error)
	// ListImportedLedgers returns the chains the owner imported, oldest
	// first.
	ListImportedLedgers(ctx context.Context, ownerID string) ([]ImportedLedger, error)
}

// LedgerWriter appends to the access ledger. There is no update or delete.
type LedgerWriter interface {
	// AppendEvent links d to the owner's chain (ledger.Next) and stores it.
	// Callers that also read entries must do both in one InTx so the event
	// describes exactly what was read (ADR-0004).
	AppendEvent(ctx context.Context, d ledger.Draft) (ledger.Event, error)
	// AddImportedLedger stores l after the owner's earlier imported
	// chains. Its events are kept as given; the caller verifies them.
	AddImportedLedger(ctx context.Context, ownerID string, l ImportedLedger) error
}

// Tx is the set of operations available inside a transaction.
type Tx interface {
	EntryReader
	EntryWriter
	LedgerReader
	LedgerWriter
	AccessReader
	AccessWriter
	ProposalReader
	ProposalWriter
	RuleReader
	RuleWriter
	UserReader
	UserWriter
	// Savepoint runs fn so that a failure undoes only what fn wrote:
	// inside a transaction it is a SQL savepoint, and the transaction
	// stays usable after fn fails; on a Store it is a transaction of its
	// own. It returns fn's error. Used where a failed write must fall
	// back instead of failing the caller (spec/proposals.md, Applying a
	// rule).
	Savepoint(ctx context.Context, fn func(Tx) error) error
}

// Store is a StewarD repository. Its own methods each run in their own
// transaction; InTx groups several operations atomically.
type Store interface {
	Tx
	// InTx runs fn in one write transaction. fn's error rolls it back.
	// fn must use the Tx it is given, never the Store: drivers may queue
	// write transactions, so a Store write inside fn can deadlock.
	InTx(ctx context.Context, fn func(Tx) error) error
	// Scrub makes the space that deletes freed unrecoverable where the
	// driver can: SQLite overwrites freed pages (secure_delete) and
	// truncates the write-ahead log; Postgres does nothing (dead rows
	// last until VACUUM). Best effort while other connections read.
	Scrub(ctx context.Context) error
	Close() error
}
