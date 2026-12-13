package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/vibed-project/StewarD/internal/erase"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

// cmdForget removes one entry with every version for good (ADR-0017).
// It needs a terminal, like approving a key: an agent's shell tool must
// not be able to destroy the user's data.
func cmdForget(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs, dbPath := newFlags("forget", stderr)
	var id string
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		id, args = args[0], args[1:]
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	if id == "" {
		return usageError{"usage: stewardd forget ENTRY_ID [--db PATH]"}
	}
	if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("database %s: %w", *dbPath, err)
	}
	st, err := sqlite.Open(ctx, *dbPath, sqlite.Options{})
	if err != nil {
		return err
	}
	defer st.Close()
	cur, err := st.GetEntry(ctx, ownerID, id)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no entry %q", id)
	}
	if err != nil {
		return err
	}
	if !stdinIsTerminal() {
		return errNoTerminal
	}
	state := "live"
	if cur.Deleted() {
		state = "deleted"
	}
	fmt.Fprintf(stdout, "Entry %s (%s, %s, %s, %d version(s)): %q\n", cur.ID, cur.Category, cur.Scope, state, cur.Version, cur.Value.Text)
	fmt.Fprintln(stdout, "Forgetting removes it and every earlier version for good, with the suggestions that carry its text.")
	fmt.Fprintln(stdout, "Ledger records that delivered it stay, without content. This cannot be undone.")
	ans, err := confirm(stdout, "Type forget to confirm: ")
	if err != nil {
		return err
	}
	if ans != "forget" {
		return errors.New("not confirmed; nothing was forgotten")
	}
	last, err := erase.ForgetEntry(ctx, st, erase.Forget{OwnerID: ownerID, EntryID: id, Version: cur.Version, Record: true, Client: ledger.ClientCLI})
	if err != nil && !errors.Is(err, erase.ErrScrub) {
		return err
	}
	fmt.Fprintf(stdout, "Forgot entry %s (%d version(s)). The ledger records it.\n", last.ID, last.Version)
	if err != nil {
		fmt.Fprintf(stderr, "stewardd: %v; it is truncated at the next checkpoint, once no other process reads the database.\n", err)
	}
	return nil
}
