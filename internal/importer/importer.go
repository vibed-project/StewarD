// Package importer brings a steward-export/1 document into an empty
// profile (ADR-0017, spec/export.md, Import).
package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

var (
	// ErrInvalid: the file is not an export this version imports, a chain
	// does not verify, or an entry version is not valid.
	ErrInvalid = errors.New("import: invalid export")
	// ErrNotEmpty: the target already has entries or imported chains.
	ErrNotEmpty = errors.New("import: the profile is not empty")
)

// Options says where the file goes.
type Options struct {
	OwnerID string // the target: "local" or a user's owner
	Client  string // ledger.ClientREST or ledger.ClientCLI
	Now     time.Time
}

// Skipped is an entry version left out of the import.
type Skipped struct {
	ID      string        `json:"id"`
	Version int           `json:"version"`
	Scope   profile.Scope `json:"scope"`
}

// Result is what an import did.
type Result struct {
	From       string             `json:"from"` // the export's owner
	Entries    int                `json:"entries"`
	Versions   int                `json:"versions"`
	Skipped    []Skipped          `json:"skipped"`
	Ledgers    int                `json:"ledgers"` // chains kept as imported ledgers
	ImportHead *ledger.ImportHead `json:"import_head,omitempty"`
	Event      ledger.Event       `json:"event"`
}

var validID = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`)

// Import checks the whole file, then writes it in one transaction: the
// entry versions (org and team scopes skipped unless the target is
// local), the file's chains as imported ledgers, and an import record.
// Keys, grants, requests and proposals are not imported.
func Import(ctx context.Context, st store.Store, raw []byte, o Options) (Result, error) {
	rep, err := export.Verify(bytes.NewReader(raw), nil)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if !rep.OK {
		for _, c := range rep.Chains {
			if !c.OK {
				return Result{}, fmt.Errorf("%w: the ledger of %s does not verify at record %d: %s", ErrInvalid, c.OwnerID, c.Broken, c.Reason)
			}
		}
		return Result{}, fmt.Errorf("%w: a chain does not verify", ErrInvalid)
	}
	var doc export.Document
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if doc.Space != export.SpaceUser {
		return Result{}, fmt.Errorf("%w: a %s export goes into the %s space, not a personal profile", ErrInvalid, doc.Space, doc.Space)
	}
	res := Result{From: doc.OwnerID, Skipped: []Skipped{}}
	keep, err := check(doc.EntryVersions, o.OwnerID, &res)
	if err != nil {
		return Result{}, err
	}
	chains := append(append([]export.Chain{}, doc.ImportedLedgers...), *doc.Ledger)
	if h := doc.Ledger.Head; h != nil {
		res.ImportHead = &ledger.ImportHead{OwnerID: doc.Ledger.OwnerID, Seq: h.Seq, Hash: h.Hash}
	}
	err = st.InTx(ctx, func(tx store.Tx) error {
		es, err := tx.ListEntries(ctx, o.OwnerID, store.ListOptions{IncludeDeleted: true})
		if err != nil {
			return err
		}
		ls, err := tx.ListImportedLedgers(ctx, o.OwnerID)
		if err != nil {
			return err
		}
		if len(es) > 0 || len(ls) > 0 {
			return ErrNotEmpty
		}
		if err := tx.ImportEntryVersions(ctx, o.OwnerID, keep); err != nil {
			return err
		}
		for _, c := range chains {
			if err := tx.AddImportedLedger(ctx, o.OwnerID, store.ImportedLedger{SourceOwnerID: c.OwnerID,
				ImportedAt: o.Now, Events: c.Events}); err != nil {
				return err
			}
		}
		res.Ledgers = len(chains)
		res.Event, err = tx.AppendEvent(ctx, ledger.Draft{OwnerID: o.OwnerID, AgentID: ledger.OwnerAgent, Client: o.Client,
			Purpose: string(ledger.KindImport), Kind: ledger.KindImport, ImportHead: res.ImportHead})
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

// check validates every version as entry create would, and returns those
// the target keeps, grouped by id with versions ascending from 1.
func check(versions []profile.Entry, owner string, res *Result) ([]profile.Entry, error) {
	bad := func(e profile.Entry, format string, a ...any) error {
		return fmt.Errorf("%w: entry %s version %d: %s", ErrInvalid, e.ID, e.Version, fmt.Sprintf(format, a...))
	}
	keep := make([]profile.Entry, 0, len(versions))
	ids := map[string]bool{}
	for i, e := range versions {
		first := i == 0 || versions[i-1].ID != e.ID
		switch {
		case !validID.MatchString(e.ID):
			return nil, bad(e, "invalid id")
		case first && ids[e.ID]:
			return nil, bad(e, "versions of one entry must be together")
		case first && e.Version != 1:
			return nil, bad(e, "the first version must be 1")
		case !first && e.Version != versions[i-1].Version+1:
			return nil, bad(e, "versions must follow each other")
		case !first && e.Scope != versions[i-1].Scope:
			return nil, bad(e, "an entry keeps its scope")
		case !first && versions[i-1].Deleted():
			return nil, bad(e, "a deleted entry has no later version")
		case e.CreatedAt.IsZero() || e.UpdatedAt.Before(e.CreatedAt):
			return nil, bad(e, "invalid timestamps")
		}
		ids[e.ID] = true
		if err := e.ValidateContent(); err != nil {
			return nil, bad(e, "%v", err)
		}
		if (e.Scope.Kind == profile.ScopeOrg || e.Scope.Kind == profile.ScopeTeam) && owner != profile.OwnerLocal {
			res.Skipped = append(res.Skipped, Skipped{ID: e.ID, Version: e.Version, Scope: e.Scope})
			continue
		}
		if err := profile.CheckOwner(owner, e.Scope, e.Sensitivity); err != nil {
			return nil, bad(e, "%v", err)
		}
		if first {
			res.Entries++
		}
		res.Versions++
		keep = append(keep, e)
	}
	return keep, nil
}
