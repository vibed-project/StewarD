package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vibed-project/StewarD/internal/profile"
)

// ProposalKind is what a proposal asks for (spec/proposals.md).
type ProposalKind string

const (
	ProposeCreate ProposalKind = "create"
	ProposeUpdate ProposalKind = "update"
	ProposeDelete ProposalKind = "delete"
)

// ProposalStatus is a proposal's state.
type ProposalStatus string

const (
	ProposalPending    ProposalStatus = "pending"
	ProposalApproved   ProposalStatus = "approved"
	ProposalRejected   ProposalStatus = "rejected"
	ProposalSuperseded ProposalStatus = "superseded"
	ProposalStale      ProposalStatus = "stale"
	// ProposalUndone: approved by a rule, then undone (ADR-0019).
	ProposalUndone ProposalStatus = "undone"
)

// DecidedByUser is a proposal's decided_by when the user decided it; a
// rule's approvals carry rule:<id> (rules.Rule.DecidedBy).
const DecidedByUser = "user"

// EntryDraft is the entry content a proposal carries; it has the shape of
// a REST entry write.
type EntryDraft struct {
	Scope       profile.Scope       `json:"scope"`
	Category    profile.Category    `json:"category"`
	Key         string              `json:"key,omitempty"`
	Value       profile.Value       `json:"value"`
	Schema      json.RawMessage     `json:"schema,omitempty"`
	Sensitivity profile.Sensitivity `json:"sensitivity"`
}

// Entry returns the draft as an entry with the given source.
func (d EntryDraft) Entry(source string) profile.Entry {
	return profile.Entry{Scope: d.Scope, Category: d.Category, Key: d.Key, Value: d.Value, Schema: d.Schema,
		Sensitivity: d.Sensitivity, Source: source}
}

// Proposal is an agent's suggested change awaiting the user (ADR-0011).
type Proposal struct {
	ID            string         `json:"id"`
	OwnerID       string         `json:"-"`
	AgentID       string         `json:"agent_id"`
	KeyID         string         `json:"key_id"`
	Kind          ProposalKind   `json:"kind"`
	TargetEntryID string         `json:"target_entry_id,omitempty"`
	TargetVersion int            `json:"target_version,omitempty"`
	Draft         *EntryDraft    `json:"draft,omitempty"`
	Reason        string         `json:"reason"`
	Status        ProposalStatus `json:"status"`
	CreatedAt     time.Time      `json:"created_at"`
	DecidedAt     *time.Time     `json:"decided_at,omitempty"`
	ResultEntryID string         `json:"result_entry_id,omitempty"`
	ResultVersion int            `json:"result_version,omitempty"`
	// DecidedBy is user or rule:<id>; empty while undecided and on
	// proposals decided before M7.
	DecidedBy string `json:"decided_by,omitempty"`
}

// ProposalFilter narrows ListProposals. Zero fields do not filter.
type ProposalFilter struct {
	Status  ProposalStatus
	AgentID string
}

// ProposalReader reads proposals.
type ProposalReader interface {
	GetProposal(ctx context.Context, ownerID, id string) (Proposal, error)
	// ListProposals returns proposals newest first.
	ListProposals(ctx context.Context, ownerID string, f ProposalFilter) ([]Proposal, error)
	// CountPending counts the agent's pending proposals.
	CountPending(ctx context.Context, ownerID, agentID string) (int, error)
}

// ProposalWriter changes proposals.
type ProposalWriter interface {
	// CreateProposal stores p as pending with a new id and created_at. A
	// pending or stale proposal of the same agent for the same target is
	// marked superseded in the same transaction.
	CreateProposal(ctx context.Context, ownerID string, p Proposal) (Proposal, error)
	// SetProposalStatus moves a proposal from one of the from states to
	// to; for approved it records the resulting entry id and version.
	// Other states give ErrInvalidState. A non-empty decidedBy is stored
	// as decided_by; empty keeps the one there.
	SetProposalStatus(ctx context.Context, ownerID, id string, to ProposalStatus, decidedBy, resultID string, resultVersion int, from ...ProposalStatus) (Proposal, error)
}
