package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/vibed-project/StewarD/internal/contracts"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

// PurposeCheck is the purpose recorded for check_outcome (ADR-0012).
const PurposeCheck = "check_outcome"

// OutcomeNotCheckable is returned for an expectation without a check rule.
const OutcomeNotCheckable = "not_checkable"

// CheckResult is what check_outcome returns (spec/mcp.md).
type CheckResult struct {
	Outcome       string           `json:"outcome"` // pass, fail or not_checkable
	Errors        []string         `json:"errors,omitempty"`
	ErrorCount    *int             `json:"error_count,omitempty"`
	Expectation   *ledger.EntryRef `json:"expectation,omitempty"`
	AccessEventID string           `json:"access_event_id,omitempty"`
	Message       string           `json:"message"`
}

// CheckOutcome checks result against a typed expectation the caller can
// see under its grant, and records the outcome (never the result) as one
// check event, in one transaction (ADR-0012, spec/templates.md).
//
// A caller without an approved key and active grant, or an entry it cannot
// see, gets an ErrNotAllowed error that reveals nothing about the entry. A
// malformed result is ErrInvalidRequest. Neither records anything, and
// neither does a not_checkable outcome.
func (s *Service) CheckOutcome(ctx context.Context, caller identity.Caller, expectationID string, result json.RawMessage) (CheckResult, error) {
	if err := caller.Validate(); err != nil {
		return CheckResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if expectationID == "" {
		return CheckResult{}, fmt.Errorf("%w: expectation_id is required", ErrInvalidRequest)
	}
	var out CheckResult
	err := s.store.InTx(ctx, func(tx store.Tx) error {
		a, err := Authorize(ctx, tx, s.owners, caller, s.Now())
		if err != nil {
			return err
		}
		e, err := s.owners.entry(ctx, tx, a.OwnerID, expectationID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !a.Visible(e, caller.WorkspaceID)) {
			return fmt.Errorf("%w: no entry %q that you can see", ErrNotAllowed, expectationID)
		}
		if err != nil {
			return err
		}
		o, err := contracts.Check(string(e.Category), e.Schema, e.Value.Data, result)
		switch {
		case errors.Is(err, contracts.ErrNotCheckable):
			out = CheckResult{Outcome: OutcomeNotCheckable,
				Message: "This entry has no machine-checkable form (free text, or not an expectation). Check it yourself against its text. Nothing was recorded."}
			return nil
		case errors.Is(err, contracts.ErrInvalid):
			return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
		case err != nil:
			return err
		}

		ref := ledger.EntryRef{ID: e.ID, Version: e.Version}
		gid := a.Grant.ID
		count := o.ErrorCount
		draft := ledger.Draft{
			OwnerID: a.OwnerID, AgentID: a.AgentID, IdentityVerified: true,
			Client: a.Caller.Client, SessionID: a.Caller.SessionID, WorkspaceID: caller.WorkspaceID,
			Purpose: PurposeCheck, Entries: []ledger.EntryRef{ref}, GrantID: &gid, KeyID: a.Key.ID,
			Kind: ledger.KindCheck, Outcome: ledger.OutcomeFail, ErrorCount: &count,
		}
		out = CheckResult{Outcome: string(ledger.OutcomeFail), Errors: o.Errors, ErrorCount: &count, Expectation: &ref,
			Message: "The result does not meet the expectation. The outcome (not your result) is recorded for the user."}
		if o.Pass {
			draft.Outcome = ledger.OutcomePass
			out.Outcome, out.Errors = string(ledger.OutcomePass), nil
			out.Message = "The result meets the expectation. The outcome (not your result) is recorded for the user."
		}
		if err := tx.TouchKey(ctx, a.OwnerID, a.Key.ID, a.Caller.Client); err != nil {
			return err
		}
		ev, err := tx.AppendEvent(ctx, draft)
		if err != nil {
			return err
		}
		out.AccessEventID = ev.ID
		return nil
	})
	if err != nil {
		return CheckResult{}, fmt.Errorf("check outcome: %w", err)
	}
	return out, nil
}
