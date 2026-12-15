package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		{"group in two teams", "admins: [team-platform-leads]", "roles"},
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
		"group in two teams":       "admins: [team-platform-leads]\n    data:\n      members: [team-platform]",
		"bad key":                  "abcd",
		"encryption without a key": "mode: shared\nencryption: {additional_key_files: [/x]}\n",
		"encryption in local mode": "mode: local\nencryption: {key_file: /x}\n",
		"bad mode":                 "mode: cluster",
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
