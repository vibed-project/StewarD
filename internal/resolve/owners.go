package resolve

import (
	"context"
	"errors"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// Owners decides whose data an agent's request uses (ADR-0013).
//
// Local mode has one owner, Local, and every key and entry is that
// owner's. Shared mode (Local == "") takes the owner from the presented
// key, and a resolve reads that user's entries, the org's and the user's
// team's.
type Owners struct {
	Local string
	// Runs verifies hiveD run tokens in shared mode (ADR-0015); nil
	// when no trusted issuers are configured.
	Runs *identity.RunTokens
}

// Shared is the Owners of the shared service without run tokens.
var Shared = Owners{}

// IsShared reports whether o is shared mode.
func (o Owners) IsShared() bool { return o.Local == "" }

// Authenticator returns how credentials are checked in this mode.
func (o Owners) Authenticator() identity.Authenticator {
	if o.IsShared() {
		return identity.SharedKeys{Runs: o.Runs}
	}
	return identity.OwnerKeys{OwnerID: o.Local}
}

// asReported is the caller as the ledger records it: a run token's
// agent and Run replace what the caller reported (ADR-0015).
func asReported(c identity.Caller, a identity.Authentication) identity.Caller {
	if a.Client != "" {
		c.Client = a.Client
	}
	if a.SessionID != "" {
		c.SessionID = a.SessionID
	}
	return c
}

// owner is whose request it is: the local owner, or in shared mode the
// key's owner ("" when the credential is unknown).
func (o Owners) owner(a identity.Authentication) string {
	if o.IsShared() {
		return a.OwnerID
	}
	return o.Local
}

// source is one owner whose entries a resolve reads, and the scope kinds
// taken from it.
type source struct {
	owner string
	kinds []profile.ScopeKind
}

// sources returns the owners a resolve for ownerID reads. In local mode
// that is the owner itself, with every scope. In shared mode it is the
// user (user, workspace, agent), the org (org) and the user's team (team).
// Taking only these kinds from each owner repeats the store's rule
// (profile.CheckOwner) so that a misplaced row can never be delivered at
// the wrong rank.
func (o Owners) sources(ctx context.Context, r store.UserReader, ownerID string) ([]source, error) {
	if !o.IsShared() {
		return []source{{owner: ownerID}}, nil
	}
	out := []source{
		{owner: ownerID, kinds: []profile.ScopeKind{profile.ScopeUser, profile.ScopeWorkspace, profile.ScopeAgent}},
		{owner: profile.OwnerOrg, kinds: []profile.ScopeKind{profile.ScopeOrg}},
	}
	u, err := r.GetUser(ctx, ownerID)
	if errors.Is(err, store.ErrNotFound) {
		return out[:1], nil // not a user: only what the owner holds
	}
	if err != nil {
		return nil, err
	}
	for _, id := range u.TeamIDs {
		out = append(out, source{owner: profile.TeamOwner(id), kinds: []profile.ScopeKind{profile.ScopeTeam}})
	}
	return out, nil
}

// entries lists the live entries of all sources, in source order.
func (o Owners) entries(ctx context.Context, tx store.Tx, ownerID string) ([]profile.Entry, error) {
	srcs, err := o.sources(ctx, tx, ownerID)
	if err != nil {
		return nil, err
	}
	var out []profile.Entry
	for _, src := range srcs {
		es, err := tx.ListEntries(ctx, src.owner, store.ListOptions{})
		if err != nil {
			return nil, err
		}
		for _, e := range es {
			if src.kinds == nil || kindIn(e.Scope.Kind, src.kinds) {
				out = append(out, e)
			}
		}
	}
	return out, nil
}

// entry finds a live or deleted entry by id among the sources, or
// store.ErrNotFound.
func (o Owners) entry(ctx context.Context, tx store.Tx, ownerID, id string) (profile.Entry, error) {
	srcs, err := o.sources(ctx, tx, ownerID)
	if err != nil {
		return profile.Entry{}, err
	}
	for _, src := range srcs {
		e, err := tx.GetEntry(ctx, src.owner, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return profile.Entry{}, err
		}
		if src.kinds == nil || kindIn(e.Scope.Kind, src.kinds) {
			return e, nil
		}
	}
	return profile.Entry{}, store.ErrNotFound
}

func kindIn(k profile.ScopeKind, ks []profile.ScopeKind) bool {
	for _, x := range ks {
		if x == k {
			return true
		}
	}
	return false
}
