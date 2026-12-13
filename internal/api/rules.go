package api

import (
	"net/http"

	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/rules"
)

// Approval rules (ADR-0019, spec/proposals.md). Only the owner reaches
// these routes: the admin token in local mode, the user's session in
// shared mode; agents never do.

func (h *Handler) listRules(w http.ResponseWriter, r *http.Request) {
	agent := r.URL.Query().Get("agent")
	if agent != "" && !profile.ValidID(agent) {
		writeError(w, http.StatusBadRequest, "invalid", "agent must be an agent id")
		return
	}
	rs, err := h.consent(r).Rules(r.Context(), agent)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rs})
}

func (h *Handler) createRule(w http.ResponseWriter, r *http.Request) {
	var in rules.Input
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := h.consent(r).SetRule(r.Context(), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (h *Handler) revokeRule(w http.ResponseWriter, r *http.Request) {
	v, err := h.consent(r).RevokeRule(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
