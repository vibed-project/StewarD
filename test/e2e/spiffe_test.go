//go:build e2e

package e2e

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"aidanwoods.dev/go-paseto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"

	"github.com/vibed-project/StewarD/internal/oidcfake"
	"github.com/vibed-project/StewarD/internal/spiffefake"
)

// runToken signs a hiveD run token as the Keeper does (ADR-0015); extra
// claims replace the defaults, and a nil value drops one.
func runToken(t *testing.T, key paseto.V4AsymmetricSecretKey, kid, hive string, extra ...map[string]any) string {
	t.Helper()
	c := map[string]any{"use": "run", "hive": hive, "colony": "research", "agent": "profile-lane",
		"agentVersion": "1.2.0", "run": "run-7", "attempt": 1, "aud": "steward"}
	for _, m := range extra {
		for k, v := range m {
			if v == nil {
				delete(c, k)
			} else {
				c[k] = v
			}
		}
	}
	claims, _ := json.Marshal(c)
	footer, _ := json.Marshal(map[string]string{"kid": kid})
	tok, err := paseto.NewTokenFromClaimsJSON(claims, footer)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tok.SetIssuer("hived-keeper")
	tok.SetNotBefore(now)
	tok.SetExpiration(now.Add(10 * time.Minute))
	return tok.V4Sign(key, nil)
}

// tlsRT sends a bearer value over its own TLS transport.
type tlsRT struct {
	key string
	tr  *http.Transport
}

