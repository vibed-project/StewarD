// Package proposals implements agent proposals: an approved agent suggests
// creating, changing or deleting a profile entry, and the user approves
// (optionally after editing), or rejects it. Approval writes the entry with
// agent_proposal provenance in the same transaction. An approval rule of
// the user's can approve a matching proposal at once (ADR-0019).
//
// Normative references: spec/proposals.md, docs/adr/ADR-0011.
package proposals

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
)

// Limits (spec/proposals.md).
const (
	MaxPendingPerAgent = 20
	MaxReasonLen       = 512
)

var (
	// ErrInvalid wraps problems with the proposal itself (input, draft).
	ErrInvalid = errors.New("invalid proposal")
	// ErrNotAllowed: the caller may not propose this (no approved key,
	// no active grant, a scope or entry it may not touch).
	ErrNotAllowed = resolve.ErrNotAllowed
	// ErrTooMany: the agent already has MaxPendingPerAgent pending proposals.
	ErrTooMany = errors.New("too many pending proposals")
	// ErrStale: the target changed since the agent saw it; the proposal
	// is now stale and can be approved with rebase or rejected.
	ErrStale = errors.New("the entry changed since the agent saw it")
)

// SourcePrefix marks entries written by approving a proposal.
const SourcePrefix = "agent_proposal:"

// Service handles proposals. The agent side (Propose) works in the
// service's ownership mode: the local owner, or in shared mode the owner
// of the presented key. The user side (list, approve, reject) acts for
// ownerID, the local owner or the signed-in user.
type Service struct {
	store   store.Store
	ownerID string
	owners  resolve.Owners
	Now     func() time.Time
}

// New returns a Service for ownerID: local mode, or the user side of
// shared mode for one signed-in user.
func New(st store.Store, ownerID string) *Service {
	return &Service{store: st, ownerID: ownerID, owners: resolve.Owners{Local: ownerID}, Now: time.Now}
}

// NewShared returns the agent side of shared mode: Propose finds the
// owner from the key. Proposals to org or team entries are refused
// (ADR-0013): only the user's own entries can be targets.
func NewShared(st store.Store, runs *identity.RunTokens) *Service {
	return &Service{store: st, owners: resolve.Owners{Runs: runs}, Now: time.Now}
}

// Input is what an agent proposes.
type Input struct {
	Kind          store.ProposalKind
	TargetEntryID string
	TargetVersion int
	Draft         *store.EntryDraft
	Reason        string
}

// notVisible is the one error for every target the caller may not name,
// so a refusal reveals nothing about entries it cannot see.
func notVisible(id string) error {
	return fmt.Errorf("%w: no entry %q that you can see", ErrNotAllowed, id)
}

// Propose stores an agent's proposal after checking the rules in
// spec/proposals.md. It writes no entry, unless the user's approval rule
// for the agent approves it in the same transaction: then the result is
// approved, with decided_by rule:<id> and the written entry.
func (s *Service) Propose(ctx context.Context, caller identity.Caller, in Input) (store.Proposal, error) {
	if err := validateInput(in); err != nil {
		return store.Proposal{}, err
	}
	if in.Draft != nil {
		d := *in.Draft // the caller's draft stays untouched
		in.Draft = &d
	}
	var out store.Proposal
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		a, err := resolve.Authorize(ctx, tx, s.owners, caller, s.Now())
		if err != nil {
			return err
		}
		var target profile.Entry
		if in.Kind != store.ProposeCreate {
			target, err = tx.GetEntry(ctx, a.OwnerID, in.TargetEntryID)
			if errors.Is(err, store.ErrNotFound) || (err == nil && !a.Visible(target, caller.WorkspaceID)) {
				return notVisible(in.TargetEntryID)
			}
			if err != nil {
				return err
			}
			if in.TargetVersion > target.Version {
				return fmt.Errorf("%w: target_version %d is newer than the entry", ErrInvalid, in.TargetVersion)
			}
			if in.Draft != nil && in.Draft.Sensitivity == "" {
				// An omitted sensitivity keeps the entry's own, so a
				// suggestion can never lower a restricted entry by accident.
				in.Draft.Sensitivity = target.Sensitivity
			}
			if in.Kind == store.ProposeUpdate && !scopeAllowed(in.Draft.Scope, a.AgentID, caller.WorkspaceID) && in.Draft.Scope != target.Scope {
				return fmt.Errorf("%w: you may not move an entry to scope %s", ErrNotAllowed, in.Draft.Scope)
			}
		} else if !scopeAllowed(in.Draft.Scope, a.AgentID, caller.WorkspaceID) {
			return fmt.Errorf("%w: you may propose entries for the user, your own agent scope or your current workspace, not %s",
				ErrNotAllowed, in.Draft.Scope)
		}
		if in.Draft != nil && in.Draft.Sensitivity == "" {
			in.Draft.Sensitivity = profile.SensitivityNormal // as for REST writes
		}
		if in.Draft != nil {
			if err := in.Draft.Entry(SourcePrefix + a.AgentID).ValidateContent(); err != nil {
				return fmt.Errorf("%w: %v", ErrInvalid, err)
			}
		}
		n, err := tx.CountPending(ctx, a.OwnerID, a.AgentID)
		if err != nil {
			return err
		}
		if n >= MaxPendingPerAgent && !supersedes(ctx, tx, a.OwnerID, a.AgentID, in.TargetEntryID) {
			return fmt.Errorf("%w: %d are waiting for the user", ErrTooMany, n)
		}
		out, err = tx.CreateProposal(ctx, a.OwnerID, store.Proposal{AgentID: a.AgentID, KeyID: a.Key.ID, Kind: in.Kind,
			TargetEntryID: in.TargetEntryID, TargetVersion: in.TargetVersion, Draft: in.Draft, Reason: in.Reason})
		if err != nil {
			return err
		}
		out, err = s.applyRule(ctx, tx, out, target)
		return err
	})
	if err != nil {
		return store.Proposal{}, fmt.Errorf("propose: %w", err)
	}
	return out, nil
}

