package resolve

import (
	"context"
	"errors"
	"log/slog"

	"github.com/vibed-project/StewarD/internal/authz"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// The AuthZEN names StewarD uses (spec/access.md, policy decision point).
const (
	PolicySubjectType  = "agent"
	PolicyActionRead   = "read"
	PolicyResourceType = "steward_entries"
)

// Reasons recorded when the PDP gave none of its own for a withheld group.
const (
	reasonUnavailable      = "the organization's policy decision point did not answer"
	reasonBoundaryWithheld = "withheld because the policy withheld this agent's boundaries"
)

// policyResult is what the policy decision point left of a merged read.
type policyResult struct {
	kept     []profile.Resolved
	withheld []ledger.Withheld
	view     []Withheld
	// denied, when not empty, is the agent's message: nothing is delivered.
	denied string
}

// group is the delivered entries of one category and scope.
type group struct {
	category profile.Category
	scope    string
	entries  []profile.Resolved
}

// askPolicy asks s.Policy about each category and scope among the merged
// entries (ADR-0022). It only removes: an allowed group stays as merged,
// a denied one is withheld. If a boundary is denied, or the decision
// point fails, nothing is delivered. Errors are store errors only.
func (s *Service) askPolicy(ctx context.Context, tx store.Tx, d decision, merged []profile.Resolved) (policyResult, error) {
	var groups []*group
	index := map[[2]string]*group{}
	for _, r := range merged {
		k := [2]string{string(r.Entry.Category), r.Entry.Scope.String()}
		g := index[k]
		if g == nil {
			g = &group{category: r.Entry.Category, scope: k[1]}
			index[k] = g
			groups = append(groups, g)
		}
		g.entries = append(g.entries, r)
	}
	subject, err := s.policySubject(ctx, tx, d)
	if err != nil {
		return policyResult{}, err
	}
	reqs := make([]authz.Request, len(groups))
	for i, g := range groups {
		reqs[i] = authz.Request{
			Subject: subject,
			Action:  authz.Action{Name: PolicyActionRead},
			Resource: authz.Entity{Type: PolicyResourceType, ID: string(g.category) + "@" + g.scope,
				Properties: map[string]any{"category": string(g.category), "scope": g.scope}},
		}
	}

	withhold := func(g *group, reason string) ledger.Withheld {
		w := ledger.Withheld{Category: string(g.category), Scope: g.scope, Reason: reason}
		for _, r := range g.entries {
			w.Entries = append(w.Entries, ledger.EntryRef{ID: r.Entry.ID, Version: r.Entry.Version})
		}
		return w
	}
	denyAll := func(reasonFor func(i int) string, msg string) policyResult {
		res := policyResult{kept: []profile.Resolved{}, denied: msg}
		for i, g := range groups {
			res.withheld = append(res.withheld, withhold(g, reasonFor(i)))
			res.view = append(res.view, Withheld{Category: g.category, Scope: g.scope})
		}
		return res
	}

	decisions, err := s.Policy.Evaluate(ctx, reqs)
	if err != nil || len(decisions) != len(reqs) {
		if err == nil {
			err = authz.ErrUnavailable
		}
		log := s.Log
		if log == nil {
			log = slog.Default()
		}
		log.Warn("policy decision point: nothing delivered", "agent_id", d.agentID, "error", err)
		return denyAll(func(int) string { return reasonUnavailable },
			"The organization's policy decision point did not answer, so StewarD shares nothing. Try again later."), nil
	}
	for i, g := range groups {
		if g.category == profile.CategoryBoundary && !decisions[i].Allow {
			return denyAll(func(j int) string {
				if !decisions[j].Allow {
					return decisions[j].Reason
				}
				return reasonBoundaryWithheld
			}, "The organization's policy withholds this agent's boundaries, so StewarD shares nothing: "+
				"an agent must not work without them."), nil
		}
	}
	res := policyResult{kept: []profile.Resolved{}}
	allowed := map[*group]bool{}
	for i, g := range groups {
		if decisions[i].Allow {
			allowed[g] = true
			continue
		}
		res.withheld = append(res.withheld, withhold(g, decisions[i].Reason))
		res.view = append(res.view, Withheld{Category: g.category, Scope: g.scope})
	}
	for _, r := range merged {
		if allowed[index[[2]string{string(r.Entry.Category), r.Entry.Scope.String()}]] {
			res.kept = append(res.kept, r)
		}
	}
	return res, nil
}

// policySubject describes the caller from verified facts only: the
// approved key, its owner and, for a hiveD binding, the Run (ADR-0003
// invariant 2: nothing the caller chose).
func (s *Service) policySubject(ctx context.Context, tx store.Tx, d decision) (authz.Entity, error) {
	props := map[string]any{"owner_id": d.owner}
	if d.caller.Peer != "" {
		// Set only by the mTLS listener from the verified SVID (ADR-0021).
		props["spiffe_id"] = d.caller.Peer
	}
	if d.key != nil {
		props["key_fingerprint"] = d.key.Fingerprint
		if h := d.key.Hived; h != nil {
			hv := map[string]any{"hive": h.Hive, "colony": h.Colony, "agent": h.Agent}
			if d.caller.SessionID != "" {
				hv["run"] = d.caller.SessionID
			}
			props["hived"] = hv
		}
	}
	if s.owners.IsShared() {
		u, err := tx.GetUser(ctx, d.owner)
		switch {
		case err == nil:
			props["user"] = map[string]any{"iss": u.Issuer, "sub": u.Subject}
		case !errors.Is(err, store.ErrNotFound):
			return authz.Entity{}, err
		}
	}
	return authz.Entity{Type: PolicySubjectType, ID: d.agentID, Properties: props}, nil
}
