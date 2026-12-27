// Package consent holds the user's decisions about agents: approving and
// revoking client keys, issuing keys, setting and revoking grants,
// deciding access requests, and setting and revoking approval rules. The
// REST API and the CLI both use it, so the rules in ADR-0007 and ADR-0019
// live in one place. Every operation is one transaction.
//
// Normative references: spec/access.md, spec/proposals.md,
// docs/adr/ADR-0006, ADR-0007, ADR-0019.
package consent

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// Service applies the user's decisions for one owner.
type Service struct {
	store   store.Store
	ownerID string
	// Now is the clock for grant creation and expiry.
	Now func() time.Time
}

// New returns a Service for ownerID.
func New(st store.Store, ownerID string) *Service {
	return &Service{store: st, ownerID: ownerID, Now: time.Now}
}

func newGrantID() string { return ulid.Make().String() }

// activeGrant returns the agent's grant if it is active now.
func (s *Service) activeGrant(ctx context.Context, tx store.Tx, agentID string) (*grants.Grant, error) {
	g, err := tx.CurrentGrant(ctx, s.ownerID, agentID)
	if err != nil || g == nil || !g.Active(s.Now()) {
		return nil, err
	}
	return g, nil
}

// putGrant builds a grant from in (nil: the default grant) and makes it the
// agent's grant.
func (s *Service) putGrant(ctx context.Context, tx store.Tx, agentID string, in *grants.Input) (grants.Grant, error) {
	var g grants.Grant
	if in == nil {
		g = grants.Default(newGrantID(), s.ownerID, agentID, s.Now())
	} else {
		var err error
		if g, err = grants.New(*in, newGrantID(), s.ownerID, agentID, s.Now()); err != nil {
			return grants.Grant{}, err
		}
	}
	return tx.ReplaceGrant(ctx, g)
}

// ApproveKey approves a pending key. If in is given, that grant replaces
// the agent's grant; otherwise the agent gets the default grant unless it
// already has an active one. It returns the key and the agent's grant.
func (s *Service) ApproveKey(ctx context.Context, keyID string, in *grants.Input) (k store.ClientKey, g grants.Grant, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		if k, err = tx.ApproveKey(ctx, s.ownerID, keyID); err != nil {
			return err
		}
		if in == nil {
			cur, err := s.activeGrant(ctx, tx, k.AgentID)
			if err != nil {
				return err
			}
			if cur != nil {
				g = *cur
				return nil
			}
		}
		g, err = s.putGrant(ctx, tx, k.AgentID, in)
		return err
	})
	return k, g, err
}

// IssueKey creates an approved key for an HTTP client (ADR-0006) and, if
// the agent has no active grant, the default grant. The secret is
// returned once.
func (s *Service) IssueKey(ctx context.Context, agentID string) (secret string, k store.ClientKey, err error) {
	if !profile.ValidID(agentID) {
		return "", store.ClientKey{}, fmt.Errorf("%w: agent id %q: use letters, digits and . _ : - (at most 128)", grants.ErrInvalid, agentID)
	}
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		if secret, k, err = identity.IssueKey(ctx, tx, s.ownerID, agentID, ""); err != nil {
			return err
		}
		cur, err := s.activeGrant(ctx, tx, agentID)
		if err != nil || cur != nil {
			return err
		}
		_, err = s.putGrant(ctx, tx, agentID, nil)
		return err
	})
	return secret, k, err
}

// BindHived binds a hiveD agent to agentID for this owner (ADR-0015): an
// approved key of origin hived that holds no secret, and the default
// grant if the agent has no active one. Other users may bind the same
// hiveD agent; one this owner already bound and has not revoked gives
// store.ErrDuplicateKey.
func (s *Service) BindHived(ctx context.Context, agentID string, a store.HivedAgent) (k store.ClientKey, err error) {
	if !profile.ValidID(agentID) {
		return store.ClientKey{}, fmt.Errorf("%w: agent id %q: use letters, digits and . _ : - (at most 128)", grants.ErrInvalid, agentID)
	}
	if !profile.ValidID(a.Hive) || !profile.ValidID(a.Colony) || !profile.ValidID(a.Agent) {
		return store.ClientKey{}, fmt.Errorf("%w: hive, colony and agent: use letters, digits and . _ : - (at most 128)", grants.ErrInvalid)
	}
	hash, err := identity.NewBindingHash()
	if err != nil {
		return store.ClientKey{}, err
	}
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		k, err = tx.CreateKey(ctx, s.ownerID, store.ClientKey{AgentID: agentID, KeyHash: hash, Fingerprint: identity.Fingerprint(hash),
			Status: store.KeyApproved, Origin: store.KeyOriginHived, Client: "hived", Hived: &a})
		if err != nil {
			return err
		}
		cur, err := s.activeGrant(ctx, tx, agentID)
		if err != nil || cur != nil {
			return err
		}
		_, err = s.putGrant(ctx, tx, agentID, nil)
		return err
	})
	return k, err
}

