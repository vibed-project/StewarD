// Package authz is StewarD's access decision seam in the shape of the
// OpenID AuthZEN Authorization API (ADR-0022, vibeD ADR-0003 C.9): a
// subject, an action, a resource and a context. The embedded decision,
// the client key and the grant, stays in internal/resolve and needs no
// call; PDP is the optional second implementation, which asks a central
// policy decision point and can only narrow what the grant allows.
package authz

import (
	"context"
	"errors"
)

// Entity is an AuthZEN subject or resource.
type Entity struct {
	Type       string         `json:"type"`
	ID         string         `json:"id"`
	Properties map[string]any `json:"properties,omitempty"`
}

// Action is an AuthZEN action.
type Action struct {
	Name string `json:"name"`
}

// Request is one AuthZEN evaluation.
type Request struct {
	Subject  Entity         `json:"subject"`
	Action   Action         `json:"action"`
	Resource Entity         `json:"resource"`
	Context  map[string]any `json:"context,omitempty"`
}

// Decision is the answer to one Request. Reason is the decision point's
// reason for the user, if it gave one.
type Decision struct {
	Allow  bool
	Reason string
}

// Decider decides a batch of requests; the answers are in request order.
// An error means no decision at all: the caller must deny everything.
type Decider interface {
	Evaluate(ctx context.Context, reqs []Request) ([]Decision, error)
}

// ErrUnavailable wraps every failure to get decisions: unreachable,
// timeout, an error status or an answer that does not parse.
var ErrUnavailable = errors.New("policy decision point unavailable")
