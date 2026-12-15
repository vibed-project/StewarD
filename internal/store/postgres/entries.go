package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/contracts"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

const entryColumns = `id, owner_id, scope, category, key, value, schema, sensitivity, source, version, created_at, updated_at, deleted_at, enc_key`

// versionColumns are entryColumns in entry_versions.
const versionColumns = `entry_id, owner_id, scope, category, key, value, schema, sensitivity, source, version, created_at, updated_at, deleted_at, enc_key`

// ---- Store methods: reads go straight to the pool, writes get their own tx.

func (s *Store) ListEntries(ctx context.Context, ownerID string, opts store.ListOptions) ([]profile.Entry, error) {
	return s.reader().ListEntries(ctx, ownerID, opts)
}

func (s *Store) GetEntry(ctx context.Context, ownerID, id string) (profile.Entry, error) {
	return s.reader().GetEntry(ctx, ownerID, id)
}

func (s *Store) GetEntryVersion(ctx context.Context, ownerID, id string, version int) (profile.Entry, error) {
	return s.reader().GetEntryVersion(ctx, ownerID, id, version)
}

func (s *Store) ListEntryVersions(ctx context.Context, ownerID string) ([]profile.Entry, error) {
	return s.reader().ListEntryVersions(ctx, ownerID)
}

func (s *Store) ForgetEntry(ctx context.Context, ownerID, id string, expectedVersion int) (out profile.Entry, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.ForgetEntry(ctx, ownerID, id, expectedVersion); return err })
	return out, err
}

func (s *Store) CreateEntry(ctx context.Context, ownerID string, e profile.Entry) (out profile.Entry, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.CreateEntry(ctx, ownerID, e); return err })
	return out, err
}

func (s *Store) UpdateEntry(ctx context.Context, ownerID, id string, expectedVersion int, e profile.Entry) (out profile.Entry, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.UpdateEntry(ctx, ownerID, id, expectedVersion, e); return err })
	return out, err
}

func (s *Store) DeleteEntry(ctx context.Context, ownerID, id string, expectedVersion int) (out profile.Entry, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.DeleteEntry(ctx, ownerID, id, expectedVersion); return err })
	return out, err
}

// ---- tx methods

func (t *tx) ListEntries(ctx context.Context, ownerID string, opts store.ListOptions) ([]profile.Entry, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return nil, err
	}
	query := `SELECT ` + entryColumns + ` FROM entries WHERE owner_id = ?`
	if !opts.IncludeDeleted {
		query += ` AND deleted_at IS NULL`
	}
	query += ` ORDER BY id`
	rows, err := t.q.QueryContext(ctx, query, ownerID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list entries: %w", err)
	}
	return t.scanEntries(ctx, rows)
}

func (t *tx) GetEntry(ctx context.Context, ownerID, id string) (profile.Entry, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return profile.Entry{}, err
	}
	row := t.q.QueryRowContext(ctx, `SELECT `+entryColumns+` FROM entries WHERE owner_id = ? AND id = ?`, ownerID, id)
	e, err := t.scanEntry(ctx, row)
	if errors.Is(err, sql.ErrNoRows) {
		return profile.Entry{}, store.ErrNotFound
	}
	return e, err
}

func (t *tx) GetEntryVersion(ctx context.Context, ownerID, id string, version int) (profile.Entry, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return profile.Entry{}, err
	}
	row := t.q.QueryRowContext(ctx,
		`SELECT `+versionColumns+`
		   FROM entry_versions WHERE owner_id = ? AND entry_id = ? AND version = ?`, ownerID, id, version)
	e, err := t.scanEntry(ctx, row)
	if errors.Is(err, sql.ErrNoRows) {
		return profile.Entry{}, store.ErrNotFound
	}
	return e, err
}

func (t *tx) ListEntryVersions(ctx context.Context, ownerID string) ([]profile.Entry, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return nil, err
	}
	rows, err := t.q.QueryContext(ctx,
		`SELECT `+versionColumns+`
		   FROM entry_versions WHERE owner_id = ? ORDER BY entry_id, version`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list entry versions: %w", err)
	}
	return t.scanEntries(ctx, rows)
}

