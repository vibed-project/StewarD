// Package auth signs users in to a shared StewarD: the OIDC
// authorization code flow with PKCE, and server-side sessions
// (ADR-0014, spec/shared-mode.md). It does not serve HTTP; the API
// wires Begin and Finish to /v1/auth/login and /v1/auth/callback and
// Lookup to the session cookie.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/store"
)

// Session and login limits (spec/shared-mode.md).
const (
	SessionCookie = "steward_session"
	SessionIdle   = 2 * time.Hour
	SessionMax    = 12 * time.Hour
	LoginStateTTL = 10 * time.Minute
	// touchEvery limits last_seen_at writes to one a minute per session.
	touchEvery = time.Minute
)

var (
	// ErrNoSession: the cookie names no live session of an enabled user.
	ErrNoSession = errors.New("no session")
	// ErrBadState: the callback's state is unknown, used or expired.
	ErrBadState = errors.New("unknown or expired login state")
	// ErrBadToken: the code exchange or the ID token failed.
	ErrBadToken = errors.New("invalid ID token")
	// ErrDisabled: the user is disabled (a login refusal).
	ErrDisabled = errors.New("disabled")
)

// Refusal reports whether err refuses a login (403), and its code:
// not_allowed, ambiguous_team or disabled.
func Refusal(err error) (code string, ok bool) {
	for _, r := range []error{identity.ErrNotAllowed, identity.ErrAmbiguousTeam, ErrDisabled} {
		if errors.Is(err, r) {
			return r.Error(), true
		}
	}
	return "", false
}

// Sessions creates, checks and ends sessions.
type Sessions struct {
	Store store.Store
	Now   func() time.Time
}

func (s Sessions) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// create stores a new session for ownerID in w and returns the cookie
// value, which is not stored.
func (s Sessions) create(ctx context.Context, w store.UserWriter, ownerID string) (string, error) {
	value, err := randomString(32)
	if err != nil {
		return "", err
	}
	now := s.now()
	if err := w.CreateSession(ctx, store.Session{IDHash: hashOf(value), OwnerID: ownerID, CreatedAt: now, LastSeenAt: now}); err != nil {
		return "", err
	}
	return value, nil
}

// Lookup returns the user a cookie value signs in, or ErrNoSession. An
// expired session is deleted.
func (s Sessions) Lookup(ctx context.Context, value string) (store.User, error) {
	if value == "" {
		return store.User{}, ErrNoSession
	}
	h := hashOf(value)
	sess, err := s.Store.GetSession(ctx, h)
	if errors.Is(err, store.ErrNotFound) {
		return store.User{}, ErrNoSession
	}
	if err != nil {
		return store.User{}, err
	}
	now := s.now()
	if now.Sub(sess.LastSeenAt) >= SessionIdle || now.Sub(sess.CreatedAt) >= SessionMax {
		if err := s.Store.DeleteSession(ctx, h); err != nil {
			return store.User{}, err
		}
		return store.User{}, ErrNoSession
	}
	u, err := s.Store.GetUser(ctx, sess.OwnerID)
	if errors.Is(err, store.ErrNotFound) {
		return store.User{}, ErrNoSession
	}
	if err != nil {
		return store.User{}, err
	}
	if u.Disabled {
		return store.User{}, ErrNoSession
	}
	if now.Sub(sess.LastSeenAt) >= touchEvery {
		if err := s.Store.TouchSession(ctx, h, now); err != nil && !errors.Is(err, store.ErrNotFound) {
			return store.User{}, err
		}
	}
	return u, nil
}

// End deletes the session a cookie value names, if any.
func (s Sessions) End(ctx context.Context, value string) error {
	if value == "" {
		return nil
	}
	return s.Store.DeleteSession(ctx, hashOf(value))
}

// Cleanup removes expired sessions and login states: those Lookup and
// Finish would refuse (age >= limit). The store deletes rows strictly
// before a time; stored times have millisecond precision, so the cutoff
// is one millisecond later.
func (s Sessions) Cleanup(ctx context.Context) error {
	cut := s.now().Add(time.Millisecond)
	if _, err := s.Store.DeleteSessions(ctx, cut.Add(-SessionIdle), cut.Add(-SessionMax)); err != nil {
		return err
	}
	_, err := s.Store.DeleteLoginStates(ctx, cut.Add(-LoginStateTTL))
	return err
}

// Config configures OIDC login.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	// RedirectURL is <public_url>/v1/auth/callback.
	RedirectURL string
	// GroupsClaim names the ID token claim with the user's groups;
	// default "groups".
	GroupsClaim string
	// ExtraScopes are requested besides openid and profile, e.g.
	// "groups" for providers that send groups only when asked.
	ExtraScopes []string
	Roles       identity.RoleConfig
	// HTTPClient talks to the issuer; default http.DefaultClient.
	HTTPClient *http.Client
}

// Login runs OIDC logins against one issuer.
type Login struct {
	cfg      Config
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	store    store.Store
	sessions Sessions
	client   *http.Client
}

