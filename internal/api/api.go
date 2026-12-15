// Package api is StewarD's REST API for the web UI and admin tools. It is
// documented in spec/openapi.yaml; every change here changes that file.
//
// Local mode: every route needs the admin token (ADR-0008) except POST
// /v1/session, which exchanges it for the UI cookie. Shared mode: every
// route needs an OIDC session except the login routes (ADR-0014).
// Guard and GuardShared refuse requests that a web page in the user's
// browser could forge.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/erase"
	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
)

// MaxBodyBytes caps request bodies.
const MaxBodyBytes = 64 << 10

// Handler serves /v1/.... In local mode it acts for one owner behind the
// admin token; in shared mode (NewShared) for the signed-in user.
type Handler struct {
	store   store.Store
	ownerID string // local mode
	token   string // local mode
	shared  *Shared
	mux     *http.ServeMux
	handler http.Handler
}

// New returns the local-mode REST handler for ownerID, protected by
// adminToken. Wrap it with Guard before serving it.
func New(st store.Store, ownerID, adminToken string) (*Handler, error) {
	if !identity.ValidAdminToken(adminToken) {
		return nil, errNoToken
	}
	h := &Handler{store: st, ownerID: ownerID, token: adminToken, mux: http.NewServeMux()}
	h.mux.HandleFunc("POST /v1/session", h.createSession)
	h.mux.HandleFunc("DELETE /v1/session", h.deleteSession)
	h.routes()
	h.handler = h.requireAdmin(h.mux)
	return h, nil
}

// routes registers the routes both modes serve; they act on h.owner(r).
func (h *Handler) routes() {
	h.mux.HandleFunc("GET /v1/me", h.me)
	h.mux.HandleFunc("GET /v1/entries", h.listEntries)
	h.mux.HandleFunc("POST /v1/entries", h.createEntry)
	h.mux.HandleFunc("GET /v1/entries/{id}", h.getEntry)
	h.mux.HandleFunc("GET /v1/entries/{id}/versions/{version}", h.getEntryVersion)
	h.mux.HandleFunc("PUT /v1/entries/{id}", h.updateEntry)
	h.mux.HandleFunc("DELETE /v1/entries/{id}", h.deleteEntry)
	h.mux.HandleFunc("GET /v1/ledger", h.listLedger)
	h.mux.HandleFunc("GET /v1/ledger/verify", h.verifyLedger)
	h.mux.HandleFunc("POST /v1/export", h.exportOwn)
	h.mux.HandleFunc("POST /v1/import", h.importOwn)
	h.mux.HandleFunc("GET /v1/ledger/imported", h.listImported)
	h.mux.HandleFunc("GET /v1/agents", h.listAgents)
	h.mux.HandleFunc("POST /v1/agents", h.issueKey)
	h.mux.HandleFunc("POST /v1/agents/{agent_id}/revoke", h.revokeAgent)
	h.mux.HandleFunc("POST /v1/keys/{id}/approve", h.approveKey)
	h.mux.HandleFunc("POST /v1/keys/{id}/revoke", h.revokeKey)
	h.mux.HandleFunc("GET /v1/grants", h.listGrants)
	h.mux.HandleFunc("POST /v1/grants", h.createGrant)
	h.mux.HandleFunc("POST /v1/grants/{id}/revoke", h.revokeGrant)
	h.mux.HandleFunc("GET /v1/requests", h.listRequests)
	h.mux.HandleFunc("POST /v1/requests/{id}/approve", h.approveRequest)
	h.mux.HandleFunc("POST /v1/requests/{id}/reject", h.rejectRequest)
	h.mux.HandleFunc("GET /v1/proposals", h.listProposals)
	h.mux.HandleFunc("GET /v1/proposals/{id}", h.getProposal)
	h.mux.HandleFunc("POST /v1/proposals/{id}/approve", h.approveProposal)
	h.mux.HandleFunc("POST /v1/proposals/{id}/reject", h.rejectProposal)
	h.mux.HandleFunc("POST /v1/proposals/{id}/undo", h.undoProposal)
	h.mux.HandleFunc("GET /v1/rules", h.listRules)
	h.mux.HandleFunc("POST /v1/rules", h.createRule)
	h.mux.HandleFunc("DELETE /v1/rules/{id}", h.revokeRule)
	h.mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
}

// owner is whose data a request acts on: the local owner, or the
// signed-in user. No route takes an owner id.
func (h *Handler) owner(r *http.Request) string {
	if h.shared != nil {
		return userOf(r).OwnerID
	}
	return h.ownerID
}

func (h *Handler) consent(r *http.Request) *consent.Service { return consent.New(h.store, h.owner(r)) }

func (h *Handler) proposals(r *http.Request) *proposals.Service {
	return proposals.New(h.store, h.owner(r))
}