func (t *tx) CreateEntry(ctx context.Context, ownerID string, in profile.Entry) (profile.Entry, error) {
	if ownerID == "" {
		return profile.Entry{}, errors.New("postgres: empty owner id")
	}
	if err := in.ValidateContent(); err != nil {
		return profile.Entry{}, err
	}
	if err := profile.CheckOwner(ownerID, in.Scope, in.Sensitivity); err != nil {
		return profile.Entry{}, err
	}
	if err := t.lock(ctx, ownerID, true); err != nil {
		return profile.Entry{}, err
	}
	now := ts(t.now())
	e := profile.Entry{
		ID:          ulid.Make().String(),
		OwnerID:     ownerID,
		Scope:       in.Scope,
		Category:    in.Category,
		Key:         in.Key,
		Value:       in.Value,
		Schema:      schemaOrNil(in.Schema),
		Sensitivity: in.Sensitivity,
		Source:      in.Source,
		Version:     1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	value, err := json.Marshal(e.Value)
	if err != nil {
		return profile.Entry{}, err
	}
	dk, err := t.writeKey(ctx, ownerID)
	if err != nil {
		return profile.Entry{}, err
	}
	_, err = t.q.ExecContext(ctx,
		`INSERT INTO entries (`+entryColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, NULL, ?)`,
		e.ID, e.OwnerID, e.Scope.String(), string(e.Category), e.Key,
		sealColumn(dk, kindEntry, e.ID, "value", string(value)), sealColumn(dk, kindEntry, e.ID, "schema", schemaArg(e.Schema)),
		string(e.Sensitivity), e.Source, now, now, encKey(dk))
	if isUniqueViolation(err) {
		return profile.Entry{}, store.ErrDuplicateKey
	}
	if err != nil {
		return profile.Entry{}, fmt.Errorf("postgres: insert entry: %w", err)
	}
	return e, t.recordVersion(ctx, e.ID)
}

func (t *tx) UpdateEntry(ctx context.Context, ownerID, id string, expectedVersion int, in profile.Entry) (profile.Entry, error) {
	// The writer states the source: "user" for the user's own edits,
	// agent_proposal:<id> when approving a proposal (ADR-0011).
	if err := t.lock(ctx, ownerID, true); err != nil {
		return profile.Entry{}, err
	}
	if _, err := t.liveAt(ctx, ownerID, id, expectedVersion); err != nil {
		return profile.Entry{}, err
	}
	if err := in.ValidateContent(); err != nil {
		return profile.Entry{}, err
	}
	if err := profile.CheckOwner(ownerID, in.Scope, in.Sensitivity); err != nil {
		return profile.Entry{}, err
	}
	value, err := json.Marshal(in.Value)
	if err != nil {
		return profile.Entry{}, err
	}
	dk, err := t.writeKey(ctx, ownerID)
	if err != nil {
		return profile.Entry{}, err
	}
	now := ts(t.now())
	_, err = t.q.ExecContext(ctx,
		`UPDATE entries SET scope = ?, category = ?, key = ?, value = ?, schema = ?, sensitivity = ?, source = ?,
		        version = version + 1, updated_at = ?, enc_key = ?
		  WHERE owner_id = ? AND id = ? AND version = ?`,
		in.Scope.String(), string(in.Category), in.Key,
		sealColumn(dk, kindEntry, id, "value", string(value)), sealColumn(dk, kindEntry, id, "schema", schemaArg(in.Schema)),
		string(in.Sensitivity), in.Source, now, encKey(dk), ownerID, id, expectedVersion)
	if isUniqueViolation(err) {
		return profile.Entry{}, store.ErrDuplicateKey
	}
	if err != nil {
		return profile.Entry{}, fmt.Errorf("postgres: update entry: %w", err)
	}
	if err := t.recordVersion(ctx, id); err != nil {
		return profile.Entry{}, err
	}
	return t.GetEntry(ctx, ownerID, id)
}

func (t *tx) DeleteEntry(ctx context.Context, ownerID, id string, expectedVersion int) (profile.Entry, error) {
	if err := t.lock(ctx, ownerID, true); err != nil {
		return profile.Entry{}, err
	}
	if _, err := t.liveAt(ctx, ownerID, id, expectedVersion); err != nil {
		return profile.Entry{}, err
	}
	now := ts(t.now())
	if _, err := t.q.ExecContext(ctx,
		`UPDATE entries SET deleted_at = ?, updated_at = ?, version = version + 1
		  WHERE owner_id = ? AND id = ? AND version = ?`,
		now, now, ownerID, id, expectedVersion); err != nil {
		return profile.Entry{}, fmt.Errorf("postgres: delete entry: %w", err)
	}
	if err := t.recordVersion(ctx, id); err != nil {
		return profile.Entry{}, err
	}
	return t.GetEntry(ctx, ownerID, id)
}

func (t *tx) ForgetEntry(ctx context.Context, ownerID, id string, expectedVersion int) (profile.Entry, error) {
	if err := t.lock(ctx, ownerID, true); err != nil {
		return profile.Entry{}, err
	}
	cur, err := t.GetEntry(ctx, ownerID, id)
	if err != nil {
		return profile.Entry{}, err
	}
	if cur.Version != expectedVersion {
		return profile.Entry{}, fmt.Errorf("%w: entry %s is at version %d, expected %d", store.ErrConflict, id, cur.Version, expectedVersion)
	}
	for _, d := range []struct {
		q    string
		args []any
	}{
		{`DELETE FROM proposals WHERE owner_id = ? AND (target_entry_id = ? OR result_entry_id = ?)`, []any{ownerID, id, id}},
		{`DELETE FROM entry_versions WHERE owner_id = ? AND entry_id = ?`, []any{ownerID, id}},
		{`DELETE FROM entries WHERE owner_id = ? AND id = ?`, []any{ownerID, id}},
	} {
		if _, err := t.q.ExecContext(ctx, d.q, d.args...); err != nil {
			return profile.Entry{}, fmt.Errorf("postgres: forget entry: %w", err)
		}
	}
	return cur, nil
}

// liveAt returns the entry if it exists, is not deleted, and is at
// expectedVersion. Callers hold the owner lock, so the state cannot change
// between this check and their write.
func (t *tx) liveAt(ctx context.Context, ownerID, id string, expectedVersion int) (profile.Entry, error) {
	cur, err := t.GetEntry(ctx, ownerID, id)
	if err != nil {
		return profile.Entry{}, err
	}
	if cur.Deleted() {
		return profile.Entry{}, store.ErrNotFound
	}
	if cur.Version != expectedVersion {
		return profile.Entry{}, fmt.Errorf("%w: entry %s is at version %d, expected %d", store.ErrConflict, id, cur.Version, expectedVersion)
	}
	return cur, nil
}

// recordVersion copies the entry's current row into entry_versions, with
// encrypted content as it is: both tables seal it for the same place.
func (t *tx) recordVersion(ctx context.Context, id string) error {
	_, err := t.q.ExecContext(ctx,
		`INSERT INTO entry_versions (entry_id, version, owner_id, scope, category, key, value, schema, sensitivity, source, created_at, updated_at, deleted_at, enc_key)
		 SELECT id, version, owner_id, scope, category, key, value, schema, sensitivity, source, created_at, updated_at, deleted_at, enc_key
		   FROM entries WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("postgres: record entry version: %w", err)
	}
	return nil
}

