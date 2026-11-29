// Package resolve implements the resolve operation: decide what a caller
// may see (client key and grant), merge it and record the read in the
// ledger, atomically.
//
// Normative references: spec/access.md, spec/merge-rules.md,
// spec/ledger.md, ADR-0003/0004/0006/0007.
package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibed-project/StewarD/internal/contracts"
	"github.com/vibed-project/StewarD/internal/grants"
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
	ID        string           `json:"id"`
	Version   int              `json:"version"`
	Scope     profile.Scope    `json:"scope"`
	Category  profile.Category `json:"category"`
	Key       string           `json:"key,omitempty"`
	Value     profile.Value    `json:"value"`
	Schema    json.RawMessage  `json:"schema,omitempty"` // typed entries (spec/templates.md)
	Shadowed  []string         `json:"shadowed"`
	Tightened []string         `json:"tightened"` // boundaries replaced by a stricter one (ADR-0010)
}

// Access is the decision part of a View (spec/access.md).
type Access struct {
	Decision       ledger.Decision `json:"decision"`
	GrantID        string          `json:"grant_id,omitempty"`
	KeyFingerprint string          `json:"key_fingerprint,omitempty"`
	Message        string          `json:"message"`
}

// View is the resolved profile for one caller (spec/merge-rules.md).
type View struct {
	OwnerID          string    `json:"owner_id"`
	AgentID          string    `json:"agent_id"`
	WorkspaceID      string    `json:"workspace_id,omitempty"`
	IdentityVerified bool      `json:"identity_verified"`
	AccessEventID    string    `json:"access_event_id"`
	ResolvedAt       time.Time `json:"resolved_at"`
	Access           Access    `json:"access"`
	Entries          []Entry   `json:"entries"`
}

// Service resolves profiles for one owner. Local mode has a single owner
// (ADR-0005); the shared service (M4) derives the owner per request.
type Service struct {
	store   store.Store
	ownerID string
	// Now is the clock used to decide whether a grant has expired.
	Now func() time.Time
}

// New returns a Service for ownerID backed by st.
func New(st store.Store, ownerID string) *Service {
	return &Service{store: st, ownerID: ownerID, Now: time.Now}
}