// RevokeKey revokes one key.
func (s *Service) RevokeKey(ctx context.Context, keyID string) (k store.ClientKey, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		k, err = tx.RevokeKey(ctx, s.ownerID, keyID)
		return err
	})
	return k, err
}

// RevokeAgent revokes all of the agent's keys, its grant and its approval
// rule. An agent with no keys and no grant is ErrNotFound.
func (s *Service) RevokeAgent(ctx context.Context, agentID string) error {
	return s.store.InTx(ctx, func(tx store.Tx) error {
		keys, err := tx.ListKeys(ctx, s.ownerID, agentID)
		if err != nil {
			return err
		}
		g, err := tx.CurrentGrant(ctx, s.ownerID, agentID)
		if err != nil {
			return err
		}
		if len(keys) == 0 && g == nil {
			return store.ErrNotFound
		}
		for _, k := range keys {
			if k.Status != store.KeyRevoked {
				if _, err := tx.RevokeKey(ctx, s.ownerID, k.ID); err != nil {
					return err
				}
			}
		}
		if g != nil {
			if _, err := tx.RevokeGrant(ctx, s.ownerID, g.ID); err != nil {
				return err
			}
		}
		r, err := tx.CurrentRule(ctx, s.ownerID, agentID)
		if err != nil {
			return err
		}
		if r != nil {
			if _, err := tx.RevokeRule(ctx, s.ownerID, r.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetGrant replaces the agent's grant with one built from in. The agent
// must have a key that is not revoked.
func (s *Service) SetGrant(ctx context.Context, agentID string, in grants.Input) (g grants.Grant, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		keys, err := tx.ListKeys(ctx, s.ownerID, agentID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(keys, func(k store.ClientKey) bool { return k.Status != store.KeyRevoked }) {
			return fmt.Errorf("%w: agent %q has no key that is pending or approved", store.ErrNotFound, agentID)
		}
		g, err = s.putGrant(ctx, tx, agentID, &in)
		return err
	})
	return g, err
}

// RevokeGrant revokes a grant.
func (s *Service) RevokeGrant(ctx context.Context, grantID string) (g grants.Grant, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		g, err = tx.RevokeGrant(ctx, s.ownerID, grantID)
		return err
	})
	return g, err
}

// ApproveRequest approves an open access request: the agent's active grant
// (or, without one, the default scopes) gains the requested categories,
// and a pending key that made the request is approved too (ADR-0007).
func (s *Service) ApproveRequest(ctx context.Context, requestID string) (r store.AccessRequest, g grants.Grant, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		if r, err = tx.GetRequest(ctx, s.ownerID, requestID); err != nil {
			return err
		}
		if r.Status != store.RequestOpen {
			return fmt.Errorf("%w: request %s is %s", store.ErrInvalidState, requestID, r.Status)
		}
		k, err := tx.GetKey(ctx, s.ownerID, r.KeyID)
		if err != nil {
			return err
		}
		switch k.Status {
		case store.KeyRevoked:
			return fmt.Errorf("%w: the key that made request %s was revoked", store.ErrInvalidState, requestID)
		case store.KeyPending:
			if _, err := tx.ApproveKey(ctx, s.ownerID, k.ID); err != nil {
				return err
			}
		}
		in := grants.Input{}
		var cats []profile.Category
		if cur, err := s.activeGrant(ctx, tx, r.AgentID); err != nil {
			return err
		} else if cur != nil {
			cats = append(cats, cur.Categories...)
			for _, p := range cur.Scopes {
				in.Scopes = append(in.Scopes, string(p))
			}
			in.IncludeRestricted, in.ExpiresAt = cur.IncludeRestricted, cur.ExpiresAt
		}
		for _, c := range append(cats, r.Categories...) {
			in.Categories = append(in.Categories, string(c))
		}
		if g, err = s.putGrant(ctx, tx, r.AgentID, &in); err != nil {
			return err
		}
		r, err = tx.DecideRequest(ctx, s.ownerID, requestID, store.RequestApproved)
		return err
	})
	return r, g, err
}

// RejectRequest rejects an open access request.
func (s *Service) RejectRequest(ctx context.Context, requestID string) (r store.AccessRequest, err error) {
	err = s.store.InTx(ctx, func(tx store.Tx) error {
		r, err = tx.DecideRequest(ctx, s.ownerID, requestID, store.RequestRejected)
		return err
	})
	return r, err
}

// AgentStatus summarizes an agent's keys.
type AgentStatus string

const (
	AgentApproved AgentStatus = "approved" // has an approved key
	AgentPending  AgentStatus = "pending"  // has a pending key and no approved one
	AgentRevoked  AgentStatus = "revoked"  // all keys revoked
	AgentUnknown  AgentStatus = "unknown"  // seen only in the ledger
)

// GrantView is a grant with whether it is active now.
type GrantView struct {
	grants.Grant
	Active bool `json:"active"`
}

