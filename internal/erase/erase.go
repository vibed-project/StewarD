// Package erase removes a user's data for good (ADR-0017,
// spec/export.md): one entry with every version (forget), or a whole
// account in shared mode (erase).
package erase

import (
	"context"
	"errors"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// Forget says which entry to forget and how to record it.
type Forget struct {
	OwnerID string
	EntryID string
	// Version is the entry's current version, as the caller saw it.
	Version int
	// Record appends a forget event to the owner's ledger. Set it for a
	// user's own entries; org and team spaces have no ledger.
	Record bool
	// Client is ledger.ClientREST or ledger.ClientCLI when Record is set.
	Client string
}

// ErrScrub wraps a failure to scrub after the entry was forgotten: the
// entry is gone, but freed bytes may survive until the next checkpoint.
var ErrScrub = errors.New("erase: forgotten, but the write-ahead log was not truncated")

// ForgetEntry removes the entry, every version and the proposals that
// carry its content, appends the forget event in the same transaction,
// then scrubs. It returns the entry's last state.
func ForgetEntry(ctx context.Context, st store.Store, f Forget) (profile.Entry, error) {
	var last profile.Entry
	err := st.InTx(ctx, func(tx store.Tx) error {
		var err error
		if last, err = tx.ForgetEntry(ctx, f.OwnerID, f.EntryID, f.Version); err != nil {
			return err
		}
		if !f.Record {
			return nil
		}
		_, err = tx.AppendEvent(ctx, ledger.Draft{OwnerID: f.OwnerID, AgentID: ledger.OwnerAgent, Client: f.Client,
			Purpose: string(ledger.KindForget), Kind: ledger.KindForget,
			Entries: []ledger.EntryRef{{ID: last.ID, Version: last.Version}}})
		return err
	})
	if err != nil {
		return profile.Entry{}, err
	}
	if err := st.Scrub(ctx); err != nil {
		return last, errors.Join(ErrScrub, err)
	}
	return last, nil
}
