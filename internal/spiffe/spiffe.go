// Package spiffe is StewarD's optional SPIFFE workload identity
// (ADR-0021): an mTLS listener for hiveD Keepers, with StewarD's X.509-SVID
// from the SPIFFE Workload API. Without a spiffe block in the
// configuration nothing here runs.
package spiffe

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

// Source gives StewarD's current X.509-SVID and the trust bundles. The
// Workload API source keeps both up to date, so a rotated SVID is used
// for the next handshake.
type Source interface {
	x509svid.Source
	x509bundle.Source
}

// Open connects to the Workload API at socket (for example
// unix:///run/spire/agent/sockets/api.sock) and waits up to timeout for
// the first SVID, which must be in trustDomain. Close the source when done.
func Open(ctx context.Context, socket string, trustDomain spiffeid.TrustDomain, timeout time.Duration) (*workloadapi.X509Source, spiffeid.ID, error) {
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	src, err := workloadapi.NewX509Source(wctx, workloadapi.WithClientOptions(workloadapi.WithAddr(socket)))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, spiffeid.ID{}, fmt.Errorf("spiffe: no X.509-SVID from the Workload API at %s within %s", socket, timeout)
		}
		return nil, spiffeid.ID{}, fmt.Errorf("spiffe: Workload API at %s: %w", socket, err)
	}
	svid, err := src.GetX509SVID()
	if err != nil {
		src.Close()
		return nil, spiffeid.ID{}, fmt.Errorf("spiffe: %w", err)
	}
	if !svid.ID.MemberOf(trustDomain) {
		src.Close()
		return nil, spiffeid.ID{}, fmt.Errorf("spiffe: the Workload API gave %s, which is not in the trust domain %s", svid.ID, trustDomain)
	}
	return src, svid.ID, nil
}

// ServerConfig is the mTLS configuration of the listener: StewarD's SVID,
// and a client SVID that verifies against the bundle of its trust domain
// and whose ID is one of allowed. Any other peer fails the handshake.
func ServerConfig(src Source, allowed []spiffeid.ID) *tls.Config {
	c := tlsconfig.MTLSServerConfig(src, src, tlsconfig.AuthorizeOneOf(allowed...))
	c.MinVersion = tls.VersionTLS13
	return c
}

// ParseIDs parses SPIFFE IDs.
func ParseIDs(ids []string) ([]spiffeid.ID, error) {
	out := make([]spiffeid.ID, 0, len(ids))
	for _, s := range ids {
		id, err := spiffeid.FromString(s)
		if err != nil {
			return nil, fmt.Errorf("spiffe: %q: %w", s, err)
		}
		out = append(out, id)
	}
	return out, nil
}

// PeerID is the SPIFFE ID of a request's client certificate, or "" if it
// has none. On a listener with ServerConfig the handshake has verified
// and authorized it, or the connection would not exist.
func PeerID(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return ""
	}
	id, err := x509svid.IDFromCert(r.TLS.PeerCertificates[0])
	if err != nil {
		return ""
	}
	return id.String()
}

// PeerHandler sets header to the verified peer's SPIFFE ID, replacing
// whatever the client sent, and refuses a request without one. It logs
// the peer of each request.
func PeerHandler(header string, next http.Handler, log func(msg string, args ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(header)
		id := PeerID(r)
		if id == "" {
			http.Error(w, "a client SVID is required", http.StatusUnauthorized)
			return
		}
		r.Header.Set(header, id)
		if log != nil {
			log("mTLS request", "peer", id, "method", r.Method, "path", r.URL.Path)
		}
		next.ServeHTTP(w, r)
	})
}
