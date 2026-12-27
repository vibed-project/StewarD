// Package spiffefake is a SPIFFE Workload API server and certificate
// authority for tests (ADR-0021), like oidcfake for OIDC. It issues
// X.509-SVIDs from a generated CA and streams them to the workload on a
// Unix socket; SetSVID pushes a new one, as an agent does on rotation.
package spiffefake

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	"google.golang.org/grpc"
)

// CA is a trust domain's certificate authority.
type CA struct {
	TrustDomain spiffeid.TrustDomain
	cert        *x509.Certificate
	key         crypto.Signer
}

// NewCA creates a CA for the trust domain td (for example example.org).
func NewCA(td string) (*CA, error) {
	trust, err := spiffeid.TrustDomainFromString(td)
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "spiffefake " + td},
		URIs:                  []*url.URL{trust.ID().URL()},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{TrustDomain: trust, cert: cert, key: key}, nil
}

// Bundle is the trust domain's X.509 bundle: the CA certificate.
func (ca *CA) Bundle() *x509bundle.Bundle {
	return x509bundle.FromX509Authorities(ca.TrustDomain, []*x509.Certificate{ca.cert})
}

// SVID issues an X.509-SVID for id, valid from an hour ago until notAfter.
func (ca *CA) SVID(id string, notAfter time.Time) (*x509svid.SVID, error) {
	sid, err := spiffeid.FromString(id)
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		URIs:         []*url.URL{sid.URL()},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, key.Public(), ca.key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return x509svid.ParseRaw(der, keyDER)
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	return n
}

// Static is a fixed SVID and bundle set, for a test's own side of mTLS.
type Static struct {
	SVID    *x509svid.SVID
	Bundles *x509bundle.Set
}

// GetX509SVID returns the SVID.
func (s Static) GetX509SVID() (*x509svid.SVID, error) { return s.SVID, nil }

// GetX509BundleForTrustDomain returns the bundle of td.
func (s Static) GetX509BundleForTrustDomain(td spiffeid.TrustDomain) (*x509bundle.Bundle, error) {
	return s.Bundles.GetX509BundleForTrustDomain(td)
}

// Server is a Workload API serving one workload's X.509-SVID.
type Server struct {
	workload.UnimplementedSpiffeWorkloadAPIServer
	// Addr is the socket address for workloadapi.WithAddr and
	// SPIFFE_ENDPOINT_SOCKET: unix:// and the path.
	Addr string

	ca   *CA
	dir  string
	grpc *grpc.Server

	mu      sync.Mutex
	current *workload.X509SVIDResponse
	waiters []chan struct{}
}

// Start serves the Workload API on a new Unix socket with no SVID yet;
// workloads wait until SetSVID.
func Start(ca *CA) (*Server, error) {
	dir, err := os.MkdirTemp("", "spiffefake")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	s := &Server{Addr: "unix://" + path, ca: ca, dir: dir, grpc: grpc.NewServer()}
	workload.RegisterSpiffeWorkloadAPIServer(s.grpc, s)
	go s.grpc.Serve(ln)
	return s, nil
}

// Close stops the server and removes the socket.
func (s *Server) Close() {
	s.grpc.Stop()
	os.RemoveAll(s.dir)
}

// SetSVID issues a new SVID for id and pushes it to watching workloads.
func (s *Server) SetSVID(id string, notAfter time.Time) (*x509svid.SVID, error) {
	svid, err := s.ca.SVID(id, notAfter)
	if err != nil {
		return nil, err
	}
	certs, key, err := svid.MarshalRaw()
	if err != nil {
		return nil, err
	}
	resp := &workload.X509SVIDResponse{Svids: []*workload.X509SVID{{
		SpiffeId: id, X509Svid: certs, X509SvidKey: key, Bundle: s.ca.cert.Raw,
	}}}
	s.mu.Lock()
	s.current = resp
	for _, w := range s.waiters {
		close(w)
	}
	s.waiters = nil
	s.mu.Unlock()
	return svid, nil
}

// FetchX509SVID streams the current SVID and every later one.
func (s *Server) FetchX509SVID(_ *workload.X509SVIDRequest, stream grpc.ServerStreamingServer[workload.X509SVIDResponse]) error {
	var sent *workload.X509SVIDResponse
	for {
		s.mu.Lock()
		cur := s.current
		wait := make(chan struct{})
		s.waiters = append(s.waiters, wait)
		s.mu.Unlock()
		if cur != nil && cur != sent {
			if err := stream.Send(cur); err != nil {
				return fmt.Errorf("spiffefake: send: %w", err)
			}
			sent = cur
		}
		select {
		case <-wait:
		case <-stream.Context().Done():
			return nil
		}
	}
}
