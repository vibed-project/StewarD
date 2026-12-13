package erase

import (
	"context"
	"errors"
	"strings"

	"github.com/vibed-project/StewarD/internal/store"
)

// Account says whose account to erase and who asks.
type Account struct {
	OwnerID string
	// By is the owner id of the user who asks: OwnerID itself, or an org
	// admin offboarding a disabled user.
	By string
}

var (
	// ErrUnsupported: the store cannot erase accounts (SQLite; local mode
	// erases by deleting the database).
	ErrUnsupported = errors.New("erase: accounts can be erased only in shared mode")
	// ErrNotDisabled: an admin may erase only a disabled user.
	ErrNotDisabled = errors.New("erase: disable the user before erasing their account")
	// ErrNotUser: only user owners have accounts; org and team spaces do not.
	ErrNotUser = errors.New("erase: only a user's account can be erased")
)

// EraseAccount removes every row of a.OwnerID in one transaction and
// records the erasure. A user erasing themself loses the users row too,
// so signing in again starts an empty account; a user erased by an admin
// must be disabled and stays so, with an empty name, so they cannot sign
// in again (spec/export.md).
func EraseAccount(ctx context.Context, st store.Store, a Account) error {
	if !strings.HasPrefix(a.OwnerID, "user:") {
		return ErrNotUser
	}
	self := a.By == a.OwnerID
	return st.InTx(ctx, func(tx store.Tx) error {
		er, ok := tx.(store.AccountEraser)
		if !ok {
			return ErrUnsupported
		}
		u, err := tx.GetUser(ctx, a.OwnerID)
		if err != nil {
			return err
		}
		if !self && !u.Disabled {
			return ErrNotDisabled
		}
		return er.EraseOwner(ctx, a.OwnerID, a.By, !self)
	})
}
