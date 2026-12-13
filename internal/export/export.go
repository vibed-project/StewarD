// Package export writes and verifies StewarD export documents
// (spec/export.md, ADR-0017). It does no I/O besides the store it is
// given and the reader it verifies.
package export

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/gowebpki/jcs"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// Format names the document format; a reader refuses any other.
const Format = "steward-export/1"

// Spaces: what an export holds.
const (
	SpaceUser = "user"
	SpaceOrg  = "org"
	SpaceTeam = "team"
)

// MaxBytes caps a document read by Verify.
const MaxBytes = 256 << 20

// Document is one export. The user-space fields are nil, and left out,
// for org and team exports.
type Document struct {
	Format          string          `json:"format"`
	ExportedAt      string          `json:"exported_at"`
	ServerVersion   string          `json:"server_version"`
	Mode            string          `json:"mode"`
	Space           string          `json:"space"`
	OwnerID         string          `json:"owner_id"`
	EntryVersions   []profile.Entry `json:"entry_versions"`
	Grants          []grants.Grant  `json:"grants,omitzero"`
	Keys            []Key           `json:"keys,omitzero"`
	AccessRequests  []AccessRequest `json:"access_requests,omitzero"`
	Proposals       []Proposal      `json:"proposals,omitzero"`
	Ledger          *Chain          `json:"ledger,omitempty"`
	ImportedLedgers []Chain         `json:"imported_ledgers,omitzero"`
}

// Key is a key record with its owner and without its hash.
type Key struct {
	store.ClientKey
	OwnerID string `json:"owner_id"`
}

// AccessRequest is an access request with its owner.
type AccessRequest struct {
	store.AccessRequest
	OwnerID string `json:"owner_id"`
}

// Proposal is a proposal with its owner.
type Proposal struct {
	store.Proposal
	OwnerID string `json:"owner_id"`
}

// Chain is one hash chain as exported.
type Chain struct {
	OwnerID    string         `json:"owner_id"`
	ImportedAt string         `json:"imported_at,omitempty"`
	Events     []ledger.Event `json:"events"`
	Head       *ledger.Head   `json:"head"`
}

// Options say what to export and how to record it.
type Options struct {
	Mode          string // "local" or "shared"
	Space         string // SpaceUser, SpaceOrg or SpaceTeam
	OwnerID       string
	Client        string // ledger.ClientREST or ledger.ClientCLI; user space only
	ServerVersion string
	Now           time.Time
}

