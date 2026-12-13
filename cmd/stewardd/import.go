package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/importer"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

// cmdImport brings an export into the local profile, which must be
// empty (ADR-0017). It creates the database if there is none yet, so a
// new machine can start from an export.
func cmdImport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs, dbPath := newFlags("import", stderr)
	var file string
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		file, args = args[0], args[1:]
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	if file == "" {
		return usageError{"usage: stewardd import FILE [--db PATH]"}
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(f, export.MaxBytes+1))
	f.Close()
	if err != nil {
		return err
	}
	if len(raw) > export.MaxBytes {
		return fmt.Errorf("%s is larger than %d MiB", file, export.MaxBytes>>20)
	}
	st, err := openStore(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	res, err := importer.Import(ctx, st, raw, importer.Options{OwnerID: ownerID, Client: ledger.ClientCLI, Now: time.Now()})
	switch {
	case errors.Is(err, importer.ErrNotEmpty):
		return fmt.Errorf("%s already has entries or an earlier import; import needs an empty profile", *dbPath)
	case errors.Is(err, store.ErrConflict):
		return fmt.Errorf("%w (is this export already imported here?)", err)
	case err != nil:
		return err
	}
	fmt.Fprintf(stdout, "Imported %s (%s) from %s.\n", count(res.Entries, "entry", "entries"),
		count(res.Versions, "version", "versions"), res.From)
	if n := len(res.Skipped); n > 0 {
		fmt.Fprintf(stdout, "Skipped %s of org and team entries.\n", count(n, "version", "versions"))
	}
	fmt.Fprintf(stdout, "Kept %s read-only as imported.\n", count(res.Ledgers, "ledger", "ledgers"))
	if h := res.ImportHead; h != nil {
		fmt.Fprintf(stdout, "Import record #%d links to %s record #%d (%s…).\n", res.Event.Seq, h.OwnerID, h.Seq, h.Hash[:12])
	}
	fmt.Fprintln(stdout, "Keys, grants, requests and suggestions are not imported: connect and approve your agents again.")
	return nil
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
