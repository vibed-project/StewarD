package spiffe_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"

	"github.com/vibed-project/StewarD/internal/spiffe"
	"github.com/vibed-project/StewarD/internal/spiffefake"
)

const (
	stewardID = "spiffe://example.org/steward/main"
	keeperID  = "spiffe://example.org/hived/acme/keeper"
	header    = "X-Test-Peer"
)

func ca(t *testing.T, td string) *spiffefake.CA {
	t.Helper()
	c, err := spiffefake.NewCA(td)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// workload starts a Workload API with StewarD's SVID and opens a source.
func workload(t *testing.T, c *spiffefake.CA) (*spiffefake.Server, spiffe.Source) {
	t.Helper()
	w, err := spiffefake.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	if _, err := w.SetSVID(stewardID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	src, id, err := spiffe.Open(context.Background(), w.Addr, c.TrustDomain, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	if id.String() != stewardID {
		t.Errorf("own id = %s", id)
	}
	return w, src
}

// serve runs the mTLS listener with an echo of the peer header.
func serve(t *testing.T, src spiffe.Source, allowed ...string) string {
	t.Helper()
	ids, err := spiffe.ParseIDs(allowed)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{TLSConfig: spiffe.ServerConfig(src, ids),
		Handler: spiffe.PeerHandler(header, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, r.Header.Get(header))
		}), nil)}
	go srv.ServeTLS(ln, "", "")
	t.Cleanup(func() { srv.Close() })
	return "https://" + ln.Addr().String()
}

// client is a Keeper presenting svid (nil: no certificate) and checking
// that the server is StewarD.
func client(t *testing.T, c *spiffefake.CA, svid spiffefake.Static) *http.Client {
	t.Helper()
	steward := spiffeid.RequireFromString(stewardID)
	var cfg *tls.Config
	if svid.SVID == nil {
		cfg = tlsconfig.TLSClientConfig(x509bundle.NewSet(c.Bundle()), tlsconfig.AuthorizeID(steward))
	} else {
		cfg = tlsconfig.MTLSClientConfig(svid, svid, tlsconfig.AuthorizeID(steward))
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
}

func static(t *testing.T, issuer, trust *spiffefake.CA, id string, notAfter time.Time) spiffefake.Static {
	t.Helper()
	svid, err := issuer.SVID(id, notAfter)
	if err != nil {
		t.Fatal(err)
	}
	return spiffefake.Static{SVID: svid, Bundles: x509bundle.NewSet(trust.Bundle())}
}

func get(c *http.Client, url string, hdr string) (string, error) {
	req, _ := http.NewRequest("GET", url, nil)
	if hdr != "" {
		req.Header.Set(header, hdr)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

func TestMTLSListener(t *testing.T) {
	td := ca(t, "example.org")
	other := ca(t, "other.org")
	_, src := workload(t, td)
	url := serve(t, src, keeperID)
	soon := time.Now().Add(time.Hour)

	// The Keeper: its ID reaches the handler, whatever header it sent.
	got, err := get(client(t, td, static(t, td, td, keeperID, soon)), url, "spiffe://example.org/forged")
	if err != nil || got != keeperID {
		t.Fatalf("keeper: %q, %v", got, err)
	}
	for name, c := range map[string]*http.Client{
		"a peer not in the allowlist":          client(t, td, static(t, td, td, "spiffe://example.org/hived/beta/keeper", soon)),
		"a peer from another trust domain":     client(t, td, static(t, other, td, "spiffe://other.org/hived/acme/keeper", soon)),
		"the Keeper's ID signed by another CA": client(t, td, static(t, other, td, keeperID, soon)),
		"no client certificate":                client(t, td, spiffefake.Static{}),
		"an expired client SVID":               client(t, td, static(t, td, td, keeperID, time.Now().Add(-time.Minute))),
	} {
		if got, err := get(c, url, ""); err == nil {
			t.Errorf("%s: served %q", name, got)
		}
	}
}

func TestOpen(t *testing.T) {
	td := ca(t, "example.org")
	w, err := spiffefake.Start(td)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, _, err = spiffe.Open(context.Background(), w.Addr, td.TrustDomain, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no X.509-SVID from the Workload API") {
		t.Errorf("without an SVID: %v", err)
	}
	if _, err := w.SetSVID("spiffe://other.org/steward/main", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, _, err = spiffe.Open(context.Background(), w.Addr, td.TrustDomain, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "not in the trust domain example.org") {
		t.Errorf("an SVID of another trust domain: %v", err)
	}
}

// TestRotation: a new SVID from the Workload API is used for the next
// handshake, without a restart.
func TestRotation(t *testing.T) {
	td := ca(t, "example.org")
	w, src := workload(t, td)
	url := serve(t, src, keeperID)
	keeper := static(t, td, td, keeperID, time.Now().Add(time.Hour))
	serial := func() string {
		t.Helper()
		c := client(t, td, keeper)
		resp, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.TLS.PeerCertificates[0].SerialNumber.String()
	}
	before := serial()
	next, err := w.SetSVID(stewardID, time.Now().Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := next.Certificates[0].SerialNumber.String()
	deadline := time.Now().Add(5 * time.Second)
	for got := serial(); got != want; got = serial() {
		if got != before || time.Now().After(deadline) {
			t.Fatalf("server presents %s, want the rotated %s", got, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