// applyRule approves p, just stored as pending, when the agent's active
// rule matches it (spec/proposals.md, Applying a rule). Otherwise, and
// when the write fails, p stays pending and is returned unchanged: a rule
// never turns a valid proposal into an error. target is the entry an
// update names, as read in this transaction.
func (s *Service) applyRule(ctx context.Context, tx store.Tx, p store.Proposal, target profile.Entry) (store.Proposal, error) {
	r, err := tx.CurrentRule(ctx, p.OwnerID, p.AgentID)
	if err != nil {
		return p, err
	}
	now := s.Now()
	if r == nil || !ruleMatches(*r, p, target, now) {
		return p, nil
	}
	used, err := tx.RuleUsage(ctx, p.OwnerID, r.ID, now.Add(-24*time.Hour))
	if err != nil {
		return p, err
	}
	if used.Approved >= r.DailyCap {
		return p, nil
	}
	var approved store.Proposal
	err = tx.Savepoint(ctx, func(tx store.Tx) error {
		source := SourcePrefix + p.AgentID
		var written profile.Entry
		var err error
		if p.Kind == store.ProposeCreate {
			written, err = tx.CreateEntry(ctx, p.OwnerID, p.Draft.Entry(source))
		} else {
			written, err = tx.UpdateEntry(ctx, p.OwnerID, target.ID, p.TargetVersion, p.Draft.Entry(source))
		}
		if err != nil {
			return err
		}
		approved, err = tx.SetProposalStatus(ctx, p.OwnerID, p.ID, store.ProposalApproved, r.DecidedBy(),
			written.ID, written.Version, store.ProposalPending)
		return err
	})
	if err != nil {
		return p, nil // the write failed: the user decides
	}
	return approved, nil
}

// ruleMatches is condition 2 of "Applying a rule" without the cap. p's
// draft already has its sensitivity default.
func ruleMatches(r rules.Rule, p store.Proposal, target profile.Entry, now time.Time) bool {
	if !r.Active(now) || r.AgentID != p.AgentID || p.Draft == nil ||
		!slices.Contains(r.Kinds, rules.Kind(p.Kind)) ||
		!r.Covers(p.Draft.Category, p.Draft.Scope, p.Draft.Sensitivity) {
		return false
	}
	if p.Kind == store.ProposeUpdate {
		return !target.Deleted() && target.Version == p.TargetVersion &&
			r.Covers(target.Category, target.Scope, target.Sensitivity)
	}
	return true
}

// supersedes reports whether a new proposal for target replaces a pending
// one of the same agent, so it does not add to the pending count.
func supersedes(ctx context.Context, tx store.Tx, ownerID, agentID, target string) bool {
	if target == "" {
		return false
	}
	ps, err := tx.ListProposals(ctx, ownerID, store.ProposalFilter{Status: store.ProposalPending, AgentID: agentID})
	if err != nil {
		return false
	}
	for _, p := range ps {
		if p.TargetEntryID == target {
			return true
		}
	}
	return false
}

