package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const shared = `
mode: shared
listen: ":7474"
public_url: https://steward.example.org
database:
  url_env: STEWARD_TEST_DB_URL
oidc:
  issuer: https://idp.example.org/realms/acme
  client_id: steward
  client_secret_file: /run/secrets/oidc
  allowed_groups: [steward-users]
  extra_scopes: [groups]
roles:
  org_admin: [steward-admins]
  teams:
    platform:
      members: [team-platform]
      admins: [team-platform-leads]
trusted_issuers:
  - hive: acme
    keys:
      - kid: k1
        public_key_hex: "` + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + `"
`

func TestParseShared(t *testing.T) {
	c, err := Parse([]byte(shared))
	if err != nil {
		t.Fatal(err)
	}
	rc := c.RoleConfig()
	if c.Mode != ModeShared || c.OIDC.GroupsClaim != "groups" || len(rc.AllowedGroups) != 1 ||
		rc.Teams["platform"].Admins[0] != "team-platform-leads" || c.PublicBase() != "https://steward.example.org" ||
		len(c.OIDC.ExtraScopes) != 1 || c.OIDC.ExtraScopes[0] != "groups" {
		t.Errorf("config = %+v", c)
	}
}

func TestRunTokens(t *testing.T) {
	c, err := Parse([]byte(shared))
	if err != nil {
		t.Fatal(err)
	}
	runs, err := c.RunTokens()
	if err != nil || !runs.Trusts("acme") || runs.Trusts("globex") {
		t.Errorf("run tokens = %v, %v", runs, err)
	}
	c.TrustedIssuers = nil
	if runs, err := c.RunTokens(); runs != nil || err != nil || runs.Trusts("acme") {
		t.Errorf("without issuers = %v, %v", runs, err)
	}
}

func TestParseDefaultsToLocal(t *testing.T) {
	for _, in := range []string{"", "mode: local\n", "listen: 127.0.0.1:9000\n", "listen: \"[::1]:9000\"\n"} {
		c, err := Parse([]byte(in))
		if err != nil || c.Mode != ModeLocal || c.Listen == "" {
			t.Errorf("%q: %+v %v", in, c, err)
		}
	}
}

