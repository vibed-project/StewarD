package api

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibed-project/StewarD/internal/auth"
	"github.com/vibed-project/StewarD/internal/erase"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// Shared configures the shared-mode handler (spec/shared-mode.md).
type Shared struct {
	Login *auth.Login
	// Roles maps OIDC groups to teams and roles; its team ids are the
	// teams /v1/teams/{team} knows.
	Roles identity.RoleConfig
	// Runs holds the trusted hiveD issuers; nil when none are configured
	// (ADR-0015).
	Runs *identity.RunTokens
}

// NewShared returns the shared-mode REST handler: every route acts for
// the user of the session cookie. Wrap it with GuardShared.
func NewShared(st store.Store, cfg Shared) (*Handler, error) {
	if cfg.Login == nil {
		return nil, errors.New("api: shared mode needs an OIDC login")
	}
	if err := cfg.Roles.Validate(); err != nil {
		return nil, err
	}
	h := &Handler{store: st, shared: &cfg, mux: http.NewServeMux()}
	h.mux.HandleFunc("GET /v1/auth/login", h.login)
	h.mux.HandleFunc("GET /v1/auth/callback", h.callback)
	h.mux.HandleFunc("DELETE /v1/session", h.endSession)
	h.mux.HandleFunc("GET /v1/org/entries", h.space(orgSpace, h.listSpace))
	h.mux.HandleFunc("POST /v1/org/entries", h.space(orgSpace, h.createSpace))
	h.mux.HandleFunc("GET /v1/org/entries/{id}", h.space(orgSpace, h.getSpace))
	h.mux.HandleFunc("GET /v1/org/entries/{id}/versions/{version}", h.space(orgSpace, h.getSpaceVersion))
	h.mux.HandleFunc("PUT /v1/org/entries/{id}", h.space(orgSpace, h.updateSpace))
	h.mux.HandleFunc("DELETE /v1/org/entries/{id}", h.space(orgSpace, h.deleteSpace))
	h.mux.HandleFunc("GET /v1/teams/{team}/entries", h.space(h.teamSpace, h.listSpace))
	h.mux.HandleFunc("POST /v1/teams/{team}/entries", h.space(h.teamSpace, h.createSpace))
	h.mux.HandleFunc("GET /v1/teams/{team}/entries/{id}", h.space(h.teamSpace, h.getSpace))
	h.mux.HandleFunc("GET /v1/teams/{team}/entries/{id}/versions/{version}", h.space(h.teamSpace, h.getSpaceVersion))
	h.mux.HandleFunc("PUT /v1/teams/{team}/entries/{id}", h.space(h.teamSpace, h.updateSpace))
	h.mux.HandleFunc("DELETE /v1/teams/{team}/entries/{id}", h.space(h.teamSpace, h.deleteSpace))
	h.mux.HandleFunc("POST /v1/org/export", h.space(orgSpace, h.exportSpace))
	h.mux.HandleFunc("POST /v1/teams/{team}/export", h.space(h.teamSpace, h.exportSpace))
	h.mux.HandleFunc("POST /v1/org/import", h.space(orgSpace, h.importSpace))
	h.mux.HandleFunc("POST /v1/teams/{team}/import", h.space(h.teamSpace, h.importSpace))
	h.mux.HandleFunc("POST /v1/agents/hived", h.bindHived)
	h.mux.HandleFunc("GET /v1/users", h.orgAdmin(h.listUsers))
	h.mux.HandleFunc("POST /v1/users/{owner_id}/disable", h.orgAdmin(h.setDisabled(true)))
	h.mux.HandleFunc("POST /v1/users/{owner_id}/enable", h.orgAdmin(h.setDisabled(false)))
	h.mux.HandleFunc("POST /v1/me/erase", h.eraseAccount(false))
	h.mux.HandleFunc("POST /v1/users/{owner_id}/erase", h.orgAdmin(h.eraseAccount(true)))
	h.routes()
	h.handler = h.requireSession(h.mux)
	return h, nil
}

// ---- sessions

type userKey struct{}

// userOf is the signed-in user; only shared-mode routes behind
// requireSession call it.
func userOf(r *http.Request) store.User {
	u, _ := r.Context().Value(userKey{}).(store.User)
	return u
}

func hasRole(u store.User, role string) bool { return slices.Contains(u.Roles, role) }

