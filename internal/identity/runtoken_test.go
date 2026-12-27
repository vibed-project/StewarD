package identity

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aidanwoods.dev/go-paseto"

	"github.com/vibed-project/StewarD/internal/store"
)

// keeper signs run tokens the way hiveD's Keeper does
// (hiveD/internal/identity/token.go): claims use, hive, colony, agent,
// agentVersion, run, session, attempt; aud steward; iss hived-keeper;
// kid in the footer.
type keeper struct {
	hive, kid string
	key       paseto.V4AsymmetricSecretKey
}

func newKeeper(hive, kid string) keeper {
	return keeper{hive: hive, kid: kid, key: paseto.NewV4AsymmetricSecretKey()}
}

func (k keeper) trusted() TrustedHive {
	return TrustedHive{Hive: k.hive, Keys: []TrustedKey{{KID: k.kid, PublicKeyHex: k.key.Public().ExportHex()}}}
}

type tokenOpts struct {
	claims  map[string]any // overrides
	iss     string
	nbf     time.Time
	exp     time.Time
	kid     string
	signKey *paseto.V4AsymmetricSecretKey
}

func (k keeper) sign(t *testing.T, o tokenOpts) string {
	t.Helper()
	c := map[string]any{"use": "run", "hive": k.hive, "colony": "research", "agent": "profile-lane",
		"agentVersion": "1.2.0", "run": "run-42", "session": "s-1", "attempt": 1, "aud": RunTokenAudience}
	for key, v := range o.claims {
		if v == nil {
			delete(c, key)
		} else {
			c[key] = v
		}
	}
	raw, _ := json.Marshal(c)
	kid := k.kid
	if o.kid != "" {
		kid = o.kid
	}
	footer, _ := json.Marshal(map[string]string{"kid": kid})
	tok, err := paseto.NewTokenFromClaimsJSON(raw, footer)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	iss, nbf, exp := RunTokenIssuer, now, now.Add(time.Hour)
	if o.iss != "" {
		iss = o.iss
	}
	if !o.nbf.IsZero() {
		nbf = o.nbf
	}
	if !o.exp.IsZero() {
		exp = o.exp
	}
	tok.SetIssuer(iss)
	tok.SetSubject("run-42")
	tok.SetIssuedAt(now)
	tok.SetNotBefore(nbf)
	tok.SetExpiration(exp)
	key := k.key
	if o.signKey != nil {
		key = *o.signKey
	}
	return tok.V4Sign(key, nil)
}

