package identity

import "context"

type peerKey struct{}

// WithPeer returns ctx carrying the SPIFFE ID of the request's mTLS peer
// (ADR-0021). Only the mTLS listener sets it, from the verified
// certificate; an empty peer leaves ctx as it is.
func WithPeer(ctx context.Context, peer string) context.Context {
	if peer == "" {
		return ctx
	}
	return context.WithValue(ctx, peerKey{}, peer)
}

// PeerFrom returns the mTLS peer's SPIFFE ID, or "" for a request that
// did not come over the mTLS listener.
func PeerFrom(ctx context.Context) string {
	p, _ := ctx.Value(peerKey{}).(string)
	return p
}
