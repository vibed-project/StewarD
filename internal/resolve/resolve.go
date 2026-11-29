// Package resolve implements the resolve operation: merge the entries a
// caller may see and record the read in the ledger, atomically.
//
// Normative references: spec/merge-rules.md, spec/ledger.md, ADR-0003/0004.
package resolve

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// PurposeResourceRead is recorded for reads of steward://profile/resolved,
// which carry no purpose argument (spec/mcp.md).
const PurposeResourceRead = "resource:read"

// ErrInvalidRequest wraps caller and purpose validation failures; nothing
// is recorded when it is returned.
var ErrInvalidRequest = errors.New("invalid resolve request")

// Entry is one delivered entry in a View.
type Entry struct {
	ID       string           `json:"id"`
	Version  int              `json:"version"`
	Scope    profile.Scope    `json:"scope"`
	Category profile.Category `json:"category"`
	Key      string           `json:"key,omitempty"`
	Value    profile.Value    `json:"value"`
	Shadowed []string         `json:"shadowed"`
}

// View is the resolved profile for one caller (spec/merge-rules.md).
type View struct {
	OwnerID          string    `json:"owner_id"`
	AgentID          string    `json:"agent_id"`
	WorkspaceID      string    `json:"workspace_id,omitempty"`
	IdentityVerified bool      `json:"identity_verified"`
	AccessEventID    string    `json:"access_event_id"`
	ResolvedAt       time.Time `json:"resolved_at"`
	Entries          []Entry   `json:"entries"`
}

// Service resolves profiles for one owner. Local mode has a single owner
// (ADR-0005); the shared service (M4) derives the owner per request.
type Service struct {
	store   store.Store
	ownerID string
}

// New returns a Service for ownerID backed by st.
func New(st store.Store, ownerID string) *Service {
	return &Service{store: st, ownerID: ownerID}
}

// Resolve merges the owner's entries for caller and appends one access
// event recording exactly what was delivered, in one transaction.
func (s *Service) Resolve(ctx context.Context, caller identity.Caller, purpose string) (View, error) {
	if err := caller.Validate(); err != nil {
		return View{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	draft := ledger.Draft{
		OwnerID:          s.ownerID,
		AgentID:          caller.AgentID,
		IdentityVerified: caller.Verified,
		Client:           caller.Client,
		SessionID:        caller.SessionID,
		WorkspaceID:      caller.WorkspaceID,
		Purpose:          purpose,
		Entries:          []ledger.EntryRef{},
		Decision:         ledger.DecisionDelivered, // M2 authorization lands in a later commit
	}
	if err := draft.Validate(); err != nil {
		return View{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}

	var view View
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		entries, err := tx.ListEntries(ctx, s.ownerID, store.ListOptions{})
		if err != nil {
			return err
		}
		merged := profile.Merge(entries, profile.Caller{AgentID: caller.AgentID, WorkspaceID: caller.WorkspaceID})

		view = View{
			OwnerID:          s.ownerID,
			AgentID:          caller.AgentID,
			WorkspaceID:      caller.WorkspaceID,
			IdentityVerified: caller.Verified,
			Entries:          make([]Entry, 0, len(merged)),
		}
		for _, r := range merged {
			e := r.Entry
			view.Entries = append(view.Entries, Entry{
				ID: e.ID, Version: e.Version, Scope: e.Scope, Category: e.Category,
				Key: e.Key, Value: e.Value, Shadowed: r.Shadowed,
			})
			draft.Entries = append(draft.Entries, ledger.EntryRef{ID: e.ID, Version: e.Version})
		}

		ev, err := tx.AppendEvent(ctx, draft)
		if err != nil {
			return err
		}
		view.AccessEventID, view.ResolvedAt = ev.ID, ev.TS
		return nil
	})
	if err != nil {
		return View{}, fmt.Errorf("resolve: %w", err)
	}
	return view, nil
}