func (b tlsRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.key != "" {
		r.Header.Set("Authorization", "Bearer "+b.key)
	}
	return b.tr.RoundTrip(r)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// TestSPIFFE runs issue #26 against the binary on Postgres: with a spiffe
// block, a hive whose Keeper has a SPIFFE ID reads over the mTLS listener
// with its run token; its token is refused on the main listener, other
// peers fail the handshake, and a hive without a SPIFFE ID and client keys
// keep working on the main listener as before (ADR-0021).
func TestSPIFFE(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ca, err := spiffefake.NewCA("example.org")
	if err != nil {
		t.Fatal(err)
	}
	wl, err := spiffefake.Start(ca)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	const stewardID, keeperID = "spiffe://example.org/steward/e2e", "spiffe://example.org/hived/acme/keeper"
	if _, err := wl.SetSVID(stewardID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	acmeKey, plainKey := paseto.NewV4AsymmetricSecretKey(), paseto.NewV4AsymmetricSecretKey()
	mtlsAddr := freeAddr(t)
	u := newSharedSetup(t)
	s := u.start(t, fmt.Sprintf(`trusted_issuers:
  - hive: acme
    spiffe_id: %s
    keys: [{kid: acme-1, public_key_hex: %q}]
  - hive: plain
    keys: [{kid: plain-1, public_key_hex: %q}]
spiffe:
  trust_domain: example.org
  socket: %s
  listen: %q
`, keeperID, acmeKey.Public().ExportHex(), plainKey.Public().ExportHex(), wl.Addr, mtlsAddr))
	if logs := s.logs.String(); !strings.Contains(logs, `msg="spiffe mTLS listener"`) || !strings.Contains(logs, "svid="+stewardID) {
		t.Errorf("start-up log: %s", logs)
	}

	ada := s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada"})
	s.mustCreate(t, "/v1/entries", ada, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": "Terse answers."}})
	for _, hive := range []string{"acme", "plain"} {
		if code := s.call(t, "POST", "/v1/agents/hived", ada, map[string]any{"agent_id": "lane-" + hive, "hive": hive, "colony": "research", "agent": "profile-lane"}, nil); code != 201 {
			t.Fatalf("bind %s: %d", hive, code)
		}
	}
	var issued struct {
		Key string `json:"key"`
	}
	if code := s.call(t, "POST", "/v1/agents", ada, map[string]any{"agent_id": "codex"}, &issued); code != 201 {
		t.Fatalf("key: %d", code)
	}
	acmeTok, plainTok := runToken(t, acmeKey, "acme-1", "acme"), runToken(t, plainKey, "plain-1", "plain")

	// The Keeper's side of mTLS: its SVID, and StewarD's ID checked.
	transport := func(id string, notAfter time.Time) *http.Transport {
		t.Helper()
		bundles := x509bundle.NewSet(ca.Bundle())
		authorize := tlsconfig.AuthorizeID(spiffeid.RequireFromString(stewardID))
		var cfg *tls.Config
		if id == "" {
			cfg = tlsconfig.TLSClientConfig(bundles, authorize)
		} else {
			svid, err := ca.SVID(id, notAfter)
			if err != nil {
				t.Fatal(err)
			}
			src := spiffefake.Static{SVID: svid, Bundles: bundles}
			cfg = tlsconfig.MTLSClientConfig(src, src, authorize)
		}
		return &http.Transport{TLSClientConfig: cfg}
	}
	keeper := transport(keeperID, time.Now().Add(time.Hour))
	mtlsBase := "https://" + mtlsAddr
	over := func(base string, tr *http.Transport, cred string) (*mcp.ClientSession, error) {
		var rt http.RoundTripper = bearerRT{cred}
		if tr != nil {
			rt = tlsRT{cred, tr}
		}
		mt := &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: &http.Client{Transport: rt, Timeout: 10 * time.Second}}
		return mcp.NewClient(&mcp.Implementation{Name: "keeper", Version: "1"}, nil).Connect(ctx, mt, nil)
	}
	read := func(name, base string, tr *http.Transport, cred string) view {
		t.Helper()
		cs, err := over(base, tr, cred)
		if err != nil {
			t.Fatalf("%s: connect: %v", name, err)
		}
		defer cs.Close()
		return resolveVia(t, ctx, cs, name)
	}

	if v := read("acme over mTLS", mtlsBase, keeper, acmeTok); v.Access.Decision != "delivered" || !has(v, "Terse answers.") || v.AgentID != "lane-acme" {
		t.Errorf("acme over mTLS: %s %+v", texts(v), v.Access)
	}
	if v := read("acme on the main listener", s.base, nil, acmeTok); v.Access.Decision != "denied" || len(v.Entries) != 0 {
		t.Errorf("acme on the main listener: %+v", v.Access)
	}
	if v := read("plain on the main listener", s.base, nil, plainTok); v.Access.Decision != "delivered" || !has(v, "Terse answers.") {
		t.Errorf("hive without a SPIFFE ID, main listener: %+v", v.Access)
	}
	if v := read("client key on the main listener", s.base, nil, issued.Key); v.Access.Decision != "delivered" {
		t.Errorf("client key, main listener: %+v", v.Access)
	}
	if v := read("plain over mTLS", mtlsBase, keeper, plainTok); v.Access.Decision != "denied" {
		t.Errorf("hive without a SPIFFE ID over mTLS: %+v", v.Access)
	}
	if v := read("client key over mTLS", mtlsBase, keeper, issued.Key); v.Access.Decision != "denied" {
		t.Errorf("client key over mTLS: %+v", v.Access)
	}

	// The handshake fails for any other peer.
	for name, tr := range map[string]*http.Transport{
		"a peer not in the allowlist": transport("spiffe://example.org/hived/beta/keeper", time.Now().Add(time.Hour)),
		"no client certificate":       transport("", time.Time{}),
		"an expired SVID":             transport(keeperID, time.Now().Add(-time.Minute)),
	} {
		if cs, err := over(mtlsBase, tr, acmeTok); err == nil {
			cs.Close()
			t.Errorf("%s: connected", name)
		}
	}

	// The mTLS listener serves only /mcp and the probes.
	hc := &http.Client{Transport: keeper, Timeout: 5 * time.Second}
	for path, want := range map[string]int{"/healthz": 200, "/readyz": 200, "/v1/me": 404, "/": 404} {
		resp, err := hc.Get(mtlsBase + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s over mTLS: %d, want %d", path, resp.StatusCode, want)
		}
	}

	// The reads are in Ada's ledger, named by the Run, not by the peer.
	var out struct{ Events []event }
	if code := s.call(t, "GET", "/v1/ledger", ada, nil, &out); code != 200 {
		t.Fatalf("ledger: %d", code)
	}
	purposes := map[string]bool{}
	for _, e := range out.Events {
		purposes[e.Purpose] = true
		if e.Purpose == "acme over mTLS" && (e.Client != "hived:profile-lane@1.2.0" || e.SessionID != "run-7" || e.AgentID != "lane-acme") {
			t.Errorf("the mTLS read is recorded as %+v", e)
		}
	}
	if !purposes["acme over mTLS"] || !purposes["plain on the main listener"] {
		t.Errorf("ledger purposes: %v", purposes)
	}
	if logs := s.logs.String(); !strings.Contains(logs, "peer="+keeperID) {
		t.Errorf("the peer of mTLS requests is not logged: %s", logs)
	}
}

// TestSPIFFEOffByDefault: without a spiffe block there is no second
// listener and a hive's run token reads on the main listener, as before.
func TestSPIFFEOffByDefault(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	key := paseto.NewV4AsymmetricSecretKey()
	u := newSharedSetup(t)
	s := u.start(t, fmt.Sprintf("trusted_issuers:\n  - hive: acme\n    keys: [{kid: acme-1, public_key_hex: %q}]\n", key.Public().ExportHex()))
	if strings.Contains(strings.ToLower(s.logs.String()), "spiffe") {
		t.Errorf("start-up mentions SPIFFE without a spiffe block: %s", s.logs.String())
	}
	ada := s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada"})
	s.mustCreate(t, "/v1/entries", ada, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": "Terse answers."}})
	if code := s.call(t, "POST", "/v1/agents/hived", ada, map[string]any{"agent_id": "lane", "hive": "acme", "colony": "research", "agent": "profile-lane"}, nil); code != 201 {
		t.Fatalf("bind: %d", code)
	}
	// A forged peer header changes nothing on the main listener.
	tr := &mcp.StreamableClientTransport{Endpoint: s.base + "/mcp", HTTPClient: &http.Client{Transport: headerRT{
		bearerRT{runToken(t, key, "acme-1", "acme")}, "X-Steward-Spiffe-Peer", "spiffe://example.org/hived/acme/keeper"}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "keeper", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if v := resolveVia(t, ctx, cs, "run"); v.Access.Decision != "delivered" || !has(v, "Terse answers.") {
		t.Errorf("run token on the main listener: %+v", v.Access)
	}
}

type headerRT struct {
	next        http.RoundTripper
	name, value string
}

func (h headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(h.name, h.value)
	return h.next.RoundTrip(r)
}