// ModeHeader names the server mode on every /v1 response, 401s included,
// so the web UI can offer the right sign-in before it has a session.
const ModeHeader = "X-Steward-Mode"

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mode := "local"
	if h.shared != nil {
		mode = "shared"
	}
	w.Header().Set(ModeHeader, mode)
	h.handler.ServeHTTP(w, r)
}

// ---- entries

// EntryInput is the writable part of an entry (POST and PUT bodies).
type EntryInput struct {
	Scope       string              `json:"scope"`
	Category    profile.Category    `json:"category"`
	Key         string              `json:"key,omitempty"`
	Value       profile.Value       `json:"value"`
	Schema      json.RawMessage     `json:"schema,omitempty"`      // typed entries (ADR-0009)
	Sensitivity profile.Sensitivity `json:"sensitivity,omitempty"` // default normal
	// Version is required on PUT: the version being replaced.
	Version int `json:"version,omitempty"`
}

// editable reports whether /v1/entries writes this scope. Org and team
// scopes are written through /v1/org and /v1/teams in shared mode, and
// not at all in local mode.
func editable(s profile.Scope) bool {
	switch s.Kind {
	case profile.ScopeUser, profile.ScopeWorkspace, profile.ScopeAgent:
		return true
	}
	return false
}

func (in EntryInput) toEntry() (profile.Entry, error) {
	scope, err := profile.ParseScope(in.Scope)
	if err != nil {
		return profile.Entry{}, &apiError{http.StatusBadRequest, "invalid", err.Error()}
	}
	if !editable(scope) {
		return profile.Entry{}, &apiError{http.StatusBadRequest, "scope_not_editable",
			fmt.Sprintf("scope %q cannot be written here; org and team entries are managed in shared mode through /v1/org/entries and /v1/teams/{team}/entries", in.Scope)}
	}
	return in.entry(scope), nil
}

// entry is the entry the input describes in scope, written by a user.
func (in EntryInput) entry(scope profile.Scope) profile.Entry {
	if in.Sensitivity == "" {
		in.Sensitivity = profile.SensitivityNormal
	}
	return profile.Entry{Scope: scope, Category: in.Category, Key: in.Key, Value: in.Value, Schema: in.Schema,
		Sensitivity: in.Sensitivity, Source: profile.SourceUser}
}

func (h *Handler) listEntries(w http.ResponseWriter, r *http.Request) {
	incl, err := boolParam(r, "include_deleted")
	if err != nil {
		writeErr(w, err)
		return
	}
	es, err := h.store.ListEntries(r.Context(), h.owner(r), store.ListOptions{IncludeDeleted: incl})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": es})
}

func (h *Handler) createEntry(w http.ResponseWriter, r *http.Request) {
	var in EntryInput
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version != 0 {
		writeError(w, http.StatusBadRequest, "invalid", "version must not be set on create")
		return
	}
	e, err := in.toEntry()
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := h.store.CreateEntry(r.Context(), h.owner(r), e)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Location", "/v1/entries/"+out.ID)
	writeJSON(w, http.StatusCreated, out)
}

