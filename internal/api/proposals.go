package api

import (
	"errors"
	"net/http"

	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/store"
)

// ---- proposals (spec/proposals.md, ADR-0011)

func (h *Handler) listProposals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	st := store.ProposalStatus(q.Get("status"))
	switch st {
	case "", store.ProposalPending, store.ProposalApproved, store.ProposalRejected, store.ProposalSuperseded, store.ProposalStale, store.ProposalUndone:
	default:
		writeError(w, http.StatusBadRequest, "invalid", "status must be pending, approved, rejected, superseded, stale or undone")
		return
	}
	ps, err := h.proposals(r).List(r.Context(), store.ProposalFilter{Status: st, AgentID: q.Get("agent")})
	if err != nil {
		writeErr(w, err)
		return
	}
	if ps == nil {
		ps = []store.Proposal{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": ps})
}

func (h *Handler) getProposal(w http.ResponseWriter, r *http.Request) {
	d, err := h.proposals(r).Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// approveInput is the optional approve body: the user's edited draft and
// whether to apply onto the current version of a changed target.
type approveInput struct {
	Draft  *EntryInput `json:"draft,omitempty"`
	Rebase bool        `json:"rebase,omitempty"`
}

func (h *Handler) approveProposal(w http.ResponseWriter, r *http.Request) {
	var in approveInput
	if err := decodeOptional(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	var edited *store.EntryDraft
	if in.Draft != nil {
		if in.Draft.Version != 0 {
			writeError(w, http.StatusBadRequest, "invalid", "draft.version must not be set; use rebase to apply onto the current version")
			return
		}
		e, err := in.Draft.toEntry()
		if err != nil {
			writeErr(w, err)
			return
		}
		edited = &store.EntryDraft{Scope: e.Scope, Category: e.Category, Key: e.Key, Value: e.Value,
			Schema: e.Schema, Sensitivity: e.Sensitivity}
	}
	p, e, err := h.proposals(r).Approve(r.Context(), r.PathValue("id"), edited, in.Rebase)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p, "entry": e})
}

func (h *Handler) rejectProposal(w http.ResponseWriter, r *http.Request) {
	p, err := h.proposals(r).Reject(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) undoProposal(w http.ResponseWriter, r *http.Request) {
	p, e, err := h.proposals(r).Undo(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p, "entry": e})
}

// proposalErr maps proposal service errors; see writeErr.
func proposalErr(err error) (int, string, bool) {
	switch {
	case errors.Is(err, proposals.ErrStale):
		return http.StatusConflict, "stale", true
	case errors.Is(err, proposals.ErrInvalid):
		return http.StatusBadRequest, "invalid", true
	}
	return 0, "", false
}