func TestRunTokenVerify(t *testing.T) {
	acme := newKeeper("acme", "k1")
	other := newKeeper("globex", "g1")
	v, err := NewRunTokens([]TrustedHive{acme.trusted(), other.trusted()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := v.Verify(acme.sign(t, tokenOpts{}))
	if err != nil || c.HivedAgent != (store.HivedAgent{Hive: "acme", Colony: "research", Agent: "profile-lane"}) ||
		c.Run != "run-42" || c.Client() != "hived:profile-lane@1.2.0" || c.OnBehalfOf != "" {
		t.Fatalf("valid token = %+v, %v", c, err)
	}
	if c, err := v.Verify(acme.sign(t, tokenOpts{claims: map[string]any{"onBehalfOf": "ada", "onBehalfOfIss": "https://idp"}})); err != nil ||
		c.OnBehalfOf != "ada" || c.OnBehalfOfIss != "https://idp" {
		t.Errorf("onBehalfOf = %+v, %v", c, err)
	}
	stranger := paseto.NewV4AsymmetricSecretKey()
	now := time.Now()
	tok := acme.sign(t, tokenOpts{})
	tests := map[string]string{
		"unknown kid":                  acme.sign(t, tokenOpts{kid: "k9"}),
		"signed by another key":        acme.sign(t, tokenOpts{signKey: &stranger}),
		"other hive's key, acme claim": other.sign(t, tokenOpts{claims: map[string]any{"hive": "acme"}}),
		"wrong issuer":                 acme.sign(t, tokenOpts{iss: "mindd"}),
		"operator token":               acme.sign(t, tokenOpts{claims: map[string]any{"use": "operator"}}),
		"bootstrap token":              acme.sign(t, tokenOpts{claims: map[string]any{"use": "bootstrap"}}),
		"no agent":                     acme.sign(t, tokenOpts{claims: map[string]any{"agent": nil}}),
		"no run":                       acme.sign(t, tokenOpts{claims: map[string]any{"run": nil}}),
		"expired beyond skew":          acme.sign(t, tokenOpts{nbf: now.Add(-2 * time.Hour), exp: now.Add(-61 * time.Second)}),
		"not yet valid beyond skew":    acme.sign(t, tokenOpts{nbf: now.Add(2 * time.Minute)}),
		"tampered":                     tok[:len(tok)-8] + "AAAAAAAA",
		"too large":                    RunTokenPrefix + strings.Repeat("A", maxRunTokenBytes),
		"not a run token":              "stwd_abc",
		"no audience":                  acme.sign(t, tokenOpts{claims: map[string]any{"aud": nil}}),
		"empty audience":               acme.sign(t, tokenOpts{claims: map[string]any{"aud": ""}}),
		"audience as a list":           acme.sign(t, tokenOpts{claims: map[string]any{"aud": []string{"steward"}}}),
		"audience list of two":         acme.sign(t, tokenOpts{claims: map[string]any{"aud": []string{"steward", "mindd"}}}),
		"audience not a string":        acme.sign(t, tokenOpts{claims: map[string]any{"aud": 1}}),
		"audience of another case":     acme.sign(t, tokenOpts{claims: map[string]any{"aud": "StewarD"}}),
		"token for the Keeper":         acme.sign(t, tokenOpts{claims: map[string]any{"aud": "hived"}}),
		"token for vibeD":              acme.sign(t, tokenOpts{claims: map[string]any{"aud": "vibed"}}),
		"token for mindD":              acme.sign(t, tokenOpts{claims: map[string]any{"aud": "mindd"}}),
		"token for routeD":             acme.sign(t, tokenOpts{claims: map[string]any{"aud": "routed"}}),
		"token for a Tool":             acme.sign(t, tokenOpts{claims: map[string]any{"aud": "tool:acme/x"}}),
		"onBehalfOf without issuer":    acme.sign(t, tokenOpts{claims: map[string]any{"onBehalfOf": "ada"}}),
		"onBehalfOfIss without sub":    acme.sign(t, tokenOpts{claims: map[string]any{"onBehalfOfIss": "https://idp"}}),
	}
	for name, tok := range tests {
		if _, err := v.Verify(tok); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), tok) {
			t.Errorf("%s: error echoes the token", name)
		}
	}
	for name, o := range map[string]tokenOpts{
		"expired within skew":       {nbf: now.Add(-2 * time.Hour), exp: now.Add(-30 * time.Second)},
		"not yet valid within skew": {nbf: now.Add(30 * time.Second)},
		"no agent version":          {claims: map[string]any{"agentVersion": nil}},
	} {
		if _, err := v.Verify(acme.sign(t, o)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	var none *RunTokens
	if _, err := none.Verify(tok); err == nil {
		t.Error("no trusted issuers: accepted")
	}
}

func TestNewRunTokensRefusesBadConfig(t *testing.T) {
	k := newKeeper("acme", "k1")
	for name, hs := range map[string][]TrustedHive{
		"bad hive":     {{Hive: "../x", Keys: k.trusted().Keys}},
		"no keys":      {{Hive: "acme"}},
		"bad key":      {{Hive: "acme", Keys: []TrustedKey{{KID: "k1", PublicKeyHex: "abcd"}}}},
		"kid twice":    {k.trusted(), {Hive: "globex", Keys: k.trusted().Keys}},
		"hive twice":   {k.trusted(), {Hive: "acme", Keys: []TrustedKey{{KID: "k2", PublicKeyHex: k.trusted().Keys[0].PublicKeyHex}}}},
		"kid is empty": {{Hive: "acme", Keys: []TrustedKey{{PublicKeyHex: k.trusted().Keys[0].PublicKeyHex}}}},
	} {
		if _, err := NewRunTokens(hs, nil); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), k.trusted().Keys[0].PublicKeyHex) {
			t.Errorf("%s: error echoes the key", name)
		}
	}
}

