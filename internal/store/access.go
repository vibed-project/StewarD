package store

import (
	"context"
	"errors"
	"time"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/profile"
)

// ErrInvalidState: the key, grant or request is not in a state that allows
// the transition (for example approving a revoked key).
var ErrInvalidState = errors.New("invalid state for this operation")

// KeyStatus is a client key's state (spec/access.md).
type KeyStatus string

const (
	KeyPending  KeyStatus = "pending"
	KeyApproved KeyStatus = "approved"
	KeyRevoked  KeyStatus = "revoked"
)

// KeyOrigin says how a key came to exist.
type KeyOrigin string

const (
	KeyOriginStdio  KeyOrigin = "stdio"  // minted on first connect
	KeyOriginIssued KeyOrigin = "issued" // created by the user
	KeyOriginHived  KeyOrigin = "hived"  // a hiveD agent binding, no secret (ADR-0015)
)

// HivedAgent names a hiveD agent by the hive, colony and agent claims of
// its run tokens (ADR-0015).
type HivedAgent struct {
	Hive   string `json:"hive"`
	Colony string `json:"colony"`
	Agent  string `json:"agent"`
}

// ClientKey is one agent credential. The key itself is never stored.
type ClientKey struct {
	ID          string     `json:"id"`
	OwnerID     string     `json:"-"`
	AgentID     string     `json:"agent_id"`
	KeyHash     string     `json:"-"`
	Fingerprint string     `json:"fingerprint"`
	Status      KeyStatus  `json:"status"`
	Origin      KeyOrigin  `json:"origin"`
	Client      string     `json:"client"`
	CreatedAt   time.Time  `json:"created_at"`
	ApprovedAt  *time.Time `json:"approved_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	// Hived is set exactly for origin hived.
	Hived *HivedAgent `json:"hived,omitempty"`
}

// RequestStatus is an access request's state.
type RequestStatus string

const (
	RequestOpen       RequestStatus = "open"
	RequestApproved   RequestStatus = "approved"
	RequestRejected   RequestStatus = "rejected"
	RequestSuperseded RequestStatus = "superseded"
)

// AccessRequest is an agent asking for more categories (spec/access.md).
type AccessRequest struct {
	ID         string             `json:"id"`
	OwnerID    string             `json:"-"`
	AgentID    string             `json:"agent_id"`
	KeyID      string             `json:"key_id"`
	Categories []profile.Category `json:"categories"`
	Reason     string             `json:"reason"`
	Status     RequestStatus      `json:"status"`
	CreatedAt  time.Time          `json:"created_at"`
	DecidedAt  *time.Time         `json:"decided_at,omitempty"`
}

// AccessReader reads client keys, grants and access requests.
type AccessReader interface {
	GetKey(ctx context.Context, ownerID, id string) (ClientKey, error)
	// GetKeyByHash finds a key by the SHA-256 of its secret.
	GetKeyByHash(ctx context.Context, ownerID, keyHash string) (ClientKey, error)
	// FindKeyByHash finds a key by the SHA-256 of its secret across all
	// owners; the result's OwnerID says whose key it is. Key hashes are
	// unique across owners. Shared mode uses it to find the owner from a
	// presented key (ADR-0014).
	FindKeyByHash(ctx context.Context, keyHash string) (ClientKey, error)
	// ListBindings returns every binding of a hiveD agent across owners:
	// those that are not revoked first, then newest first. Each owner has
	// at most one binding of an agent that is not revoked (ADR-0015).
	// Empty, not nil, if it was never bound.
	ListBindings(ctx context.Context, a HivedAgent) ([]ClientKey, error)
	// ListKeys returns keys oldest first; agentID "" lists all agents.
	ListKeys(ctx context.Context, ownerID, agentID string) ([]ClientKey, error)

	GetGrant(ctx context.Context, ownerID, id string) (grants.Grant, error)
	// CurrentGrant returns the agent's unrevoked grant, or nil. It may be
	// expired; callers check grants.Grant.Active.
	CurrentGrant(ctx context.Context, ownerID, agentID string) (*grants.Grant, error)
	// ListGrants returns grants newest first; agentID "" lists all agents.
	ListGrants(ctx context.Context, ownerID, agentID string) ([]grants.Grant, error)

	GetRequest(ctx context.Context, ownerID, id string) (AccessRequest, error)
	// ListRequests returns requests newest first; status "" lists all.
	ListRequests(ctx context.Context, ownerID string, status RequestStatus) ([]AccessRequest, error)
}

// AccessWriter changes client keys, grants and access requests.
type AccessWriter interface {
	// CreateKey stores k with a new id and created_at. Status and origin
	// must be set, and Hived exactly for origin hived. A reused key hash,
	// or a second binding of a hiveD agent that is not revoked, gives
	// ErrDuplicateKey.
	CreateKey(ctx context.Context, ownerID string, k ClientKey) (ClientKey, error)
	// ApproveKey moves a pending key to approved (ErrInvalidState otherwise).
	ApproveKey(ctx context.Context, ownerID, id string) (ClientKey, error)
	// RevokeKey moves a pending or approved key to revoked.
	RevokeKey(ctx context.Context, ownerID, id string) (ClientKey, error)
	// TouchKey records a use of the key and the client name it reported.
	TouchKey(ctx context.Context, ownerID, id, client string) error

	// ReplaceGrant revokes the agent's unrevoked grant, if any, and stores
	// g, in the caller's transaction. g must be valid (grants.Validate).
	ReplaceGrant(ctx context.Context, g grants.Grant) (grants.Grant, error)
	// RevokeGrant sets revoked_at on an unrevoked grant.
	RevokeGrant(ctx context.Context, ownerID, id string) (grants.Grant, error)

	// CreateRequest stores r as open with a new id and created_at, and
	// marks the agent's previous open request superseded.
	CreateRequest(ctx context.Context, ownerID string, r AccessRequest) (AccessRequest, error)
	// DecideRequest moves an open request to approved or rejected.
	DecideRequest(ctx context.Context, ownerID, id string, to RequestStatus) (AccessRequest, error)
}
