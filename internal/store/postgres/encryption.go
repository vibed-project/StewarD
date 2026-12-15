package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/seal"
)

// Encryption at rest (ADR-0020, spec/encryption.md). Rows carry the id of
// the data key that seals their content in enc_key; NULL is plain text.

// ErrEncryption marks errors about the database's encryption and the
// configured keys. They never quote a key, content or the database URL.
var ErrEncryption = errors.New("encryption at rest")

// encryptionOwner always has a data key when encryption is on.
const encryptionOwner = "org"

// Kinds of sealed records (spec/encryption.md#what-is-encrypted).
const (
	kindEntry    = "entry"
	kindProposal = "proposal"
	kindRequest  = "access_request"
)

// initEncryption compares the configured keys with the database before it
// is used, and turns encryption on if keys are given for the first time.
func (s *Store) initEncryption(ctx context.Context) error {
	return s.inTx(ctx, func(t *tx) error {
		if s.keys == nil {
			on, err := t.encrypted(ctx)
			if err == nil && on {
				err = fmt.Errorf("%w: this database is encrypted; configure its master key", ErrEncryption)
			}
			return err
		}
		if err := t.lock(ctx, encryptionOwner, true); err != nil {
			return err
		}
		if err := t.checkMasterKeys(ctx); err != nil {
			return err
		}
		_, err := t.writeKey(ctx, encryptionOwner) // unwraps it, or turns encryption on
		return err
	})
}

// encrypted reports whether encryption is on for the database.
func (t *tx) encrypted(ctx context.Context) (on bool, err error) {
	err = t.q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM owner_keys WHERE owner_id = ?)`, encryptionOwner).Scan(&on)
	if err != nil {
		return false, fmt.Errorf("postgres: read encryption state: %w", err)
	}
	return on, nil
}

// checkMasterKeys fails if a data key is wrapped by a master key that is
// not configured.
func (t *tx) checkMasterKeys(ctx context.Context) error {
	rows, err := t.q.QueryContext(ctx, `SELECT DISTINCT master_id FROM owner_keys ORDER BY master_id`)
	if err != nil {
		return fmt.Errorf("postgres: read master key ids: %w", err)
	}
	defer rows.Close()
	var missing []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if !t.keys.Has(id) {
			missing = append(missing, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: this database needs master keys that are not configured: %s", ErrEncryption, strings.Join(missing, ", "))
	}
	return nil
}

// writeKey returns the data key for writing ownerID's content, created if
// there is none, or nil when encryption is off. The caller holds the
// owner's lock. Without configured keys it fails if encryption was turned
// on since this process started; looking after taking the lock, once per
// owner, means a plain write cannot slip in behind the pass that encrypts
// the owner's rows.
func (t *tx) writeKey(ctx context.Context, ownerID string) (*seal.DataKey, error) {
	if k, ok := t.writeKeys[ownerID]; ok {
		return k, nil
	}
	var k *seal.DataKey
	if t.keys == nil {
		on, err := t.encrypted(ctx)
		if err != nil {
			return nil, err
		}
		if on {
			return nil, fmt.Errorf("%w: refusing to write plain text: the database is encrypted and no master key is configured", ErrEncryption)
		}
	} else {
		w := seal.Wrapped{OwnerID: ownerID}
		err := t.q.QueryRowContext(ctx, `SELECT id, master_id, wrapped FROM owner_keys WHERE owner_id = ?`, ownerID).Scan(&w.ID, &w.MasterID, &w.Key)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			k, w = t.keys.NewDataKey(ownerID, ulid.Make().String())
			if _, err := t.q.ExecContext(ctx, `INSERT INTO owner_keys (id, owner_id, master_id, wrapped, created_at) VALUES (?, ?, ?, ?, now())`,
				w.ID, w.OwnerID, w.MasterID, w.Key); err != nil {
				return nil, fmt.Errorf("postgres: store data key: %w", err)
			}
		case err != nil:
			return nil, fmt.Errorf("postgres: read data key: %w", err)
		default:
			if k, err = t.keys.Unwrap(w); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrEncryption, err)
			}
		}
	}
	if t.writeKeys == nil {
		t.writeKeys = map[string]*seal.DataKey{}
	}
	t.writeKeys[ownerID] = k
	return k, nil
}

// readKey returns ownerID's data key named by a row's enc_key.
func (t *tx) readKey(ctx context.Context, ownerID, id string) (*seal.DataKey, error) {
	if k, ok := t.readKeys[id]; ok {
		return k, nil
	}
	if t.keys == nil {
		return nil, fmt.Errorf("%w: the content is encrypted and no master key is configured", ErrEncryption)
	}
	w := seal.Wrapped{ID: id, OwnerID: ownerID}
	err := t.q.QueryRowContext(ctx, `SELECT master_id, wrapped FROM owner_keys WHERE id = ? AND owner_id = ?`, id, ownerID).Scan(&w.MasterID, &w.Key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: data key %s does not belong to the row's owner", ErrEncryption, id)
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: read data key: %w", err)
	}
	k, err := t.keys.Unwrap(w)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEncryption, err)
	}
	if t.readKeys == nil {
		t.readKeys = map[string]*seal.DataKey{}
	}
	t.readKeys[id] = k
	return k, nil
}

// sealColumn returns what to store for a column: text as it is without a
// key, and NULL as NULL.
func sealColumn(k *seal.DataKey, kind, id, column string, text any) any {
	s, ok := text.(string)
	if k == nil || !ok {
		return text
	}
	return k.Seal(seal.Place{Kind: kind, ID: id, Column: column}, s)
}

// encKey is the enc_key column for rows sealed with k.
func encKey(k *seal.DataKey) any {
	if k == nil {
		return nil
	}
	return k.ID()
}

// sealed is one column of a scanned row that may be encrypted.
type sealed struct {
	column string
	text   *sql.NullString
}

// open decrypts the columns of one row in place. Rows are opened after
// the query that read them is closed, since a transaction runs one query
// at a time. A row that cannot be decrypted is an error, never skipped.
func (t *tx) open(ctx context.Context, ownerID, kind, id string, enc sql.NullString, columns ...sealed) error {
	if !enc.Valid {
		return nil
	}
	k, err := t.readKey(ctx, ownerID, enc.String)
	if err != nil {
		return fmt.Errorf("postgres: %s %s: %w", kind, id, err)
	}
	for _, c := range columns {
		if !c.text.Valid {
			continue
		}
		if c.text.String, err = k.Open(seal.Place{Kind: kind, ID: id, Column: c.column}, c.text.String); err != nil {
			return fmt.Errorf("postgres: %w: %w", ErrEncryption, err)
		}
	}
	return nil
}