// A run token authenticates as its binding, in the binding's state, with
// the Run as session and the agent as client (spec/access.md).
func TestSharedKeysWithRunTokens(t *testing.T) {
	s := openStore(t)
	acme := newKeeper("acme", "k1")
	runs, err := NewRunTokens([]TrustedHive{acme.trusted()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := UserOwnerID("https://idp", "ada")
	if _, err := s.UpsertUser(ctx, store.User{OwnerID: owner, Issuer: "https://idp", Subject: "ada", Name: "Ada"}); err != nil {
		t.Fatal(err)
	}
	auth := SharedKeys{Runs: runs}
	tok := acme.sign(t, tokenOpts{})
	check := func(name string, cred string, want KeyCheck, wantOwner string) Authentication {
		t.Helper()
		a, err := auth.Authenticate(ctx, s, cred, "")
		if err != nil || a.Check != want || a.OwnerID != wantOwner {
			t.Errorf("%s: %+v, %v; want %s for %q", name, a, err, want, wantOwner)
		}
		return a
	}
	check("unbound", tok, KeyUnknown, "")

	h, _ := NewBindingHash()
	agent := store.HivedAgent{Hive: "acme", Colony: "research", Agent: "profile-lane"}
	k, err := s.CreateKey(ctx, owner, store.ClientKey{AgentID: "mind-profile", KeyHash: h, Fingerprint: Fingerprint(h),
		Status: store.KeyApproved, Origin: store.KeyOriginHived, Client: "hived", Hived: &agent})
	if err != nil {
		t.Fatal(err)
	}
	a := check("bound", tok, KeyApproved, owner)
	if a.Key == nil || a.Key.ID != k.ID || a.Key.AgentID != "mind-profile" || a.Client != "hived:profile-lane@1.2.0" || a.SessionID != "run-42" {
		t.Errorf("bound: %+v", a)
	}
	obo := func(iss, sub string) string {
		return acme.sign(t, tokenOpts{claims: map[string]any{"onBehalfOf": sub, "onBehalfOfIss": iss}})
	}
	check("onBehalfOf the bound user", obo("https://idp", "ada"), KeyApproved, owner)
	check("onBehalfOf another user", obo("https://idp", "bo"), KeyUnknown, "")
	check("onBehalfOf the same sub at another issuer", obo("https://other-idp", "ada"), KeyUnknown, "")
	check("onBehalfOf without its issuer", acme.sign(t, tokenOpts{claims: map[string]any{"onBehalfOf": "ada"}}), KeyUnknown, "")
	check("token for mindD", acme.sign(t, tokenOpts{claims: map[string]any{"aud": "mindd"}}), KeyUnknown, "")
	check("other colony", acme.sign(t, tokenOpts{claims: map[string]any{"colony": "ops"}}), KeyUnknown, "")
	check("stdio agent mismatch", tok, KeyApproved, owner) // HTTP: the binding decides the agent
	if a, _ := auth.Authenticate(ctx, s, tok, "someone-else"); a.Check != KeyWrongAgent {
		t.Errorf("named another agent: %s", a.Check)
	}
	check("no run tokens configured", tok, KeyApproved, owner)
	if a, _ := (SharedKeys{}).Authenticate(ctx, s, tok, ""); a.Check != KeyUnknown {
		t.Errorf("without trusted issuers: %s", a.Check)
	}
	if a, _ := (OwnerKeys{OwnerID: owner}).Authenticate(ctx, s, tok, ""); a.Check != KeyUnknown {
		t.Errorf("local mode: %s", a.Check)
	}

	if _, err := s.SetUserDisabled(ctx, owner, true); err != nil {
		t.Fatal(err)
	}
	check("disabled user", tok, KeyRevoked, owner)
	if _, err := s.SetUserDisabled(ctx, owner, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeKey(ctx, owner, k.ID); err != nil {
		t.Fatal(err)
	}
	check("revoked binding", tok, KeyRevoked, owner)
}

// Several users may bind one hiveD agent (ADR-0015, amended). A token
// that names a person, by OIDC issuer and subject, reaches that person's
// binding only; a person without one is unknown, never another user's
// binding. A token that names no one works as before while one user has
// the agent bound, and is unknown once several have.
func TestSharedKeysSeveralUsersPerAgent(t *testing.T) {
	s := openStore(t)
	acme := newKeeper("acme", "k1")
	runs, err := NewRunTokens([]TrustedHive{acme.trusted()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const idp, otherIdP = "https://idp", "https://other-idp"
	users := map[string]string{}
	for _, u := range []struct{ name, iss, sub string }{{"ada", idp, "ada"}, {"bo", idp, "bo"}, {"ada-elsewhere", otherIdP, "ada"}, {"cy", idp, "cy"}} {
		owner := UserOwnerID(u.iss, u.sub)
		if _, err := s.UpsertUser(ctx, store.User{OwnerID: owner, Issuer: u.iss, Subject: u.sub, Name: u.name}); err != nil {
			t.Fatal(err)
		}
		users[u.name] = owner
	}
	agent := store.HivedAgent{Hive: "acme", Colony: "research", Agent: "profile-lane"}
	bind := func(name string) store.ClientKey {
		t.Helper()
		h, _ := NewBindingHash()
		a := agent
		k, err := s.CreateKey(ctx, users[name], store.ClientKey{AgentID: "lane-" + name, KeyHash: h, Fingerprint: Fingerprint(h),
			Status: store.KeyApproved, Origin: store.KeyOriginHived, Client: "hived", Hived: &a})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	obo := func(iss, sub string) string {
		return acme.sign(t, tokenOpts{claims: map[string]any{"onBehalfOf": sub, "onBehalfOfIss": iss}})
	}
	nobody := acme.sign(t, tokenOpts{})
	auth := SharedKeys{Runs: runs}
	type want struct {
		check KeyCheck
		owner string
	}
	run := func(stage string, cases map[string]struct {
		tok  string
		want want
	}) {
		t.Helper()
		for name, c := range cases {
			a, err := auth.Authenticate(ctx, s, c.tok, "")
			if err != nil || a.Check != c.want.check || a.OwnerID != c.want.owner {
				t.Errorf("%s, %s: %s for %q, %v; want %s for %q", stage, name, a.Check, a.OwnerID, err, c.want.check, c.want.owner)
			}
			if c.want.owner != "" && (a.Key == nil || a.Key.OwnerID != c.want.owner) {
				t.Errorf("%s, %s: key %+v", stage, name, a.Key)
			}
		}
	}
	type tc = struct {
		tok  string
		want want
	}
	unknown := want{KeyUnknown, ""}

	adaKey := bind("ada")
	run("one binding", map[string]tc{
		"ada":                      {obo(idp, "ada"), want{KeyApproved, users["ada"]}},
		"bo has no binding":        {obo(idp, "bo"), unknown},
		"ada's sub at another iss": {obo(otherIdP, "ada"), unknown},
		"nobody named":             {nobody, want{KeyApproved, users["ada"]}},
	})

	boKey := bind("bo")
	run("two bindings", map[string]tc{
		"ada":                      {obo(idp, "ada"), want{KeyApproved, users["ada"]}},
		"bo":                       {obo(idp, "bo"), want{KeyApproved, users["bo"]}},
		"ada's sub at another iss": {obo(otherIdP, "ada"), unknown},
		"cy has no binding":        {obo(idp, "cy"), unknown},
		"unknown person":           {obo(idp, "zed"), unknown},
		"nobody named":             {nobody, unknown},
	})
	if a, _ := auth.Authenticate(ctx, s, obo(idp, "ada"), ""); a.Key == nil || a.Key.ID != adaKey.ID || a.Key.AgentID != "lane-ada" {
		t.Errorf("ada's token reached %+v", a.Key)
	}
	if a, _ := auth.Authenticate(ctx, s, obo(idp, "bo"), ""); a.Key == nil || a.Key.ID != boKey.ID || a.Key.AgentID != "lane-bo" {
		t.Errorf("bo's token reached %+v", a.Key)
	}

	bind("ada-elsewhere")
	run("same sub at two issuers", map[string]tc{
		"ada":           {obo(idp, "ada"), want{KeyApproved, users["ada"]}},
		"ada elsewhere": {obo(otherIdP, "ada"), want{KeyApproved, users["ada-elsewhere"]}},
	})

	if _, err := s.RevokeKey(ctx, users["bo"], boKey.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetUserDisabled(ctx, users["ada"], true); err != nil {
		t.Fatal(err)
	}
	run("bo revoked, ada disabled", map[string]tc{
		"ada":           {obo(idp, "ada"), want{KeyRevoked, users["ada"]}},
		"bo":            {obo(idp, "bo"), want{KeyRevoked, users["bo"]}},
		"ada elsewhere": {obo(otherIdP, "ada"), want{KeyApproved, users["ada-elsewhere"]}},
		"nobody named":  {nobody, unknown},
	})
	if _, err := s.RevokeKey(ctx, users["ada"], adaKey.ID); err != nil {
		t.Fatal(err)
	}
	run("one binding left", map[string]tc{
		"nobody named": {nobody, want{KeyApproved, users["ada-elsewhere"]}},
		"bo":           {obo(idp, "bo"), want{KeyRevoked, users["bo"]}},
	})
}

// TestSharedKeysWithSPIFFE: a hive with a SPIFFE ID is accepted only over
// mTLS from that ID; over mTLS only run tokens are accepted, and only from
// the peer of their own hive; a hive without one works as before on the
// main listener (ADR-0021).
func TestSharedKeysWithSPIFFE(t *testing.T) {
	s := openStore(t)
	acme, beta, plain := newKeeper("acme", "k1"), newKeeper("beta", "k2"), newKeeper("plain", "k3")
	acmeID, betaID := "spiffe://example.org/hived/acme/keeper", "spiffe://example.org/hived/beta/keeper"
	ta, tb := acme.trusted(), beta.trusted()
	ta.SPIFFEID, tb.SPIFFEID = acmeID, betaID
	runs, err := NewRunTokens([]TrustedHive{ta, tb, plain.trusted()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := runs.SPIFFEIDs(); strings.Join(got, ",") != acmeID+","+betaID {
		t.Errorf("SPIFFEIDs = %v", got)
	}
	owner := UserOwnerID("https://idp", "ada")
	if _, err := s.UpsertUser(ctx, store.User{OwnerID: owner, Issuer: "https://idp", Subject: "ada", Name: "Ada"}); err != nil {
		t.Fatal(err)
	}
	for _, hive := range []string{"acme", "beta", "plain"} {
		h, _ := NewBindingHash()
		agent := store.HivedAgent{Hive: hive, Colony: "research", Agent: "profile-lane"}
		if _, err := s.CreateKey(ctx, owner, store.ClientKey{AgentID: "lane-" + hive, KeyHash: h, Fingerprint: Fingerprint(h),
			Status: store.KeyApproved, Origin: store.KeyOriginHived, Client: "hived", Hived: &agent}); err != nil {
			t.Fatal(err)
		}
	}
	key, _ := MintKey()
	if _, err := s.CreateKey(ctx, owner, store.ClientKey{AgentID: "codex", KeyHash: Hash(key), Fingerprint: Fingerprint(Hash(key)),
		Status: store.KeyApproved, Origin: store.KeyOriginIssued}); err != nil {
		t.Fatal(err)
	}
	auth := SharedKeys{Runs: runs}
	for _, c := range []struct {
		name, peer, cred string
		want             KeyCheck
	}{
		{"acme over mTLS from acme", acmeID, acme.sign(t, tokenOpts{}), KeyApproved},
		{"acme on the main listener", "", acme.sign(t, tokenOpts{}), KeyUnknown},
		{"acme over beta's SVID", betaID, acme.sign(t, tokenOpts{}), KeyUnknown},
		{"beta over mTLS from beta", betaID, beta.sign(t, tokenOpts{}), KeyApproved},
		{"hive without a SPIFFE ID on the main listener", "", plain.sign(t, tokenOpts{}), KeyApproved},
		{"hive without a SPIFFE ID over mTLS", acmeID, plain.sign(t, tokenOpts{}), KeyUnknown},
		{"client key on the main listener", "", key, KeyApproved},
		{"client key over mTLS", acmeID, key, KeyUnknown},
		{"no credential over mTLS", acmeID, "", KeyNone},
		{"expired over mTLS", acmeID, acme.sign(t, tokenOpts{exp: time.Now().Add(-2 * time.Minute)}), KeyUnknown},
		{"wrong issuer over mTLS", acmeID, acme.sign(t, tokenOpts{iss: "someone"}), KeyUnknown},
		{"unknown kid over mTLS", acmeID, acme.sign(t, tokenOpts{kid: "k9"}), KeyUnknown},
		{"onBehalfOf another user over mTLS", acmeID, acme.sign(t, tokenOpts{claims: map[string]any{"onBehalfOf": "bo", "onBehalfOfIss": "https://idp"}}), KeyUnknown},
		{"token for vibeD over mTLS", acmeID, acme.sign(t, tokenOpts{claims: map[string]any{"aud": "vibed"}}), KeyUnknown},
	} {
		a, err := auth.Authenticate(WithPeer(ctx, c.peer), s, c.cred, "")
		if err != nil || a.Check != c.want {
			t.Errorf("%s: %s, %v; want %s", c.name, a.Check, err, c.want)
		}
	}
}
