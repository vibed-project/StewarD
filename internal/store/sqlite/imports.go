package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

func (s *Store) ImportEntryVersions(ctx context.Context, ownerID string, versions []profile.Entry) error {
	return s.inTx(ctx, func(t *tx) error { return t.ImportEntryVersions(ctx, ownerID, versions) })
}

func (s *Store) ListImportedLedgers(ctx context.Context, ownerID string) ([]store.ImportedLedger, error) {
	return s.reader().ListImportedLedgers(ctx, ownerID)
}

func (s *Store) AddImportedLedger(ctx context.Context, ownerID string, l store.ImportedLedger) error {
	return s.inTx(ctx, func(t *tx) error { return t.AddImportedLedger(ctx, ownerID, l) })
}

// ImportEntryVersions writes every version to entry_versions as given,
// and each id's last version to entries.
func (t *tx) ImportEntryVersions(ctx context.Context, ownerID string, versions []profile.Entry) error {
	if ownerID == "" {
		return errors.New("sqlite: empty owner id")
	}
	for i, e := range versions {
		if e.Version == 1 {
			var n int
			if err := t.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM entries WHERE id = ?`, e.ID).Scan(&n); err != nil {
				return fmt.Errorf("sqlite: import: %w", err)
			}
			if n > 0 {
				return fmt.Errorf("%w: entry %s already exists", store.ErrConflict, e.ID)
			}
		}
		if err := t.insertImported(ctx, "entry_versions", "entry_id, version", ownerID, e); err != nil {
			return err
		}
		if i == len(versions)-1 || versions[i+1].ID != e.ID {
			if err := t.insertImported(ctx, "entries", "id, version", ownerID, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *tx) insertImported(ctx context.Context, table, idColumns, ownerID string, e profile.Entry) error {
	value, err := json.Marshal(e.Value)
	if err != nil {
		return err
	}
	var deleted any
	if e.DeletedAt != nil {
		deleted = formatTime(*e.DeletedAt)
	}
	_, err = t.q.ExecContext(ctx, `INSERT INTO `+table+` (`+idColumns+`, owner_id, scope, category, key, value, schema, sensitivity, source, created_at, updated_at, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.Version, ownerID, e.Scope.String(), string(e.Category), e.Key, string(value), schemaArg(e.Schema),
		string(e.Sensitivity), e.Source, formatTime(e.CreatedAt), formatTime(e.UpdatedAt), deleted)
	if isUniqueViolation(err) {
		if table == "entries" {
			return store.ErrDuplicateKey
		}
		return fmt.Errorf("%w: entry %s version %d twice", store.ErrConflict, e.ID, e.Version)
	}
	if err != nil {
		return fmt.Errorf("sqlite: import into %s: %w", table, err)
	}
	return nil
}

func (t *tx) ListImportedLedgers(ctx context.Context, ownerID string) ([]store.ImportedLedger, error) {
	rows, err := t.q.QueryContext(ctx, `SELECT source_owner_id, imported_at, events FROM imported_ledgers WHERE owner_id = ? ORDER BY position`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list imported ledgers: %w", err)
	}
	defer rows.Close()
	out := []store.ImportedLedger{}
	for rows.Next() {
		var (
			l      store.ImportedLedger
			at     importedTime
			events string
		)
		if err := rows.Scan(&l.SourceOwnerID, &at, &events); err != nil {
			return nil, err
		}
		if l.ImportedAt, err = at.time(); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(events), &l.Events); err != nil {
			return nil, fmt.Errorf("sqlite: imported ledger of %s: %w", l.SourceOwnerID, err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (t *tx) AddImportedLedger(ctx context.Context, ownerID string, l store.ImportedLedger) error {
	if l.Events == nil {
		l.Events = []ledger.Event{}
	}
	events, err := json.Marshal(l.Events)
	if err != nil {
		return err
	}
	var pos sql.NullInt64
	if err := t.q.QueryRowContext(ctx, `SELECT MAX(position) FROM imported_ledgers WHERE owner_id = ?`, ownerID).Scan(&pos); err != nil {
		return fmt.Errorf("sqlite: imported ledger position: %w", err)
	}
	if _, err := t.q.ExecContext(ctx, `INSERT INTO imported_ledgers (id, owner_id, position, source_owner_id, imported_at, events) VALUES (?, ?, ?, ?, ?, ?)`,
		ulid.Make().String(), ownerID, pos.Int64+1, l.SourceOwnerID, formatTime(l.ImportedAt), string(events)); err != nil {
		return fmt.Errorf("sqlite: add imported ledger: %w", err)
	}
	return nil
}

type importedTime string

func (s importedTime) time() (time.Time, error) { return parseTime(string(s)) }