// requireSession wraps every /v1 route except the two login routes.
func (h *Handler) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/login" || r.URL.Path == "/v1/auth/callback" {
			next.ServeHTTP(w, r)
			return
		}
		var value string
		if c, err := r.Cookie(auth.SessionCookie); err == nil {
			value = c.Value
		}
		u, err := h.shared.Login.Sessions().Lookup(r.Context(), value)
		if errors.Is(err, auth.ErrNoSession) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "sign in first: open /v1/auth/login")
			return
		}
		if err != nil {
			slog.Error("session lookup", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	})
}

func sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: auth.SessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	to, err := h.shared.Login.Begin(r.Context())
	if err != nil {
		slog.Error("login begin", "err", err)
		loginPage(w, http.StatusInternalServerError, "StewarD could not start the sign-in. Try again later.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, to, http.StatusFound)
}

// refusals are the login error page texts per refusal code.
var refusals = map[string]string{
	"not_allowed": "Your account is not in a group that may use this StewarD. Ask your administrator.",
	"disabled":    "Your StewarD account is disabled. Ask your administrator.",
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("error") != "" {
		loginPage(w, http.StatusBadRequest, "The identity provider did not sign you in. Try again.")
		return
	}
	value, _, err := h.shared.Login.Finish(r.Context(), q.Get("code"), q.Get("state"))
	if code, ok := auth.Refusal(err); ok {
		loginPage(w, http.StatusForbidden, refusals[code])
		return
	}
	switch {
	case errors.Is(err, auth.ErrBadState), errors.Is(err, auth.ErrBadToken):
		slog.Warn("login refused", "err", err)
		loginPage(w, http.StatusBadRequest, "This sign-in expired or is not valid. Start again.")
		return
	case err != nil:
		slog.Error("login finish", "err", err)
		loginPage(w, http.StatusInternalServerError, "StewarD could not finish the sign-in. Try again later.")
		return
	}
	http.SetCookie(w, sessionCookie(value, 0))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/", http.StatusFound)
}

func (h *Handler) endSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookie); err == nil {
		if err := h.shared.Login.Sessions().End(r.Context(), c.Value); err != nil {
			writeErr(w, err)
			return
		}
	}
	http.SetCookie(w, sessionCookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

var loginTmpl = template.Must(template.New("login").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>StewarD sign-in</title></head>
<body><h1>StewarD sign-in</h1><p>{{.}}</p><p><a href="/v1/auth/login">Sign in again</a></p></body></html>
`))

func loginPage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = loginTmpl.Execute(w, msg)
}

// ---- me and users

// userView is a user as the API shows it. team_id, deprecated since M9,
// is the team when there is exactly one, else null (ADR-0023).
type userView struct {
	OwnerID     string    `json:"owner_id"`
	Name        string    `json:"name"`
	TeamIDs     []string  `json:"team_ids"`
	TeamID      *string   `json:"team_id"`
	Roles       []string  `json:"roles"`
	Disabled    bool      `json:"disabled"`
	CreatedAt   time.Time `json:"created_at"`
	LastLoginAt time.Time `json:"last_login_at"`
}

func viewUser(u store.User) userView {
	v := userView{OwnerID: u.OwnerID, Name: u.Name, TeamIDs: u.TeamIDs, Roles: u.Roles, Disabled: u.Disabled,
		CreatedAt: u.CreatedAt, LastLoginAt: u.LastLoginAt}
	if t := u.SoleTeam(); t != "" {
		v.TeamID = &t
	}
	if v.TeamIDs == nil {
		v.TeamIDs = []string{}
	}
	if v.Roles == nil {
		v.Roles = []string{}
	}
	return v
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	if h.shared == nil {
		writeJSON(w, http.StatusOK, map[string]any{"mode": "local"})
		return
	}
	teams := []string{}
	for id := range h.shared.Roles.Teams {
		teams = append(teams, id)
	}
	slices.Sort(teams)
	writeJSON(w, http.StatusOK, map[string]any{"mode": "shared", "user": viewUser(userOf(r)), "teams": teams,
		"hives": h.shared.Runs.Hives()})
}

func (h *Handler) orgAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hasRole(userOf(r), identity.RoleOrgAdmin) {
			writeError(w, http.StatusForbidden, "forbidden", "only org admins may do this")
			return
		}
		next(w, r)
	}
}

func (h *Handler) listUsers(w http.ResponseWriter, r *http.Request) {
	us, err := h.store.ListUsers(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	out := []userView{}
	for _, u := range us {
		out = append(out, viewUser(u))
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (h *Handler) setDisabled(disabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("owner_id")
		if disabled && id == userOf(r).OwnerID {
			writeError(w, http.StatusConflict, "conflict", "you cannot disable yourself")
			return
		}
		u, err := h.store.SetUserDisabled(r.Context(), id, disabled)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, viewUser(u))
	}
}

// eraseAccount removes a whole account (spec/export.md, Erase). The body
// must name the owner id being erased, so a stray request erases nothing.
// byAdmin: an org admin offboards a disabled user; otherwise the
// signed-in user erases themself and is signed out.
func (h *Handler) eraseAccount(byAdmin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		me := userOf(r).OwnerID
		target := me
		if byAdmin {
			target = r.PathValue("owner_id")
		}
		var body struct {
			Confirm string `json:"confirm"`
		}
		if err := decode(r, &body); err != nil {
			writeErr(w, err)
			return
		}
		if body.Confirm != target {
			writeError(w, http.StatusBadRequest, "invalid", `confirm must be the owner id of the account to erase`)
			return
		}
		err := erase.EraseAccount(r.Context(), h.store, erase.Account{OwnerID: target, By: me})
		switch {
		case errors.Is(err, erase.ErrNotDisabled):
			writeError(w, http.StatusConflict, "conflict", err.Error())
			return
		case errors.Is(err, erase.ErrNotUser):
			writeError(w, http.StatusNotFound, "not_found", err.Error())
			return
		case errors.Is(err, erase.ErrUnsupported):
			writeError(w, http.StatusNotImplemented, "unsupported", err.Error())
			return
		case err != nil:
			writeErr(w, err)
			return
		}
		if !byAdmin || target == me {
			http.SetCookie(w, sessionCookie("", -1))
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- org and team entries

// spaceRef is the owner of org or team entries a route works on, and
// what the signed-in user may do there.
type spaceRef struct {
	owner     string
	kind      profile.ScopeKind
	canRead   bool
	canWrite  bool
	writeRole string // for the 403 message
}

type spaceFunc func(r *http.Request) (spaceRef, error)

func orgSpace(r *http.Request) (spaceRef, error) {
	return spaceRef{owner: profile.OwnerOrg, kind: profile.ScopeOrg, canRead: true,
		canWrite: hasRole(userOf(r), identity.RoleOrgAdmin), writeRole: "org admins"}, nil
}

func (h *Handler) teamSpace(r *http.Request) (spaceRef, error) {
	id := r.PathValue("team")
	if _, ok := h.shared.Roles.Teams[id]; !ok {
		return spaceRef{}, &apiError{http.StatusNotFound, "not_found", fmt.Sprintf("no team %q", id)}
	}
	u := userOf(r)
	return spaceRef{owner: profile.TeamOwner(id), kind: profile.ScopeTeam,
		canRead:   slices.Contains(u.TeamIDs, id) || hasRole(u, identity.RoleOrgAdmin),
		canWrite:  hasRole(u, identity.RoleTeamAdminPrefix+id),
		writeRole: "admins of team " + id}, nil
}

type spaceHandler func(w http.ResponseWriter, r *http.Request, s spaceRef)

// space resolves the route's org or team and checks the role: reads
// need canRead, other methods canWrite.
func (h *Handler) space(f spaceFunc, next spaceHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, err := f(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !s.canRead {
			writeError(w, http.StatusForbidden, "forbidden", "you are not a member of this team")
			return
		}
		if r.Method != http.MethodGet && !s.canWrite {
			writeError(w, http.StatusForbidden, "forbidden", "only "+s.writeRole+" may change these entries")
			return
		}
		next(w, r, s)
	}
}

// entryFor checks that the body's scope is the space's scope kind.
func (s spaceRef) entryFor(in EntryInput) (profile.Entry, error) {
	scope, err := profile.ParseScope(in.Scope)
	if err != nil {
		return profile.Entry{}, &apiError{http.StatusBadRequest, "invalid", err.Error()}
	}
	if scope.Kind != s.kind {
		return profile.Entry{}, &apiError{http.StatusBadRequest, "invalid", fmt.Sprintf("scope must be %s here", s.kind)}
	}
	return in.entry(scope), nil
}

func (h *Handler) listSpace(w http.ResponseWriter, r *http.Request, s spaceRef) {
	incl, err := boolParam(r, "include_deleted")
	if err != nil {
		writeErr(w, err)
		return
	}
	es, err := h.store.ListEntries(r.Context(), s.owner, store.ListOptions{IncludeDeleted: incl})
	if err != nil {
		writeErr(w, err)
		return
	}
	if es == nil {
		es = []profile.Entry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": es})
}

func (h *Handler) createSpace(w http.ResponseWriter, r *http.Request, s spaceRef) {
	var in EntryInput
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version != 0 {
		writeError(w, http.StatusBadRequest, "invalid", "version must not be set on create")
		return
	}
	e, err := s.entryFor(in)
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := h.store.CreateEntry(r.Context(), s.owner, e)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Location", strings.TrimSuffix(r.URL.Path, "/")+"/"+out.ID)
	writeJSON(w, http.StatusCreated, out)
}

func (h *Handler) getSpace(w http.ResponseWriter, r *http.Request, s spaceRef) {
	e, err := h.store.GetEntry(r.Context(), s.owner, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (h *Handler) getSpaceVersion(w http.ResponseWriter, r *http.Request, s spaceRef) {
	v, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || v < 1 {
		writeError(w, http.StatusBadRequest, "invalid", "version must be a positive integer")
		return
	}
	e, err := h.store.GetEntryVersion(r.Context(), s.owner, r.PathValue("id"), v)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (h *Handler) updateSpace(w http.ResponseWriter, r *http.Request, s spaceRef) {
	var in EntryInput
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version < 1 {
		writeError(w, http.StatusBadRequest, "invalid", "version (the version being replaced) is required")
		return
	}
	e, err := s.entryFor(in)
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := h.store.UpdateEntry(r.Context(), s.owner, r.PathValue("id"), in.Version, e)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) deleteSpace(w http.ResponseWriter, r *http.Request, s spaceRef) {
	v, err := strconv.Atoi(r.URL.Query().Get("version"))
	if err != nil || v < 1 {
		writeError(w, http.StatusBadRequest, "invalid", "query parameter version (the version being deleted) is required")
		return
	}
	if forget, err := boolParam(r, "forget"); err != nil || forget {
		if err != nil {
			writeErr(w, err)
			return
		}
		h.forget(w, r, erase.Forget{OwnerID: s.owner, EntryID: r.PathValue("id"), Version: v})
		return
	}
	out, err := h.store.DeleteEntry(r.Context(), s.owner, r.PathValue("id"), v)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- transport

// GuardShared is Guard for shared mode: Host must be the host of
// publicURL (scheme default port optional), which defeats DNS
// rebinding, and CrossOriginProtection defeats CSRF.
func GuardShared(publicURL string, next http.Handler) (http.Handler, error) {
	u, err := url.Parse(publicURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("api: public_url must be http(s)://host[:port] with no path, got %q", publicURL)
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	want := net.JoinHostPort(strings.ToLower(u.Hostname()), port)
	cop := http.NewCrossOriginProtection()
	inner := cop.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, p, err := net.SplitHostPort(r.Host)
		if err != nil {
			host, p = r.Host, map[string]string{"https": "443", "http": "80"}[u.Scheme]
		}
		host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
		if net.JoinHostPort(strings.ToLower(host), p) != want {
			writeError(w, http.StatusForbidden, "forbidden_host", "requests must address "+u.Host)
			return
		}
		inner.ServeHTTP(w, r)
	}), nil
}

// bindHived binds a hiveD agent to the signed-in user (ADR-0015).
func (h *Handler) bindHived(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AgentID string `json:"agent_id"`
		Hive    string `json:"hive"`
		Colony  string `json:"colony"`
		Agent   string `json:"agent"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if !h.shared.Runs.Trusts(in.Hive) {
		writeError(w, http.StatusBadRequest, "invalid", fmt.Sprintf("no trusted issuer is configured for hive %q", in.Hive))
		return
	}
	k, err := h.consent(r).BindHived(r.Context(), in.AgentID, store.HivedAgent{Hive: in.Hive, Colony: in.Colony, Agent: in.Agent})
	if errors.Is(err, store.ErrDuplicateKey) {
		writeError(w, http.StatusConflict, "conflict", "you have already bound this hiveD agent; revoke that binding first")
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, k)
}