// Resolve decides what caller may receive, merges it and appends one
// access event recording the decision and exactly what was delivered, all
// in one transaction, so a revocation committed before it is always seen.
func (s *Service) Resolve(ctx context.Context, caller identity.Caller, purpose string) (View, error) {
	if err := caller.Validate(); err != nil {
		return View{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if err := (ledger.Draft{OwnerID: s.ownerID, AgentID: caller.AgentID, Purpose: purpose,
		Decision: ledger.DecisionDenied}).Validate(); err != nil {
		return View{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}

	var view View
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		d, err := s.decide(ctx, tx, caller)
		if err != nil {
			return err
		}
		draft := ledger.Draft{
			OwnerID:          s.ownerID,
			AgentID:          d.agentID,
			IdentityVerified: d.verified,
			Client:           caller.Client,
			SessionID:        caller.SessionID,
			WorkspaceID:      caller.WorkspaceID,
			Purpose:          purpose,
			Entries:          []ledger.EntryRef{},
			Decision:         d.access.Decision,
		}
		view = View{
			OwnerID:          s.ownerID,
			AgentID:          d.agentID,
			WorkspaceID:      caller.WorkspaceID,
			IdentityVerified: d.verified,
			Access:           d.access,
			Entries:          []Entry{},
		}
		if d.key != nil {
			draft.KeyID = d.key.ID
			if d.key.AgentID == d.agentID {
				if err := tx.TouchKey(ctx, s.ownerID, d.key.ID, caller.Client); err != nil {
					return err
				}
			}
		}

		if d.grant != nil {
			entries, err := tx.ListEntries(ctx, s.ownerID, store.ListOptions{})
			if err != nil {
				return err
			}
			merged := profile.Merge(grants.Filter(entries, *d.grant, d.agentID), profile.Caller{
				AgentID: d.agentID, WorkspaceID: caller.WorkspaceID, IncludeRestricted: d.grant.IncludeRestricted})
			for _, r := range merged {
				e := r.Entry
				view.Entries = append(view.Entries, Entry{
					ID: e.ID, Version: e.Version, Scope: e.Scope, Category: e.Category,
					Key: e.Key, Value: e.Value, Schema: schemaOrNil(e.Schema), Shadowed: r.Shadowed, Tightened: r.Tightened,
				})
				draft.Entries = append(draft.Entries, ledger.EntryRef{ID: e.ID, Version: e.Version})
			}
			gid := d.grant.ID
			draft.GrantID = &gid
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

// decision is what decide found out about a caller.
type decision struct {
	agentID  string
	verified bool
	key      *store.ClientKey // the presented key, if registered
	grant    *grants.Grant    // set only for a delivery
	access   Access
}

// decide applies the decision table in spec/access.md.
func (s *Service) decide(ctx context.Context, tx store.Tx, c identity.Caller) (decision, error) {
	want := c.AgentID
	if c.AgentFromKey {
		want = ""
	}
	check, key, err := identity.CheckKey(ctx, tx, s.ownerID, c.Key, want)
	if err != nil {
		return decision{}, err
	}
	d := decision{agentID: c.AgentID, key: key}
	if key != nil {
		d.access.KeyFingerprint = key.Fingerprint
		if c.AgentFromKey {
			d.agentID = key.AgentID
		}
	}
	denied := func(msg string) (decision, error) {
		d.access.Decision, d.access.Message = ledger.DecisionDenied, msg
		return d, nil
	}
	switch check {
	case identity.KeyNone:
		return denied("No client key was presented, so StewarD shares nothing. Ask the user to set this client up in StewarD.")
	case identity.KeyUnknown:
		return denied("The client key is not registered with this StewarD, so it shares nothing. Ask the user to set this client up in StewarD.")
	case identity.KeyWrongAgent:
		return denied(fmt.Sprintf("This client key belongs to agent %q, not %q, so StewarD shares nothing.", key.AgentID, c.AgentID))
	case identity.KeyRevoked:
		return denied("The user revoked this client key, so StewarD shares nothing.")
	case identity.KeyPending:
		d.access.Decision = ledger.DecisionPending
		d.access.Message = fmt.Sprintf("This client is waiting for the user's approval, so StewarD shares nothing yet. "+
			"Ask the user to open StewarD (run `stewardd ui`) and approve agent %q with key fingerprint %s.",
			d.agentID, identity.FormatFingerprint(key.Fingerprint))
		return d, nil
	}
	// Approved key: verified identity, now the grant decides.
	d.verified = true
	g, err := tx.CurrentGrant(ctx, s.ownerID, d.agentID)
	if err != nil {
		return decision{}, err
	}
	if g == nil || !g.Active(s.Now()) {
		return denied("The user has not granted this agent access (no grant, or it was revoked or has expired), so StewarD shares nothing.")
	}
	d.grant = g
	d.access = Access{Decision: ledger.DecisionDelivered, GrantID: g.ID, KeyFingerprint: key.Fingerprint,
		Message: "Delivered under the user's grant. Boundaries are hard constraints."}
	return d, nil
}

// MaxReasonLen is the maximum length of an access request's reason.
const MaxReasonLen = 256

// ErrNotAllowed: the caller's key may not make this request (spec/mcp.md).
var ErrNotAllowed = errors.New("not allowed")

// RequestAccess records an agent's request for more categories
// (ADR-0007). It grants nothing. The caller needs a pending or approved
// key of its own agent; the agent's previous open request is superseded.
func (s *Service) RequestAccess(ctx context.Context, caller identity.Caller, categories []string, reason string) (store.AccessRequest, error) {
	if err := caller.Validate(); err != nil {
		return store.AccessRequest{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var p []string
	var cats []profile.Category
	for _, c := range categories {
		pc := profile.Category(c)
		switch {
		case !pc.Valid():
			p = append(p, fmt.Sprintf("unknown category %q", c))
		case slices.Contains(cats, pc):
			p = append(p, fmt.Sprintf("category %q is repeated", c))
		default:
			cats = append(cats, pc)
		}
	}
	if len(categories) == 0 {
		p = append(p, "categories must not be empty")
	}
	if strings.TrimSpace(reason) == "" {
		p = append(p, "reason is required")
	} else if n := utf8.RuneCountInString(reason); n > MaxReasonLen {
		p = append(p, fmt.Sprintf("reason is %d characters, maximum is %d", n, MaxReasonLen))
	}
	if len(p) > 0 {
		return store.AccessRequest{}, fmt.Errorf("%w: %s", ErrInvalidRequest, strings.Join(p, "; "))
	}
	slices.SortFunc(cats, func(a, b profile.Category) int { return a.Order() - b.Order() })

	var out store.AccessRequest
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		want := caller.AgentID
		if caller.AgentFromKey {
			want = ""
		}
		check, key, err := identity.CheckKey(ctx, tx, s.ownerID, caller.Key, want)
		if err != nil {
			return err
		}
		if check != identity.KeyPending && check != identity.KeyApproved {
			return fmt.Errorf("%w: requesting access needs a client key that is pending or approved (this one: %s)", ErrNotAllowed, check)
		}
		out, err = tx.CreateRequest(ctx, s.ownerID, store.AccessRequest{AgentID: key.AgentID, KeyID: key.ID,
			Categories: cats, Reason: reason})
		return err
	})
	if err != nil {
		return store.AccessRequest{}, fmt.Errorf("request access: %w", err)
	}
	return out, nil
}

// schemaOrNil drops a null schema so free-text entries carry no schema field.
func schemaOrNil(raw json.RawMessage) json.RawMessage {
	if contracts.IsNull(raw) {
		return nil
	}
	return raw
}

// Authorized is a caller with an approved key and an active grant: what
// proposing and checking require (ADR-0011, ADR-0012).
type Authorized struct {
	AgentID string
	Key     store.ClientKey
	Grant   grants.Grant
}

// Authorize checks inside tx that caller has an approved key (of its own
// agent over stdio) and an active grant at now. Otherwise it returns an
// error wrapping ErrNotAllowed that says what is missing.
func Authorize(ctx context.Context, tx store.Tx, ownerID string, caller identity.Caller, now time.Time) (Authorized, error) {
	if err := caller.Validate(); err != nil {
		return Authorized{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	want := caller.AgentID
	if caller.AgentFromKey {
		want = ""
	}
	check, key, err := identity.CheckKey(ctx, tx, ownerID, caller.Key, want)
	if err != nil {
		return Authorized{}, err
	}
	if check != identity.KeyApproved {
		return Authorized{}, fmt.Errorf("%w: this needs a client key the user approved (this one: %s)", ErrNotAllowed, check)
	}
	g, err := tx.CurrentGrant(ctx, ownerID, key.AgentID)
	if err != nil {
		return Authorized{}, err
	}
	if g == nil || !g.Active(now) {
		return Authorized{}, fmt.Errorf("%w: the user has not granted this agent access", ErrNotAllowed)
	}
	return Authorized{AgentID: key.AgentID, Key: *key, Grant: *g}, nil
}

// Visible reports whether e is an entry the authorized caller could
// receive: live, in a scope a resolve considers for it, and allowed by its
// grant. Proposals and checks may only name visible entries.
func (a Authorized) Visible(e profile.Entry, workspaceID string) bool {
	if e.Deleted() {
		return false
	}
	switch e.Scope.Kind {
	case profile.ScopeAgent:
		if e.Scope.ID != a.AgentID {
			return false
		}
	case profile.ScopeWorkspace:
		if workspaceID == "" || e.Scope.ID != workspaceID {
			return false
		}
	}
	return a.Grant.Allows(e, a.AgentID)
}