type scanner interface{ Scan(dest ...any) error }

// entryRow is an entry as stored: its content may be encrypted.
type entryRow struct {
	e                  profile.Entry
	scope              string
	value, schema, enc sql.NullString
}

func scanEntryRow(r scanner) (entryRow, error) {
	var (
		row       entryRow
		e         = &row.e
		cat, sens string
		deleted   sql.NullTime
	)
	if err := r.Scan(&e.ID, &e.OwnerID, &row.scope, &cat, &e.Key, &row.value, &row.schema, &sens, &e.Source,
		&e.Version, &e.CreatedAt, &e.UpdatedAt, &deleted, &row.enc); err != nil {
		return entryRow{}, err
	}
	e.Category, e.Sensitivity = profile.Category(cat), profile.Sensitivity(sens)
	e.CreatedAt, e.UpdatedAt, e.DeletedAt = e.CreatedAt.UTC(), e.UpdatedAt.UTC(), fromNull(deleted)
	return row, nil
}

// openEntry decrypts and decodes a stored entry.
func (t *tx) openEntry(ctx context.Context, row entryRow) (profile.Entry, error) {
	e := row.e
	if err := t.open(ctx, e.OwnerID, kindEntry, e.ID, row.enc, sealed{"value", &row.value}, sealed{"schema", &row.schema}); err != nil {
		return profile.Entry{}, err
	}
	var err error
	if e.Scope, err = profile.ParseScope(row.scope); err != nil {
		return profile.Entry{}, fmt.Errorf("postgres: entry %s: %w", e.ID, err)
	}
	if err := json.Unmarshal([]byte(row.value.String), &e.Value); err != nil {
		return profile.Entry{}, fmt.Errorf("postgres: entry %s value: %w", e.ID, err)
	}
	if row.schema.Valid {
		e.Schema = json.RawMessage(row.schema.String)
	}
	return e, nil
}

func (t *tx) scanEntry(ctx context.Context, r scanner) (profile.Entry, error) {
	row, err := scanEntryRow(r)
	if err != nil {
		return profile.Entry{}, err
	}
	return t.openEntry(ctx, row)
}

// scanEntries reads and closes rows, then opens them.
func (t *tx) scanEntries(ctx context.Context, rows *sql.Rows) ([]profile.Entry, error) {
	stored, err := collect(rows, scanEntryRow)
	if err != nil {
		return nil, err
	}
	out := make([]profile.Entry, len(stored))
	for i, row := range stored {
		if out[i], err = t.openEntry(ctx, row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// collect scans every row and closes rows, so that the transaction is
// free for the next query.
func collect[T any](rows *sql.Rows, scan func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// schemaArg stores a null schema as SQL NULL and a typed one as compact JSON.
func schemaArg(raw json.RawMessage) any {
	if contracts.IsNull(raw) {
		return nil
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(raw) // validated before; keep as is
	}
	return b.String()
}

func schemaOrNil(raw json.RawMessage) json.RawMessage {
	if v := schemaArg(raw); v != nil {
		return json.RawMessage(v.(string))
	}
	return nil
}
