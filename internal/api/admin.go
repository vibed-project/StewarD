package api

import (
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/store"
)

// CookieName is the UI session cookie; its value is the admin token (ADR-0008).
const CookieName = "steward_admin"

// authorized reports whether r carries the admin token as a bearer token
// or in the cookie. Comparison is constant time.
func (h *Handler) authorized(r *http.Request) bool {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && h.tokenOK(strings.TrimSpace(tok)) {
		return true
	}
	c, err := r.Cookie(CookieName)
	return err == nil && h.tokenOK(c.Value)
}

func (h *Handler) tokenOK(tok string) bool {
	return h.token != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(h.token)) == 1
}

// requireAdmin wraps every /v1 route except POST /v1/session.
func (h *Handler) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/session" {
			next.ServeHTTP(w, r)
			return
		}
		if !h.authorized(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="stewardd"`)
			writeError(w, http.StatusUnauthorized, "unauthorized",
				"the admin token is required; open the UI with `stewardd ui` or send Authorization: Bearer <token>")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- session

func (h *Handler) createSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if !identity.ValidAdminToken(in.Token) || !h.tokenOK(in.Token) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "wrong admin token")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: in.Token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) deleteSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

// ---- agents and keys

func (h *Handler) listAgents(w http.ResponseWriter, r *http.Request) {
	as, err := h.consent(r).Agents(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": as})
}

func (h *Handler) issueKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AgentID string `json:"agent_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	secret, k, err := h.consent(r).IssueKey(r.Context(), in.AgentID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": secret, "client_key": k})
}

func (h *Handler) revokeAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	if err := h.consent(r).RevokeAgent(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	a, err := h.consent(r).Agent(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (h *Handler) approveKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Grant *grants.Input `json:"grant"`
	}
	if err := decodeOptional(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	k, g, err := h.consent(r).ApproveKey(r.Context(), r.PathValue("id"), in.Grant)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"client_key": k, "grant": h.consent(r).View(g)})
}

func (h *Handler) revokeKey(w http.ResponseWriter, r *http.Request) {
	k, err := h.consent(r).RevokeKey(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, k)
}

// ---- grants

func (h *Handler) listGrants(w http.ResponseWriter, r *http.Request) {
	incl, err := boolParam(r, "include_inactive")
	if err != nil {
		writeErr(w, err)
		return
	}
	gs, err := h.store.ListGrants(r.Context(), h.owner(r), r.URL.Query().Get("agent"))
	if err != nil {
		writeErr(w, err)
		return
	}
	out := []consent.GrantView{}
	for _, g := range gs {
		if v := h.consent(r).View(g); v.Active || incl {
			out = append(out, v)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": out})
}

func (h *Handler) createGrant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AgentID string `json:"agent_id"`
		grants.Input
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	g, err := h.consent(r).SetGrant(r.Context(), in.AgentID, in.Input)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, h.consent(r).View(g))
}

func (h *Handler) revokeGrant(w http.ResponseWriter, r *http.Request) {
	g, err := h.consent(r).RevokeGrant(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h.consent(r).View(g))
}

// ---- access requests

func (h *Handler) listRequests(w http.ResponseWriter, r *http.Request) {
	st := store.RequestStatus(r.URL.Query().Get("status"))
	switch st {
	case "", store.RequestOpen, store.RequestApproved, store.RequestRejected, store.RequestSuperseded:
	default:
		writeError(w, http.StatusBadRequest, "invalid", "status must be open, approved, rejected or superseded")
		return
	}
	rs, err := h.store.ListRequests(r.Context(), h.owner(r), st)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": rs})
}

func (h *Handler) approveRequest(w http.ResponseWriter, r *http.Request) {
	req, g, err := h.consent(r).ApproveRequest(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"request": req, "grant": h.consent(r).View(g)})
}

func (h *Handler) rejectRequest(w http.ResponseWriter, r *http.Request) {
	req, err := h.consent(r).RejectRequest(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

// decodeOptional is decode for bodies that may be empty.
func decodeOptional(r *http.Request, v any) error {
	if r.ContentLength == 0 {
		return nil
	}
	if r.ContentLength < 0 { // unknown length: peek
		b, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
		if err != nil {
			return &apiError{http.StatusBadRequest, "invalid", "cannot read body"}
		}
		if len(strings.TrimSpace(string(b))) == 0 {
			return nil
		}
		r.Body = io.NopCloser(strings.NewReader(string(b)))
	}
	return decode(r, v)
}

var errNoToken = errors.New("api: an admin token is required")
