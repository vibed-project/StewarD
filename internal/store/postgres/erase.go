package postgres

import (
	"context"
	"fmt"

	"github.com/vibed-project/StewarD/internal/store"
)

var _ store.AccountEraser = (*tx)(nil)

// EraseOwner implements store.AccountEraser. The ledger, grants, imported
// ledgers and rules are deleted by steward_erase_owner, the only path
// their triggers let through (migrations 0007 to 0009).
func (t *tx) EraseOwner(ctx context.Context, ownerID, erasedBy string, keepUser bool) error {
	if err := t.lock(ctx, ownerID, true); err != nil {
		return err
	}
	if _, err := t.GetUser(ctx, ownerID); err != nil {
		return err
	}
	if _, err := t.q.ExecContext(ctx, `SELECT steward_erase_owner(?)`, ownerID); err != nil {
		return fmt.Errorf("postgres: erase ledger and grants: %w", err)
	}
	// Children before the keys they reference; owner_keys seals the rows
	// before it.
	for _, table := range []string{"proposals", "access_requests", "client_keys", "entry_versions", "entries", "owner_keys", "sessions"} {
		if _, err := t.q.ExecContext(ctx, `DELETE FROM `+table+` WHERE owner_id = ?`, ownerID); err != nil {
			return fmt.Errorf("postgres: erase %s: %w", table, err)
		}
	}
	delete(t.writeKeys, ownerID)
	userSQL := `DELETE FROM users WHERE owner_id = ?`
	if keepUser {
		userSQL = `UPDATE users SET name = '', disabled = true WHERE owner_id = ?`
	}
	if _, err := t.q.ExecContext(ctx, userSQL, ownerID); err != nil {
		return fmt.Errorf("postgres: erase user: %w", err)
	}
	if _, err := t.q.ExecContext(ctx, `INSERT INTO erasures (owner_id, erased_at, erased_by) VALUES (?, ?, ?)`,
		ownerID, ts(t.now()), erasedBy); err != nil {
		return fmt.Errorf("postgres: record erasure: %w", err)
	}
	return nil
}

// Erasures returns how many erasures of ownerID are recorded.
func (s *Store) Erasures(ctx context.Context, ownerID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, rebind(`SELECT COUNT(*) FROM erasures WHERE owner_id = ?`), ownerID).Scan(&n)
	return n, err
}