func validateInput(in Input) error {
	var p []string
	switch in.Kind {
	case store.ProposeCreate:
		if in.TargetEntryID != "" || in.TargetVersion != 0 {
			p = append(p, "create takes no target")
		}
	case store.ProposeUpdate, store.ProposeDelete:
		if in.TargetEntryID == "" || in.TargetVersion < 1 {
			p = append(p, "update and delete need target_entry_id and target_version (the version you saw)")
		}
	default:
		p = append(p, fmt.Sprintf("kind %q must be create, update or delete", in.Kind))
	}
	if (in.Kind == store.ProposeDelete) != (in.Draft == nil) && in.Kind != "" {
		if in.Kind == store.ProposeDelete {
			p = append(p, "delete takes no entry")
		} else {
			p = append(p, "create and update need an entry")
		}
	}
	if strings.TrimSpace(in.Reason) == "" {
		p = append(p, "reason is required")
	} else if n := utf8.RuneCountInString(in.Reason); n > MaxReasonLen {
		p = append(p, fmt.Sprintf("reason is %d characters, maximum is %d", n, MaxReasonLen))
	}
	if len(p) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(p, "; "))
	}
	return nil
}

// scopeAllowed: user, the agent's own scope, or the caller's workspace.
func scopeAllowed(sc profile.Scope, agentID, workspaceID string) bool {
	switch sc.Kind {
	case profile.ScopeUser:
		return true
	case profile.ScopeAgent:
		return sc.ID == agentID
	case profile.ScopeWorkspace:
		return workspaceID != "" && sc.ID == workspaceID
	}
	return false
}

// userEditable is the set of scopes the user may write in local mode.
func userEditable(sc profile.Scope) bool {
	switch sc.Kind {
	case profile.ScopeUser, profile.ScopeWorkspace, profile.ScopeAgent:
		return true
	}
	return false
}

// Approve writes the proposal's entry (or the user's edited draft) with
// agent_proposal provenance and marks the proposal approved, in one
// transaction. If the target changed since the agent saw it and rebase is
// false, the proposal becomes stale and ErrStale is returned.
func (s *Service) Approve(ctx context.Context, id string, edited *store.EntryDraft, rebase bool) (store.Proposal, profile.Entry, error) {
	var (
		p       store.Proposal
		written profile.Entry
		stale   bool
	)
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		var err error
		if p, err = tx.GetProposal(ctx, s.ownerID, id); err != nil {
			return err
		}
		if p.Status != store.ProposalPending && p.Status != store.ProposalStale {
			return fmt.Errorf("%w: proposal %s is %s", store.ErrInvalidState, id, p.Status)
		}
		draft := p.Draft
		if edited != nil {
			if p.Kind == store.ProposeDelete {
				return fmt.Errorf("%w: a delete proposal has no entry to edit", ErrInvalid)
			}
			draft = edited
		}
		source := SourcePrefix + p.AgentID
		if draft != nil && !userEditable(draft.Scope) {
			return fmt.Errorf("%w: scope %s cannot be edited in local mode", ErrInvalid, draft.Scope)
		}

		switch p.Kind {
		case store.ProposeCreate:
			if written, err = tx.CreateEntry(ctx, s.ownerID, draft.Entry(source)); err != nil {
				return err
			}
		default:
			cur, err := tx.GetEntry(ctx, s.ownerID, p.TargetEntryID)
			if err != nil {
				return err
			}
			if cur.Deleted() {
				return fmt.Errorf("%w: the entry was deleted since the agent proposed this", store.ErrInvalidState)
			}
			if cur.Version != p.TargetVersion && !rebase {
				if p.Status == store.ProposalPending {
					if p, err = tx.SetProposalStatus(ctx, s.ownerID, id, store.ProposalStale, "", "", 0, store.ProposalPending); err != nil {
						return err
					}
				}
				stale = true
				return nil // commit the stale mark
			}
			if p.Kind == store.ProposeUpdate {
				written, err = tx.UpdateEntry(ctx, s.ownerID, cur.ID, cur.Version, draft.Entry(source))
			} else {
				written, err = tx.DeleteEntry(ctx, s.ownerID, cur.ID, cur.Version)
			}
			if err != nil {
				return err
			}
		}
		p, err = tx.SetProposalStatus(ctx, s.ownerID, id, store.ProposalApproved, store.DecidedByUser, written.ID, written.Version,
			store.ProposalPending, store.ProposalStale)
		return err
	})
	if err != nil {
		return store.Proposal{}, profile.Entry{}, fmt.Errorf("approve proposal: %w", err)
	}
	if stale {
		return p, profile.Entry{}, fmt.Errorf("approve proposal: %w (now version %d, the agent saw %d)", ErrStale,
			s.currentVersion(ctx, p.TargetEntryID), p.TargetVersion)
	}
	return p, written, nil
}

