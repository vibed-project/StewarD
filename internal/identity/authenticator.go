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
	// Client and SessionID, when set, replace what the caller reported:
	// a run token names its agent and Run (ADR-0015).
	Client, SessionID string
}

// Authenticator turns the credential an agent presented into a
// registered client key and its owner. If agentID is not empty the key
// must belong to that agent (stdio); if it is empty the key decides the
// agent (HTTP). Local mode has one owner (OwnerKeys); shared mode finds
// the owner from the key or the hiveD run token's binding (SharedKeys,
// ADR-0014, ADR-0015).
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

// SharedKeys authenticates client keys of any user, and run tokens if
// Runs is set: shared mode. The owner is the key's or binding's owner. A
// disabled user's keys count as revoked; a key whose owner is not a user
// is unknown.
type SharedKeys struct {
	Runs *RunTokens
}

func (s SharedKeys) Authenticate(ctx context.Context, r Reader, credential, agentID string) (Authentication, error) {
	if IsRunToken(credential) {
		return s.authenticateRun(ctx, r, credential, agentID)
	}
	if credential != "" && PeerFrom(ctx) != "" {
		// The mTLS listener is for hives: a client key is not accepted there.
		return Authentication{Check: KeyUnknown}, nil
	}
	a, err := authenticateKey(ctx, credential, agentID, func(h string) (store.ClientKey, error) {
		return r.FindKeyByHash(ctx, h)
	})
	if err != nil || a.Key == nil {
		return a, err
	}
	_, a, err = ofUser(ctx, r, a)
	return a, err
}

// ofUser applies the owner's state: unknown if the owner is no user,
// revoked if the user is disabled.
func ofUser(ctx context.Context, r Reader, a Authentication) (store.User, Authentication, error) {
	u, err := r.GetUser(ctx, a.OwnerID)
	if errors.Is(err, store.ErrNotFound) {
		return store.User{}, Authentication{Check: KeyUnknown}, nil
	}
	if err != nil {
		return store.User{}, Authentication{}, err
	}
	if u.Disabled && a.Check != KeyWrongAgent {
		a.Check = KeyRevoked
	}
	return u, a, nil
}

// authenticateRun maps a verified run token to its binding (ADR-0015).
// A token that fails a check, has no binding, or names another person in
// onBehalfOf and onBehalfOfIss is unknown: a person is their OIDC
// (issuer, subject), so both must equal the bound user's. So is a token of a hive with a SPIFFE ID that
// did not come over mTLS from that ID, and any token over mTLS from
// another peer (ADR-0021).
func (s SharedKeys) authenticateRun(ctx context.Context, r Reader, token, agentID string) (Authentication, error) {
	c, err := s.Runs.Verify(token)
	if err != nil {
		return Authentication{Check: KeyUnknown}, nil
	}
	if s.Runs.SPIFFEID(c.Hive) != PeerFrom(ctx) {
		return Authentication{Check: KeyUnknown}, nil
	}
	k, err := r.FindBinding(ctx, c.HivedAgent)
	if errors.Is(err, store.ErrNotFound) {
		return Authentication{Check: KeyUnknown}, nil
	}
	if err != nil {
		return Authentication{}, err
	}
	a := Authentication{Key: &k, OwnerID: k.OwnerID, Client: c.Client(), SessionID: c.Run}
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
		return Authentication{}, fmt.Errorf("identity: binding %s has unknown status %q", k.ID, k.Status)
	}
	u, a, err := ofUser(ctx, r, a)
	if err != nil || a.Key == nil {
		return a, err
	}
	if c.OnBehalfOf != "" && (c.OnBehalfOf != u.Subject || c.OnBehalfOfIss != u.Issuer) {
		return Authentication{Check: KeyUnknown}, nil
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
