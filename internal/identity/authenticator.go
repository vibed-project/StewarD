package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/vibed-project/StewarD/internal/store"
)

// Reader is what an Authenticator reads.
type Reader interface {
	store.AccessReader
	store.UserReader
}

// Authentication is what an Authenticator found out about a presented
// credential (spec/access.md).
type Authentication struct {
	Check KeyCheck
	// Key is set whenever the credential maps to a registered key,
	// including one bound to another agent.
	Key *store.ClientKey
	// OwnerID is whose key it is; "" when the credential is unknown.
	OwnerID string
}

// Authenticator turns the credential an agent presented into a
// registered client key and its owner. If agentID is not empty the key
// must belong to that agent (stdio); if it is empty the key decides the
// agent (HTTP). Local mode has one owner (OwnerKeys); shared mode finds
// the owner from the key (SharedKeys, ADR-0014). hiveD run tokens get an
// Authenticator of their own (ADR-0015).
type Authenticator interface {
	Authenticate(ctx context.Context, r Reader, credential, agentID string) (Authentication, error)
}

// OwnerKeys authenticates client keys of one owner: local mode.
type OwnerKeys struct{ OwnerID string }

func (o OwnerKeys) Authenticate(ctx context.Context, r Reader, credential, agentID string) (Authentication, error) {
	return authenticateKey(ctx, credential, agentID, func(h string) (store.ClientKey, error) {
		return r.GetKeyByHash(ctx, o.OwnerID, h)
	})
}

// SharedKeys authenticates client keys of any user: shared mode. The
// owner is the key's owner. A disabled user's keys count as revoked; a
// key whose owner is not a user is unknown.
type SharedKeys struct{}

func (SharedKeys) Authenticate(ctx context.Context, r Reader, credential, agentID string) (Authentication, error) {
	a, err := authenticateKey(ctx, credential, agentID, func(h string) (store.ClientKey, error) {
		return r.FindKeyByHash(ctx, h)
	})
	if err != nil || a.Key == nil {
		return a, err
	}
	u, err := r.GetUser(ctx, a.OwnerID)
	if errors.Is(err, store.ErrNotFound) {
		return Authentication{Check: KeyUnknown}, nil
	}
	if err != nil {
		return Authentication{}, err
	}
	if u.Disabled && a.Check != KeyWrongAgent {
		a.Check = KeyRevoked
	}
	return a, nil
}

func authenticateKey(ctx context.Context, credential, agentID string, find func(hash string) (store.ClientKey, error)) (Authentication, error) {
	if credential == "" {
		return Authentication{Check: KeyNone}, nil
	}
	key, err := ParseKey(credential)
	if err != nil {
		return Authentication{Check: KeyUnknown}, nil
	}
	k, err := find(Hash(key))
	if errors.Is(err, store.ErrNotFound) {
		return Authentication{Check: KeyUnknown}, nil
	}
	if err != nil {
		return Authentication{}, err
	}
	a := Authentication{Key: &k, OwnerID: k.OwnerID}
	switch {
	case agentID != "" && k.AgentID != agentID:
		a.Check = KeyWrongAgent
	case k.Status == store.KeyRevoked:
		a.Check = KeyRevoked
	case k.Status == store.KeyPending:
		a.Check = KeyPending
	case k.Status == store.KeyApproved:
		a.Check = KeyApproved
	default:
		return Authentication{}, fmt.Errorf("identity: key %s has unknown status %q", k.ID, k.Status)
	}
	return a, nil
}

// UserOwnerID is the owner id of an OIDC user (ADR-0013): "user:" and the
// first 32 hex characters of SHA-256(issuer "\n" subject).
func UserOwnerID(issuer, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "\n" + subject))
	return "user:" + hex.EncodeToString(sum[:])[:32]
}