func (s *Service) currentVersion(ctx context.Context, id string) int {
	e, err := s.store.GetEntry(ctx, s.ownerID, id)
	if err != nil {
		return 0
	}
	return e.Version
}

// Reject marks a pending or stale proposal rejected; nothing is written.
func (s *Service) Reject(ctx context.Context, id string) (store.Proposal, error) {
	var p store.Proposal
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		var err error
		p, err = tx.SetProposalStatus(ctx, s.ownerID, id, store.ProposalRejected, store.DecidedByUser, "", 0, store.ProposalPending, store.ProposalStale)
		return err
	})
	return p, err
}

// Undo reverses the change an approval rule made (spec/proposals.md,
// Undo): an update gets a new version with the content before it, a
// created entry is deleted, both as the user's own write. The proposal
// becomes undone and keeps decided_by, decided_at and the result entry.
// Only rule approvals can be undone (ErrInvalidState otherwise), and only
// while the entry is still as the rule wrote it (ErrStale otherwise).
func (s *Service) Undo(ctx context.Context, id string) (store.Proposal, profile.Entry, error) {
	var (
		p       store.Proposal
		written profile.Entry
	)
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		var err error
		if p, err = tx.GetProposal(ctx, s.ownerID, id); err != nil {
			return err
		}
		switch {
		case p.Status == store.ProposalUndone:
			return fmt.Errorf("%w: proposal %s is already undone", store.ErrInvalidState, id)
		case p.Status != store.ProposalApproved:
			return fmt.Errorf("%w: proposal %s is %s; only approved ones can be undone", store.ErrInvalidState, id, p.Status)
		case !strings.HasPrefix(p.DecidedBy, "rule:"):
			return fmt.Errorf("%w: you approved proposal %s yourself; edit the entry instead", store.ErrInvalidState, id)
		}
		cur, err := tx.GetEntry(ctx, s.ownerID, p.ResultEntryID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err != nil || cur.Deleted() || cur.Version != p.ResultVersion {
			return undoStale{}
		}
		if p.Kind == store.ProposeCreate {
			written, err = tx.DeleteEntry(ctx, s.ownerID, cur.ID, cur.Version)
		} else {
			var prev profile.Entry
			if prev, err = tx.GetEntryVersion(ctx, s.ownerID, cur.ID, cur.Version-1); err != nil {
				return err
			}
			prev.Source = profile.SourceUser
			written, err = tx.UpdateEntry(ctx, s.ownerID, cur.ID, cur.Version, prev)
		}
		if err != nil {
			return err
		}
		p, err = tx.SetProposalStatus(ctx, s.ownerID, id, store.ProposalUndone, "", "", 0, store.ProposalApproved)
		return err
	})
	if err != nil {
		return store.Proposal{}, profile.Entry{}, fmt.Errorf("undo proposal: %w", err)
	}
	return p, written, nil
}

// undoStale is ErrStale with a message that fits undo.
type undoStale struct{}

func (undoStale) Error() string {
	return "the entry changed after the rule saved it, so nothing was undone"
}
func (undoStale) Is(target error) bool { return target == ErrStale }

// Detail is a proposal with the target as the agent saw it (Base) and as
// it is now (Current), for the diff (spec/proposals.md).
type Detail struct {
	Proposal store.Proposal `json:"proposal"`
	Base     *profile.Entry `json:"base"`
	Current  *profile.Entry `json:"current"`
}

// Get returns a proposal with its diff bases.
func (s *Service) Get(ctx context.Context, id string) (Detail, error) {
	p, err := s.store.GetProposal(ctx, s.ownerID, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Proposal: p}
	if p.TargetEntryID != "" {
		if b, err := s.store.GetEntryVersion(ctx, s.ownerID, p.TargetEntryID, p.TargetVersion); err == nil {
			d.Base = &b
		}
		if c, err := s.store.GetEntry(ctx, s.ownerID, p.TargetEntryID); err == nil {
			d.Current = &c
		}
	}
	return d, nil
}

// List returns proposals newest first.
func (s *Service) List(ctx context.Context, f store.ProposalFilter) ([]store.Proposal, error) {
	return s.store.ListProposals(ctx, s.ownerID, f)
}