// Agent is everything the user needs to decide about one agent
// (spec/openapi.yaml, Agent).
type Agent struct {
	AgentID          string               `json:"agent_id"`
	Status           AgentStatus          `json:"status"`
	Keys             []store.ClientKey    `json:"keys"`
	ActiveGrant      *GrantView           `json:"active_grant,omitempty"`
	OpenRequest      *store.AccessRequest `json:"open_request,omitempty"`
	Clients          []string             `json:"clients"`
	Reads            int                  `json:"reads"`
	Attempts         int                  `json:"attempts"`
	Checks           int                  `json:"checks"`            // check_outcome records (ADR-0012)
	PendingProposals int                  `json:"pending_proposals"` // waiting for the user (ADR-0011)
	FirstSeen        time.Time            `json:"first_seen"`
	LastSeen         time.Time            `json:"last_seen"`
	IdentityVerified bool                 `json:"identity_verified"`
}

// View returns g with Active evaluated now.
func (s *Service) View(g grants.Grant) GrantView {
	return GrantView{Grant: g, Active: g.Active(s.Now())}
}

// Agents lists every agent with a key or a ledger record, most recently
// seen first.
func (s *Service) Agents(ctx context.Context) ([]Agent, error) {
	keys, err := s.store.ListKeys(ctx, s.ownerID, "")
	if err != nil {
		return nil, err
	}
	evs, err := s.store.ListEvents(ctx, s.ownerID, store.LedgerFilter{})
	if err != nil {
		return nil, err
	}
	open, err := s.store.ListRequests(ctx, s.ownerID, store.RequestOpen)
	if err != nil {
		return nil, err
	}
	props, err := s.store.ListProposals(ctx, s.ownerID, store.ProposalFilter{Status: store.ProposalPending})
	if err != nil {
		return nil, err
	}
	byID := map[string]*Agent{}
	clients := map[string]map[string]bool{}
	get := func(id string) *Agent {
		if a := byID[id]; a != nil {
			return a
		}
		a := &Agent{AgentID: id, Keys: []store.ClientKey{}, Status: AgentUnknown}
		byID[id], clients[id] = a, map[string]bool{}
		return a
	}
	seen := func(a *Agent, t time.Time) {
		if a.FirstSeen.IsZero() || t.Before(a.FirstSeen) {
			a.FirstSeen = t
		}
		if t.After(a.LastSeen) {
			a.LastSeen = t
		}
	}
	for _, k := range keys {
		a := get(k.AgentID)
		a.Keys = append(a.Keys, k)
		seen(a, k.CreatedAt)
		if k.LastUsedAt != nil {
			seen(a, *k.LastUsedAt)
		}
		if k.Client != "" {
			clients[k.AgentID][k.Client] = true
		}
	}
	for _, e := range evs {
		if e.Kind.OwnerEvent() {
			continue // the owner's own actions, not an agent
		}
		a := get(e.AgentID)
		seen(a, e.TS)
		switch {
		case e.Kind == ledger.KindCheck:
			a.Checks++
		case e.Decision == "" || e.Decision == ledger.DecisionDelivered:
			a.Reads++
		default:
			a.Attempts++
		}
		if e.Client != "" {
			clients[e.AgentID][e.Client] = true
		}
	}
	for _, p := range props {
		if a := byID[p.AgentID]; a != nil {
			a.PendingProposals++
		}
	}
	for i := range open {
		if a := byID[open[i].AgentID]; a != nil {
			a.OpenRequest = &open[i]
		}
	}
	out := make([]Agent, 0, len(byID))
	for id, a := range byID {
		a.Status = statusOf(a.Keys)
		a.IdentityVerified = a.Status == AgentApproved
		g, err := s.store.CurrentGrant(ctx, s.ownerID, id)
		if err != nil {
			return nil, err
		}
		if g != nil && g.Active(s.Now()) {
			v := s.View(*g)
			a.ActiveGrant = &v
		}
		a.Clients = make([]string, 0, len(clients[id]))
		for c := range clients[id] {
			a.Clients = append(a.Clients, c)
		}
		sort.Strings(a.Clients)
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].AgentID < out[j].AgentID
	})
	return out, nil
}

// Agent returns one agent from Agents, or ErrNotFound.
func (s *Service) Agent(ctx context.Context, agentID string) (Agent, error) {
	all, err := s.Agents(ctx)
	if err != nil {
		return Agent{}, err
	}
	for _, a := range all {
		if a.AgentID == agentID {
			return a, nil
		}
	}
	return Agent{}, store.ErrNotFound
}

func statusOf(keys []store.ClientKey) AgentStatus {
	if len(keys) == 0 {
		return AgentUnknown
	}
	st := AgentRevoked
	for _, k := range keys {
		switch k.Status {
		case store.KeyApproved:
			return AgentApproved
		case store.KeyPending:
			st = AgentPending
		}
	}
	return st
}
