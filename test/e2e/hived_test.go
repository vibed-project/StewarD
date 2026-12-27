//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"testing"
	"time"

	"aidanwoods.dev/go-paseto"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/oidcfake"
)

// TestM4HivedSeveralUsers: two users bind the same hiveD agent (ADR-0015,
// amended). A run token naming a person by onBehalfOf and onBehalfOfIss
// reads that person's profile, into that person's ledger; a token naming
// someone without a binding, the same subject at another issuer, or no
// one at all gets nothing, and so does a token without aud steward.
func TestM4HivedSeveralUsers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	key := paseto.NewV4AsymmetricSecretKey()
	s := newSharedSetup(t).start(t, `trusted_issuers:
  - hive: acme
    keys: [{kid: acme-1, public_key_hex: "`+key.Public().ExportHex()+`"}]
`)
	ada := s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada"})
	bo := s.signIn(t, oidcfake.Identity{Subject: "bo", Name: "Bo"})
	bind := map[string]any{"agent_id": "profile-lane", "hive": "acme", "colony": "research", "agent": "profile-lane"}
	for name, cookie := range map[string]string{"ada": ada, "bo": bo} {
		s.mustCreate(t, "/v1/entries", cookie, map[string]any{"scope": "user", "category": "style", "key": "tone",
			"value": map[string]any{"text": "Tone of " + name + "."}})
		if code := s.call(t, "POST", "/v1/agents/hived", cookie, bind, nil); code != 201 {
			t.Fatalf("%s binds: %d", name, code)
		}
	}
	if code := s.call(t, "POST", "/v1/agents/hived", ada, bind, nil); code != 409 {
		t.Errorf("ada binds the same agent twice: %d", code)
	}

	read := func(purpose, tok string) view {
		t.Helper()
		mt := &mcp.StreamableClientTransport{Endpoint: s.base + "/mcp",
			HTTPClient: &http.Client{Transport: bearerRT{tok}, Timeout: 10 * time.Second}}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "keeper", Version: "1"}, nil).Connect(ctx, mt, nil)
		if err != nil {
			t.Fatalf("%s: connect: %v", purpose, err)
		}
		defer cs.Close()
		return resolveVia(t, ctx, cs, purpose)
	}
	obo := func(iss, sub string) map[string]any { return map[string]any{"onBehalfOf": sub, "onBehalfOfIss": iss} }
	for _, c := range []struct {
		purpose string
		claims  map[string]any
		want    string // the one entry delivered, or "" for denied
	}{
		{"for ada", obo(s.idp.URL, "ada"), "Tone of ada."},
		{"for bo", obo(s.idp.URL, "bo"), "Tone of bo."},
		{"for cy, who bound nothing", obo(s.idp.URL, "cy"), ""},
		{"for ada at another issuer", obo("https://elsewhere.example", "ada"), ""},
		{"for nobody, two bindings", nil, ""},
		{"onBehalfOf without its issuer", map[string]any{"onBehalfOf": "ada"}, ""},
		{"from a Keeper without aud", map[string]any{"aud": nil, "onBehalfOf": "ada", "onBehalfOfIss": s.idp.URL}, ""},
		{"minted for mindD", map[string]any{"aud": "mindd", "onBehalfOf": "ada", "onBehalfOfIss": s.idp.URL}, ""},
	} {
		v := read(c.purpose, runToken(t, key, "acme-1", "acme", c.claims))
		switch {
		case c.want == "" && (v.Access.Decision != "denied" || len(v.Entries) != 0):
			t.Errorf("%s: %s %+v", c.purpose, texts(v), v.Access)
		case c.want != "" && (v.Access.Decision != "delivered" || len(v.Entries) != 1 || !has(v, c.want)):
			t.Errorf("%s: %s %+v", c.purpose, texts(v), v.Access)
		}
	}

	// Each read is in its own user's ledger only.
	for name, cookie := range map[string]string{"ada": ada, "bo": bo} {
		var out struct{ Events []event }
		if code := s.call(t, "GET", "/v1/ledger", cookie, nil, &out); code != 200 {
			t.Fatalf("%s's ledger: %d", name, code)
		}
		if len(out.Events) != 1 || out.Events[0].Purpose != "for "+name || out.Events[0].Client != "hived:profile-lane@1.2.0" {
			t.Errorf("%s's ledger: %+v", name, out.Events)
		}
	}

	// Once bo revokes, a token naming no one reads ada's profile again,
	// as with one binding before.
	if code := s.call(t, "POST", "/v1/agents/profile-lane/revoke", bo, nil, nil); code != 200 {
		t.Fatalf("bo revokes: %d", code)
	}
	if v := read("for nobody, one binding", runToken(t, key, "acme-1", "acme")); v.Access.Decision != "delivered" || !has(v, "Tone of ada.") {
		t.Errorf("for nobody, one binding: %s %+v", texts(v), v.Access)
	}
	if v := read("for bo, revoked", runToken(t, key, "acme-1", "acme", obo(s.idp.URL, "bo"))); v.Access.Decision != "denied" {
		t.Errorf("for bo, revoked: %+v", v.Access)
	}
}
