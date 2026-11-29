// Package api is StewarD's REST API for the web UI and admin tools. It is
// documented in spec/openapi.yaml; every change here changes that file.
//
// M1 has no authentication: the API is served on loopback only and refuses
// requests that a web page in the user's browser could forge (see guard).
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// MaxBodyBytes caps request bodies.
const MaxBodyBytes = 64 << 10

// Handler serves /v1/... for one owner.
type Handler struct {
	store   store.Store
	ownerID string
	mux     *http.ServeMux
}

// New returns the REST handler for ownerID. Wrap it with Guard before
// serving it.
func New(st store.Store, ownerID string) *Handler {
	h := &Handler{store: st, ownerID: ownerID, mux: http.NewServeMux()}
	h.mux.HandleFunc("GET /v1/entries", h.listEntries)
	h.mux.HandleFunc("POST /v1/entries", h.createEntry)
	h.mux.HandleFunc("GET /v1/entries/{id}", h.getEntry)
	h.mux.HandleFunc("GET /v1/entries/{id}/versions/{version}", h.getEntryVersion)
	h.mux.HandleFunc("PUT /v1/entries/{id}", h.updateEntry)
	h.mux.HandleFunc("DELETE /v1/entries/{id}", h.deleteEntry)
	h.mux.HandleFunc("GET /v1/ledger", h.listLedger)
	h.mux.HandleFunc("GET /v1/ledger/verify", h.verifyLedger)
	h.mux.HandleFunc("GET /v1/agents", h.listAgents)
	h.mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

// ---- entries

// EntryInput is the writable part of an entry (POST and PUT bodies).
type EntryInput struct {
	Scope       string              `json:"scope"`
	Category    profile.Category    `json:"category"`
	Key         string              `json:"key,omitempty"`
	Value       profile.Value       `json:"value"`
	Sensitivity profile.Sensitivity `json:"sensitivity,omitempty"` // default normal
	// Version is required on PUT: the version being replaced.
	Version int `json:"version,omitempty"`
}

// editable reports whether M1 lets the user write this scope (org and team
// scopes are managed by the shared service, M4).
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
			fmt.Sprintf("scope %q cannot be edited in local mode; org and team scopes arrive with the shared service", in.Scope)}
	}
	if in.Sensitivity == "" {
		in.Sensitivity = profile.SensitivityNormal
	}
	return profile.Entry{Scope: scope, Category: in.Category, Key: in.Key, Value: in.Value,
		Sensitivity: in.Sensitivity, Source: profile.SourceUser}, nil
}

func (h *Handler) listEntries(w http.ResponseWriter, r *http.Request) {
	incl, err := boolParam(r, "include_deleted")
	if err != nil {
		writeErr(w, err)
		return
	}
	es, err := h.store.ListEntries(r.Context(), h.ownerID, store.ListOptions{IncludeDeleted: incl})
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
	out, err := h.store.CreateEntry(r.Context(), h.ownerID, e)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Location", "/v1/entries/"+out.ID)
	writeJSON(w, http.StatusCreated, out)
}

func (h *Handler) getEntry(w http.ResponseWriter, r *http.Request) {
	e, err := h.store.GetEntry(r.Context(), h.ownerID, r.PathValue("id"))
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
	e, err := h.store.GetEntryVersion(r.Context(), h.ownerID, r.PathValue("id"), v)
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
	cur, err := h.store.GetEntry(r.Context(), h.ownerID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !editable(cur.Scope) {
		writeError(w, http.StatusBadRequest, "scope_not_editable", fmt.Sprintf("entry is in scope %q, which cannot be edited in local mode", cur.Scope))
		return
	}
	e, err := in.toEntry()
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := h.store.UpdateEntry(r.Context(), h.ownerID, id, in.Version, e)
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
	cur, err := h.store.GetEntry(r.Context(), h.ownerID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !editable(cur.Scope) {
		writeError(w, http.StatusBadRequest, "scope_not_editable", fmt.Sprintf("entry is in scope %q, which cannot be edited in local mode", cur.Scope))
		return
	}
	out, err := h.store.DeleteEntry(r.Context(), h.ownerID, id, v)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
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
	evs, err := h.store.ListEvents(r.Context(), h.ownerID, f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (h *Handler) verifyLedger(w http.ResponseWriter, r *http.Request) {
	evs, err := h.store.ListEvents(r.Context(), h.ownerID, store.LedgerFilter{})
	if err != nil {
		writeErr(w, err)
		return
	}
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
	writeJSON(w, http.StatusOK, ledger.Verify(evs, expected))
}

// Agent summarizes one agent id seen in the ledger. Agent ids are
// self-reported in M1 (ADR-0005).
type Agent struct {
	AgentID          string    `json:"agent_id"`
	Clients          []string  `json:"clients"`
	Reads            int       `json:"reads"`
	FirstSeen        time.Time `json:"first_seen"`
	LastSeen         time.Time `json:"last_seen"`
	IdentityVerified bool      `json:"identity_verified"`
}

func (h *Handler) listAgents(w http.ResponseWriter, r *http.Request) {
	evs, err := h.store.ListEvents(r.Context(), h.ownerID, store.LedgerFilter{})
	if err != nil {
		writeErr(w, err)
		return
	}
	byID := map[string]*Agent{}
	clients := map[string]map[string]bool{}
	for _, e := range evs {
		a := byID[e.AgentID]
		if a == nil {
			a = &Agent{AgentID: e.AgentID, FirstSeen: e.TS, IdentityVerified: true}
			byID[e.AgentID] = a
			clients[e.AgentID] = map[string]bool{}
		}
		a.Reads++
		a.LastSeen = e.TS
		a.IdentityVerified = a.IdentityVerified && e.IdentityVerified
		if e.Client != "" {
			clients[e.AgentID][e.Client] = true
		}
	}
	out := make([]Agent, 0, len(byID))
	for id, a := range byID {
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
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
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
	switch {
	case errors.As(err, &ae):
		writeError(w, ae.status, ae.code, ae.message)
	case errors.Is(err, profile.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "entry not found")
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "version_conflict", err.Error())
	case errors.Is(err, store.ErrDuplicateKey):
		writeError(w, http.StatusConflict, "duplicate_key", "an entry with this category and key already exists in this scope")
	default:
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}
