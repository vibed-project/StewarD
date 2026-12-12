package store

import (
	"context"
	"time"
)

// User is a person signed in to a shared StewarD (spec/shared-mode.md).
// Team and roles are those of the user's last login (ADR-0013).
type User struct {
	OwnerID     string    `json:"owner_id"`
	Issuer      string    `json:"-"`
	Subject     string    `json:"-"`
	Name        string    `json:"name"`
	TeamID      string    `json:"team_id"` // "" for no team
	Roles       []string  `json:"roles"`   // org_admin, team_admin:<id>
	Disabled    bool      `json:"disabled"`
	CreatedAt   time.Time `json:"created_at"`
	LastLoginAt time.Time `json:"last_login_at"`
}

// Session is a signed-in browser (ADR-0014). Only the SHA-256 of the
// cookie value is stored.
type Session struct {
	IDHash     string
	OwnerID    string
	CreatedAt  time.Time
	LastSeenAt time.Time
}

// LoginState is an OIDC login in progress: what the callback must check.
type LoginState struct {
	StateHash string // SHA-256 of the state parameter
	Nonce     string
	Verifier  string // PKCE code verifier
	CreatedAt time.Time
}

// UserReader reads users, sessions and login states.
type UserReader interface {
	GetUser(ctx context.Context, ownerID string) (User, error)
	// ListUsers returns users, most recent login first.
	ListUsers(ctx context.Context) ([]User, error)
	GetSession(ctx context.Context, idHash string) (Session, error)
}

// UserWriter changes users, sessions and login states.
type UserWriter interface {
	// UpsertUser creates the user or updates issuer, subject, name, team,
	// roles and last login. Disabled and created_at are kept.
	UpsertUser(ctx context.Context, u User) (User, error)
	// SetUserDisabled sets the flag; disabling also ends the user's
	// sessions.
	SetUserDisabled(ctx context.Context, ownerID string, disabled bool) (User, error)

	// CreateSession stores s; its owner must be a user.
	CreateSession(ctx context.Context, s Session) error
	// TouchSession sets last_seen_at.
	TouchSession(ctx context.Context, idHash string, at time.Time) error
	DeleteSession(ctx context.Context, idHash string) error
	// DeleteSessions removes sessions last seen before idleBefore or
	// created before createdBefore, and returns how many.
	DeleteSessions(ctx context.Context, idleBefore, createdBefore time.Time) (int, error)

	PutLoginState(ctx context.Context, s LoginState) error
	// TakeLoginState returns and deletes the state, so it is used once.
	TakeLoginState(ctx context.Context, stateHash string) (LoginState, error)
	// DeleteLoginStates removes states created before before.
	DeleteLoginStates(ctx context.Context, before time.Time) (int, error)
}