// Build reads one owner's data in one transaction. For a user's owner it
// first appends the export event, so the document's ledger head is that
// event.
func Build(ctx context.Context, st store.Store, o Options) (*Document, error) {
	if o.Mode != "local" && o.Mode != "shared" {
		return nil, fmt.Errorf("export: mode %q", o.Mode)
	}
	if o.OwnerID == "" {
		return nil, errors.New("export: empty owner")
	}
	d := &Document{Format: Format, ExportedAt: o.Now.UTC().Format(ledger.TimeLayout), ServerVersion: o.ServerVersion,
		Mode: o.Mode, Space: o.Space, OwnerID: o.OwnerID}
	err := st.InTx(ctx, func(tx store.Tx) error {
		user := o.Space == SpaceUser
		switch o.Space {
		case SpaceUser:
			if _, err := tx.AppendEvent(ctx, ledger.Draft{OwnerID: o.OwnerID, AgentID: ledger.OwnerAgent,
				Client: o.Client, Purpose: string(ledger.KindExport), Kind: ledger.KindExport}); err != nil {
				return err
			}
		case SpaceOrg, SpaceTeam:
		default:
			return fmt.Errorf("export: space %q", o.Space)
		}
		var err error
		if d.EntryVersions, err = tx.ListEntryVersions(ctx, o.OwnerID); err != nil {
			return err
		}
		if !user {
			return nil
		}
		if d.Grants, err = tx.ListGrants(ctx, o.OwnerID, ""); err != nil {
			return err
		}
		keys, err := tx.ListKeys(ctx, o.OwnerID, "")
		if err != nil {
			return err
		}
		d.Keys = make([]Key, 0, len(keys))
		for _, k := range keys {
			k.KeyHash = ""
			d.Keys = append(d.Keys, Key{ClientKey: k, OwnerID: o.OwnerID})
		}
		reqs, err := tx.ListRequests(ctx, o.OwnerID, "")
		if err != nil {
			return err
		}
		d.AccessRequests = make([]AccessRequest, 0, len(reqs))
		for _, r := range reqs {
			d.AccessRequests = append(d.AccessRequests, AccessRequest{AccessRequest: r, OwnerID: o.OwnerID})
		}
		props, err := tx.ListProposals(ctx, o.OwnerID, store.ProposalFilter{})
		if err != nil {
			return err
		}
		d.Proposals = make([]Proposal, 0, len(props))
		for _, p := range props {
			d.Proposals = append(d.Proposals, Proposal{Proposal: p, OwnerID: o.OwnerID})
		}
		evs, err := tx.ListEvents(ctx, o.OwnerID, store.LedgerFilter{})
		if err != nil {
			return err
		}
		d.Ledger = chainOf(o.OwnerID, evs)
		imported, err := tx.ListImportedLedgers(ctx, o.OwnerID)
		if err != nil {
			return err
		}
		d.ImportedLedgers = make([]Chain, 0, len(imported))
		for _, l := range imported {
			c := chainOf(l.SourceOwnerID, l.Events)
			c.ImportedAt = l.ImportedAt.UTC().Format(ledger.TimeLayout)
			d.ImportedLedgers = append(d.ImportedLedgers, *c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if d.Grants == nil && o.Space == SpaceUser {
		d.Grants = []grants.Grant{}
	}
	return d, nil
}

func chainOf(owner string, evs []ledger.Event) *Chain {
	c := &Chain{OwnerID: owner, Events: evs}
	if c.Events == nil {
		c.Events = []ledger.Event{}
	}
	if n := len(evs); n > 0 {
		c.Head = &ledger.Head{Seq: evs[n-1].Seq, Hash: evs[n-1].Hash}
	}
	return c
}

// Write encodes d, indented, to w.
func Write(w io.Writer, d *Document) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(d)
}

// ChainReport is the verification of one chain in a document.
type ChainReport struct {
	OwnerID  string `json:"owner_id"`
	Imported bool   `json:"imported"`
	ledger.Result
}

// Report is the verification of a document.
type Report struct {
	OK      bool          `json:"ok"`
	OwnerID string        `json:"owner_id"`
	Space   string        `json:"space"`
	Chains  []ChainReport `json:"chains"`
}

type rawChain struct {
	OwnerID    string            `json:"owner_id"`
	ImportedAt string            `json:"imported_at"`
	Events     []json.RawMessage `json:"events"`
	Head       *ledger.Head      `json:"head"`
}

type rawDocument struct {
	Format          string     `json:"format"`
	Space           string     `json:"space"`
	OwnerID         string     `json:"owner_id"`
	Ledger          *rawChain  `json:"ledger"`
	ImportedLedgers []rawChain `json:"imported_ledgers"`
}

// ErrNotExport means the input is not a document this version reads.
var ErrNotExport = errors.New("not a StewarD export (format " + Format + ")")

// Verify checks every chain in a document offline (spec/export.md,
// Offline verification). expected, if set, is a recorded head of the
// document's own ledger. An error means the input could not be read as
// an export at all; a broken chain is a Report with OK false.
func Verify(r io.Reader, expected *ledger.Head) (Report, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return Report{}, err
	}
	if len(b) > MaxBytes {
		return Report{}, fmt.Errorf("export is larger than %d MiB", MaxBytes>>20)
	}
	var d rawDocument
	if err := json.Unmarshal(b, &d); err != nil {
		return Report{}, fmt.Errorf("%w: %v", ErrNotExport, err)
	}
	if d.Format != Format {
		return Report{}, fmt.Errorf("%w: format is %q", ErrNotExport, d.Format)
	}
	rep := Report{OK: true, OwnerID: d.OwnerID, Space: d.Space, Chains: []ChainReport{}}
	switch {
	case d.Space == SpaceUser && d.Ledger == nil:
		return Report{}, fmt.Errorf("%w: a user export has no ledger", ErrNotExport)
	case d.Space != SpaceUser && (d.Ledger != nil || len(d.ImportedLedgers) > 0):
		return Report{}, fmt.Errorf("%w: a %s export has a ledger", ErrNotExport, d.Space)
	}
	// Each chain is checked by itself first; ledger.VerifyAll then adds
	// the links between import records and imported chains.
	var own []ledger.Event
	imported := make([]ledger.Chain, 0, len(d.ImportedLedgers))
	ownAt := -1
	switch {
	case d.Ledger == nil:
	case d.Ledger.OwnerID != d.OwnerID:
		rep.Chains = append(rep.Chains, ChainReport{OwnerID: d.Ledger.OwnerID,
			Result: ledger.Result{Reason: fmt.Sprintf("the ledger belongs to %q, the export to %q", d.Ledger.OwnerID, d.OwnerID)}})
	default:
		r, evs := verifyChain(*d.Ledger, expected)
		own, ownAt = evs, len(rep.Chains)
		rep.Chains = append(rep.Chains, ChainReport{OwnerID: d.Ledger.OwnerID, Result: r})
	}
	first := len(rep.Chains)
	for _, c := range d.ImportedLedgers {
		r, evs := verifyChain(c, nil)
		imported = append(imported, ledger.Chain{OwnerID: c.OwnerID, Events: evs})
		rep.Chains = append(rep.Chains, ChainReport{OwnerID: c.OwnerID, Imported: true, Result: r})
	}
	ownLinked, impLinked := ledger.VerifyAll(own, expected, imported)
	if ownAt >= 0 && rep.Chains[ownAt].OK {
		rep.Chains[ownAt].Result = ownLinked
	}
	for i, r := range impLinked {
		if rep.Chains[first+i].OK {
			rep.Chains[first+i].Result = r
		}
	}
	for _, c := range rep.Chains {
		rep.OK = rep.OK && c.OK
	}
	return rep, nil
}

// verifyChain checks one chain by itself and returns the events it could
// read.
func verifyChain(c rawChain, expected *ledger.Head) (ledger.Result, []ledger.Event) {
	evs := make([]ledger.Event, 0, len(c.Events))
	for i, raw := range c.Events {
		var e ledger.Event
		if err := json.Unmarshal(raw, &e); err != nil {
			return ledger.Result{Count: i, Broken: int64(i + 1), Reason: fmt.Sprintf("record %d does not parse: %v", i+1, err)}, evs
		}
		// The hash covers what StewarD wrote. A field it does not know
		// would be dropped by parsing and go unchecked, so refuse it.
		same, err := sameCanonical(raw, e)
		if err != nil || !same {
			return ledger.Result{Count: i, Broken: e.Seq, Reason: "the record has fields this version does not know, or values not in StewarD's form"}, evs
		}
		if e.OwnerID != c.OwnerID {
			return ledger.Result{Count: i, Broken: e.Seq, Reason: fmt.Sprintf("record belongs to %q, the chain to %q", e.OwnerID, c.OwnerID)}, evs
		}
		evs = append(evs, e)
	}
	r := ledger.Verify(evs, expected)
	if !r.OK {
		return r, evs
	}
	if !sameHead(r.Head, c.Head) {
		return ledger.Result{Count: r.Count, Broken: int64(r.Count), Reason: "the chain's head does not match its last record"}, evs
	}
	return r, evs
}

func sameHead(a, b *ledger.Head) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// sameCanonical reports whether raw, without its hash, canonicalizes to
// the same bytes as the parsed event.
func sameCanonical(raw json.RawMessage, e ledger.Event) (bool, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return false, err
	}
	delete(m, "hash")
	b, err := json.Marshal(m)
	if err != nil {
		return false, err
	}
	got, err := jcs.Transform(b)
	if err != nil {
		return false, err
	}
	want, err := ledger.Canonical(e)
	if err != nil {
		return false, err
	}
	return bytes.Equal(got, want), nil
}