// NewLogin loads the issuer's discovery document (an outbound call,
// ADR-0014) and returns a Login.
func NewLogin(ctx context.Context, cfg Config, st store.Store, now func() time.Time) (*Login, error) {
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.RedirectURL == "" {
		return nil, errors.New("auth: issuer, client id and redirect URL are required")
	}
	if err := cfg.Roles.Validate(); err != nil {
		return nil, err
	}
	if err := CheckScopes(cfg.ExtraScopes); err != nil {
		return nil, err
	}
	scopes := []string{oidc.ScopeOpenID, "profile"}
	for _, sc := range cfg.ExtraScopes {
		if !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	if now == nil {
		now = time.Now
	}
	// The provider keeps this context for fetching signing keys later, so
	// it must outlive ctx.
	pctx := oidc.ClientContext(context.WithoutCancel(ctx), client)
	provider, err := oidc.NewProvider(pctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("auth: OIDC discovery for %s: %w", cfg.Issuer, err)
	}
	return &Login{
		cfg: cfg,
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.RedirectURL,
			Endpoint: provider.Endpoint(), Scopes: scopes,
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID, Now: now}),
		store:    st,
		sessions: Sessions{Store: st, Now: now},
		client:   client,
	}, nil
}

// CheckScopes accepts extra scopes that are OAuth scope tokens
// (RFC 6749 section 3.3: printable ASCII without space, '"' and '\'),
// each at most 128 bytes and named once.
func CheckScopes(scopes []string) error {
	seen := map[string]bool{}
	for _, sc := range scopes {
		ok := sc != "" && len(sc) <= 128 && !seen[sc]
		for _, c := range []byte(sc) {
			if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
				ok = false
			}
		}
		if !ok {
			return fmt.Errorf("auth: extra scope %q: must be a scope token (no spaces or quotes), named once", sc)
		}
		seen[sc] = true
	}
	return nil
}

// Sessions returns the session handling that Login uses.
func (l *Login) Sessions() Sessions { return l.sessions }

// Begin stores a login state and returns the IdP URL to redirect to.
func (l *Login) Begin(ctx context.Context) (string, error) {
	state, err := randomString(32)
	if err != nil {
		return "", err
	}
	nonce, err := randomString(32)
	if err != nil {
		return "", err
	}
	verifier := oauth2.GenerateVerifier()
	if err := l.store.PutLoginState(ctx, store.LoginState{StateHash: hashOf(state), Nonce: nonce, Verifier: verifier,
		CreatedAt: l.sessions.now()}); err != nil {
		return "", err
	}
	return l.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), nil
}

// Finish completes a login from the callback's code and state. It
// returns the new session's cookie value and the user. A refusal
// (see Refusal) stores nothing.
func (l *Login) Finish(ctx context.Context, code, state string) (string, store.User, error) {
	if code == "" || state == "" {
		return "", store.User{}, ErrBadState
	}
	st, err := l.store.TakeLoginState(ctx, hashOf(state))
	if errors.Is(err, store.ErrNotFound) {
		return "", store.User{}, ErrBadState
	}
	if err != nil {
		return "", store.User{}, err
	}
	if l.sessions.now().Sub(st.CreatedAt) >= LoginStateTTL {
		return "", store.User{}, ErrBadState
	}
	octx := oidc.ClientContext(ctx, l.client)
	tok, err := l.oauth.Exchange(octx, code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return "", store.User{}, fmt.Errorf("%w: code exchange: %v", ErrBadToken, err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return "", store.User{}, fmt.Errorf("%w: no id_token in the token response", ErrBadToken)
	}
	idt, err := l.verifier.Verify(octx, raw)
	if err != nil {
		return "", store.User{}, fmt.Errorf("%w: %v", ErrBadToken, err)
	}
	if idt.Nonce != st.Nonce {
		return "", store.User{}, fmt.Errorf("%w: nonce does not match", ErrBadToken)
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return "", store.User{}, fmt.Errorf("%w: %v", ErrBadToken, err)
	}
	team, roles, err := l.cfg.Roles.Map(stringList(claims[l.cfg.GroupsClaim]))
	if err != nil {
		return "", store.User{}, err
	}
	u := store.User{OwnerID: identity.UserOwnerID(idt.Issuer, idt.Subject), Issuer: idt.Issuer, Subject: idt.Subject,
		Name: displayName(claims, idt.Subject), TeamID: team, Roles: roles}
	var cookie string
	err = l.store.InTx(ctx, func(tx store.Tx) error {
		prev, err := tx.GetUser(ctx, u.OwnerID)
		switch {
		case err == nil && prev.Disabled:
			return ErrDisabled
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return err
		}
		if u, err = tx.UpsertUser(ctx, u); err != nil {
			return err
		}
		cookie, err = l.sessions.create(ctx, tx, u.OwnerID)
		return err
	})
	if err != nil {
		return "", store.User{}, err
	}
	return cookie, u, nil
}

// maxNameLen caps the display name taken from the ID token.
const maxNameLen = 128

func displayName(claims map[string]any, subject string) string {
	for _, k := range []string{"name", "preferred_username"} {
		if s, ok := claims[k].(string); ok && s != "" {
			if r := []rune(s); len(r) > maxNameLen {
				s = string(r[:maxNameLen])
			}
			return s
		}
	}
	return subject
}

// stringList reads a groups claim: a list of strings or one string.
func stringList(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