func TestParseRefusals(t *testing.T) {
	tests := []struct{ name, edit, want string }{
		{"unknown key", "mode: shared\n", "field colour not found"},
		{"local on all interfaces", "", "loopback"},
		{"no public url", "public_url: https://steward.example.org", "public_url"},
		{"http public url", "https://steward.example.org", "must use https"},
		{"public url with path", "https://steward.example.org", "no path"},
		{"both database sources", "url_env: STEWARD_TEST_DB_URL", "exactly one"},
		{"no database", "url_env: STEWARD_TEST_DB_URL", "exactly one"},
		{"no client secret", "client_secret_file: /run/secrets/oidc", "client_secret_file are required"},
		{"http issuer", "https://idp.example.org/realms/acme", "must be an https URL"},
		{"empty group name", "admins: [team-platform-leads]", "roles"},
		{"bad key", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "64 hex"},
		{"bad mode", "mode: shared", "use local or shared"},
		{"bad extra scope", "extra_scopes: [groups]", "oidc.extra_scopes"},
		{"encryption without a key", "mode: shared\n", "key_file is required"},
		{"encryption in local mode", "", "shared mode"},
	}
	repl := map[string]string{
		"unknown key":              "mode: shared\ncolour: blue\n",
		"local on all interfaces":  "mode: local\nlisten: \":7474\"\n",
		"no public url":            "",
		"http public url":          "http://steward.example.org",
		"public url with path":     "https://steward.example.org/steward",
		"both database sources":    "url_env: STEWARD_TEST_DB_URL\n  url_file: /x",
		"no database":              "",
		"no client secret":         "",
		"http issuer":              "http://idp.example.org/realms/acme",
		"bad extra scope":          "extra_scopes: [\"two words\"]",
		"empty group name":         "admins: [\"\"]",
		"bad key":                  "abcd",
		"encryption without a key": "mode: shared\nencryption: {additional_key_files: [/x]}\n",
		"encryption in local mode": "mode: local\nencryption: {key_file: /x}\n",
		"bad mode":                 "mode: cluster",
	}
	// A group may map to several teams since M9 (ADR-0023).
	if _, err := Parse([]byte(strings.Replace(shared, "admins: [team-platform-leads]",
		"admins: [team-platform-leads]\n    data:\n      members: [team-platform]", 1))); err != nil {
		t.Errorf("group in two teams: %v", err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := shared
			if tt.edit == "" {
				in = repl[tt.name]
			} else {
				if !strings.Contains(in, tt.edit) {
					t.Fatalf("fixture lacks %q", tt.edit)
				}
				in = strings.Replace(in, tt.edit, repl[tt.name], 1)
			}
			_, err := Parse([]byte(in))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestSecretsAreReadNotEchoed(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "oidc")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Parse([]byte(strings.Replace(shared, "/run/secrets/oidc", secret, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := c.ClientSecret(); err != nil || s != "s3cret" {
		t.Errorf("secret = %q, %v", s, err)
	}
	t.Setenv("STEWARD_TEST_DB_URL", "")
	if _, err := c.DatabaseURL(); err == nil || !strings.Contains(err.Error(), "STEWARD_TEST_DB_URL is empty") {
		t.Errorf("empty env: %v", err)
	}
	t.Setenv("STEWARD_TEST_DB_URL", "postgres://u:pw@db/steward")
	if u, err := c.DatabaseURL(); err != nil || u != "postgres://u:pw@db/steward" {
		t.Errorf("url = %q, %v", u, err)
	}
	if err := os.WriteFile(secret, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ClientSecret(); err == nil {
		t.Error("empty secret file accepted")
	}
}

func TestEncryptionKeys(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	k1 := write("k1", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=\n")
	k2 := write("k2", "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI=")
	bad := write("bad", "not-a-key-but-secret")
	keys := func(enc string) error {
		t.Helper()
		c, err := Parse([]byte(shared + enc))
		if err != nil {
			t.Fatal(err)
		}
		r, err := c.Keys()
		if err == nil && (r == nil) != (enc == "") {
			t.Errorf("%q: keyring %v", enc, r)
		}
		return err
	}
	for _, enc := range []string{"", "encryption: {key_file: " + k1 + "}\n",
		"encryption:\n  key_file: " + k2 + "\n  additional_key_files: [" + k1 + "]\n"} {
		if err := keys(enc); err != nil {
			t.Errorf("%q: %v", enc, err)
		}
	}
	for enc, want := range map[string]string{
		"encryption: {key_file: " + bad + "}\n":                                     bad,
		"encryption: {key_file: " + dir + "/none}\n":                                "encryption.key_file",
		"encryption: {key_file: " + k1 + ", additional_key_files: [" + bad + "]}\n": "additional_key_files",
		"encryption: {key_file: " + k1 + ", additional_key_files: [" + k1 + "]}\n":  "given twice",
	} {
		if err := keys(enc); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "not-a-key") {
			t.Errorf("%q: %v", enc, err)
		}
	}
}

func TestSPIFFE(t *testing.T) {
	with := func(spiffe, id string) string {
		in := shared + spiffe
		if id != "" {
			in = strings.Replace(in, "  - hive: acme\n", "  - hive: acme\n    spiffe_id: "+id+"\n", 1)
		}
		return in
	}
	block := "spiffe:\n  trust_domain: example.org\n  listen: \":7475\"\n"
	keeper := "spiffe://example.org/hived/acme/keeper"
	c, err := Parse([]byte(with(block, keeper)))
	if err != nil {
		t.Fatal(err)
	}
	runs, err := c.RunTokens()
	if err != nil || runs.SPIFFEID("acme") != keeper {
		t.Errorf("run tokens: %v %v", runs.SPIFFEIDs(), err)
	}
	t.Setenv(SocketEnv, "unix:///run/spire/agent.sock")
	if s, err := c.SPIFFESocket(); err != nil || s != "unix:///run/spire/agent.sock" {
		t.Errorf("socket from env = %q %v", s, err)
	}
	c.SPIFFE.Socket = "unix:///x.sock"
	if s, _ := c.SPIFFESocket(); s != "unix:///x.sock" {
		t.Errorf("socket from config = %q", s)
	}
	t.Setenv(SocketEnv, "")
	c.SPIFFE.Socket = ""
	if _, err := c.SPIFFESocket(); err == nil || !strings.Contains(err.Error(), SocketEnv) {
		t.Errorf("no socket: %v", err)
	}

	// Without a spiffe block nothing changes: no listener, no SPIFFE IDs.
	if c, err := Parse([]byte(shared)); err != nil || c.SPIFFE != nil {
		t.Errorf("default: %+v %v", c.SPIFFE, err)
	} else if runs, _ := c.RunTokens(); len(runs.SPIFFEIDs()) != 0 {
		t.Errorf("default SPIFFE IDs: %v", runs.SPIFFEIDs())
	}

	for name, c := range map[string]struct{ in, want string }{
		"spiffe_id without a block":  {with("", keeper), "needs a spiffe block"},
		"id in another trust domain": {with(block, "spiffe://other.org/hived/acme/keeper"), "not in the trust domain"},
		"not a SPIFFE ID":            {with(block, "https://example.org/keeper"), "not a SPIFFE ID"},
		"no trust domain":            {with("spiffe:\n  listen: \":7475\"\n", keeper), "spiffe.trust_domain"},
		"bad trust domain":           {with("spiffe:\n  trust_domain: \"Example Org\"\n  listen: \":7475\"\n", keeper), "spiffe.trust_domain"},
		"no listen":                  {with("spiffe:\n  trust_domain: example.org\n", keeper), "spiffe.listen"},
		"the main listener":          {with("spiffe:\n  trust_domain: example.org\n  listen: \":7474\"\n", keeper), "must differ from listen"},
		"no Keeper with a SPIFFE ID": {with(block, ""), "would accept nobody"},
		"local mode":                 {"mode: local\nspiffe: {trust_domain: example.org, listen: \":7475\"}\n", "spiffe is for shared mode"},
	} {
		if _, err := Parse([]byte(c.in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestPDP(t *testing.T) {
	c, err := Parse([]byte(shared))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := c.Policy(); p != nil || err != nil {
		t.Errorf("without pdp: %v %v", p, err)
	}
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("pdp-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Parse([]byte(shared + "pdp:\n  url: https://pdp.example.org/\n  token_file: " + tok + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Policy()
	if err != nil || p.BaseURL != "https://pdp.example.org" || p.Timeout != 2*time.Second || p.CacheTTL != 0 || !p.Batch || p.Token != "pdp-secret" {
		t.Errorf("defaults: %+v %v", p, err)
	}
	c, err = Parse([]byte(shared + "pdp: {url: 'http://127.0.0.1:8181', timeout: 500ms, cache_ttl: 30s, batch: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := c.Policy(); p.Timeout != 500*time.Millisecond || p.CacheTTL != 30*time.Second || p.Batch {
		t.Errorf("set: %+v", p)
	}
	for in, want := range map[string]string{
		"pdp: {url: 'http://pdp.example.org'}\n":       "must be an https URL",
		"pdp: {url: ''}\n":                             "must be an https URL",
		"pdp: {url: 'https://pdp.example.org/?x=1'}\n": "no query",
		"pdp: {url: 'https://u:p@pdp.example.org'}\n":  "must be an https URL",
		"pdp: {url: 'https://pdp', timeout: 31s}\n":    "pdp.timeout",
		"pdp: {url: 'https://pdp', timeout: -1s}\n":    "pdp.timeout",
		"pdp: {url: 'https://pdp', cache_ttl: 2h}\n":   "pdp.cache_ttl",
		"pdp: {url: 'https://pdp', cache_ttl: -1s}\n":  "pdp.cache_ttl",
		"pdp: {url: 'https://pdp', endpoint: '/x'}\n":  "field endpoint not found",
	} {
		if _, err := Parse([]byte(shared + in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
	if _, err := Parse([]byte("mode: local\npdp: {url: 'https://pdp'}\n")); err == nil || !strings.Contains(err.Error(), "shared mode") {
		t.Errorf("local mode: %v", err)
	}
	c, _ = Parse([]byte(shared + "pdp: {url: 'https://pdp', token_file: /nonexistent/token}\n"))
	if _, err := c.Policy(); err == nil || !strings.Contains(err.Error(), "pdp.token_file") {
		t.Errorf("missing token file: %v", err)
	}
}