func (h *Handler) getEntry(w http.ResponseWriter, r *http.Request) {
	e, err := h.store.GetEntry(r.Context(), h.owner(r), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (h *Handler) getEntryVersion(w http.ResponseWriter, r *http.Request) {
	v, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || v < 1 {
		writeError(w, http.StatusBadRequest, "invalid", "version must be a positive integer")
		return
	}
	e, err := h.store.GetEntryVersion(r.Context(), h.owner(r), r.PathValue("id"), v)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (h *Handler) updateEntry(w http.ResponseWriter, r *http.Request) {
	var in EntryInput
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version < 1 {
		writeError(w, http.StatusBadRequest, "invalid", "version (the version being replaced) is required")
		return
	}
	id := r.PathValue("id")
	// The current entry's scope must be editable too, so an org entry
	// cannot be moved into a user scope (or the reverse) in local mode.
	cur, err := h.store.GetEntry(r.Context(), h.owner(r), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !editable(cur.Scope) {
		writeError(w, http.StatusBadRequest, "scope_not_editable", fmt.Sprintf("entry is in scope %q, which cannot be written here", cur.Scope))
		return
	}
	e, err := in.toEntry()
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := h.store.UpdateEntry(r.Context(), h.owner(r), id, in.Version, e)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) deleteEntry(w http.ResponseWriter, r *http.Request) {
	v, err := strconv.Atoi(r.URL.Query().Get("version"))
	if err != nil || v < 1 {
		writeError(w, http.StatusBadRequest, "invalid", "query parameter version (the version being deleted) is required")
		return
	}
	id := r.PathValue("id")
	cur, err := h.store.GetEntry(r.Context(), h.owner(r), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !editable(cur.Scope) {
		writeError(w, http.StatusBadRequest, "scope_not_editable", fmt.Sprintf("entry is in scope %q, which cannot be written here", cur.Scope))
		return
	}
	if forget, err := boolParam(r, "forget"); err != nil || forget {
		if err != nil {
			writeErr(w, err)
			return
		}
		h.forget(w, r, erase.Forget{OwnerID: h.owner(r), EntryID: id, Version: v, Record: true, Client: ledger.ClientREST})
		return
	}
	out, err := h.store.DeleteEntry(r.Context(), h.owner(r), id, v)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// forget removes an entry for good (spec/export.md, Forget). The
// version is the entry's current one, which for a deleted entry is its
// deletion.
func (h *Handler) forget(w http.ResponseWriter, r *http.Request, f erase.Forget) {
	last, err := erase.ForgetEntry(r.Context(), h.store, f)
	scrubbed := err == nil
	if err != nil && !errors.Is(err, erase.ErrScrub) {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"forgotten": ledger.EntryRef{ID: last.ID, Version: last.Version},
		"scrubbed":  scrubbed,
	})
}

// ---- ledger

func (h *Handler) ledgerFilter(r *http.Request) (store.LedgerFilter, error) {
	q := r.URL.Query()
	f := store.LedgerFilter{AgentID: q.Get("agent"), EntryID: q.Get("entry")}
	var err error
	if f.From, err = timeParam(q.Get("from"), "from"); err != nil {
		return f, err
	}
	if f.To, err = timeParam(q.Get("to"), "to"); err != nil {
		return f, err
	}
	return f, nil
}

func (h *Handler) listLedger(w http.ResponseWriter, r *http.Request) {
	f, err := h.ledgerFilter(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	kind := r.URL.Query().Get("kind")
	switch ledger.Kind(kind) {
	case "", "read", ledger.KindCheck, ledger.KindExport, ledger.KindForget, ledger.KindImport:
	default:
		writeError(w, http.StatusBadRequest, "invalid", "kind must be read, check, export, forget or import")
		return
	}
	evs, err := h.store.ListEvents(r.Context(), h.owner(r), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != "" {
		out := evs[:0]
		for _, e := range evs {
			if e.Kind == ledger.Kind(kind) || kind == "read" && e.Kind == "" {
				out = append(out, e)
			}
		}
		evs = out
	}
	if evs == nil {
		evs = []ledger.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (h *Handler) verifyLedger(w http.ResponseWriter, r *http.Request) {
	var expected *ledger.Head
	q := r.URL.Query()
	if q.Has("head_seq") || q.Has("head_hash") {
		seq, err := strconv.ParseInt(q.Get("head_seq"), 10, 64)
		if err != nil || seq < 1 || len(q.Get("head_hash")) != 64 {
			writeError(w, http.StatusBadRequest, "invalid", "head_seq (positive integer) and head_hash (64 hex characters) must be given together")
			return
		}
		expected = &ledger.Head{Seq: seq, Hash: q.Get("head_hash")}
	}
	// The own chain, with its import records checked against the
	// imported chains (spec/export.md).
	s, err := export.VerifyStored(r.Context(), h.store, h.owner(r), expected)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.Own)
}

// ---- helpers

type apiError struct {
	status  int
	code    string
	message string
}

func (e *apiError) Error() string { return e.message }

func decode(r *http.Request, v any) error {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return &apiError{http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json"}
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, MaxBodyBytes+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &apiError{http.StatusBadRequest, "invalid", "invalid JSON body: " + err.Error()}
	}
	if dec.More() {
		return &apiError{http.StatusBadRequest, "invalid", "body must contain one JSON object"}
	}
	return nil
}

func boolParam(r *http.Request, name string) (bool, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, &apiError{http.StatusBadRequest, "invalid", fmt.Sprintf("%s must be true or false", name)}
	}
	return b, nil
}

func timeParam(v, name string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, &apiError{http.StatusBadRequest, "invalid", fmt.Sprintf("%s must be an RFC 3339 timestamp", name)}
	}
	return t, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func writeErr(w http.ResponseWriter, err error) {
	var ae *apiError
	if status, code, ok := proposalErr(err); ok {
		writeError(w, status, code, err.Error())
		return
	}
	switch {
	case errors.As(err, &ae):
		writeError(w, ae.status, ae.code, ae.message)
	case errors.Is(err, profile.ErrInvalid), errors.Is(err, grants.ErrInvalid), errors.Is(err, rules.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, store.ErrInvalidState):
		writeError(w, http.StatusConflict, "invalid_state", err.Error())
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "version_conflict", err.Error())
	case errors.Is(err, store.ErrDuplicateKey):
		writeError(w, http.StatusConflict, "duplicate_key", "an entry with this category and key already exists in this scope")
	default:
		// The caller learns nothing more; the log names what failed. A
		// request the client gave up on is not worth a line.
		if !errors.Is(err, context.Canceled) {
			slog.Error("request failed", "err", err)
		}
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}
