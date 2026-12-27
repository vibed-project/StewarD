// Package config reads stewardd's configuration file
// (spec/shared-mode.md#configuration). Unknown keys are an error. Secrets
// are never in the file itself: it names the environment variable or file
// that holds them, and error messages never include their values.
package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/vibed-project/StewarD/internal/auth"
	"github.com/vibed-project/StewarD/internal/authz"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/seal"
)

// Modes.
const (
	ModeLocal  = "local"
	ModeShared = "shared"
)

// Config is the whole file.
type Config struct {
	Mode           string          `yaml:"mode"`
	Listen         string          `yaml:"listen"`
	PublicURL      string          `yaml:"public_url"`
	TLS            *TLS            `yaml:"tls"`
	Database       Database        `yaml:"database"`
	OIDC           OIDC            `yaml:"oidc"`
	Roles          Roles           `yaml:"roles"`
	TrustedIssuers []TrustedIssuer `yaml:"trusted_issuers"`
	Encryption     *Encryption     `yaml:"encryption"`
	SPIFFE         *SPIFFE         `yaml:"spiffe"`
	PDP            *PDP            `yaml:"pdp"`
}

// SPIFFE turns on the mTLS listener for hiveD Keepers (ADR-0021).
type SPIFFE struct {
	TrustDomain string `yaml:"trust_domain"`
	// Socket is the Workload API address; empty means the
	// SPIFFE_ENDPOINT_SOCKET environment variable.
	Socket string `yaml:"socket"`
	Listen string `yaml:"listen"`
}

// SocketEnv is the standard variable naming the Workload API socket.
const SocketEnv = "SPIFFE_ENDPOINT_SOCKET"

// SPIFFESocket is the Workload API address: spiffe.socket or SocketEnv.
func (c Config) SPIFFESocket() (string, error) {
	if c.SPIFFE.Socket != "" {
		return c.SPIFFE.Socket, nil
	}
	if v := strings.TrimSpace(os.Getenv(SocketEnv)); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("spiffe: set socket, or the environment variable %s", SocketEnv)
}

// PDP is the optional central policy decision point, asked through the
// AuthZEN API before a resolve delivers entries (ADR-0022). Without it
// StewarD makes no authorization call.
type PDP struct {
	URL       string        `yaml:"url"`
	Timeout   time.Duration `yaml:"timeout"`
	CacheTTL  time.Duration `yaml:"cache_ttl"`
	Batch     *bool         `yaml:"batch"`
	TokenFile string        `yaml:"token_file"`
}

// Limits of the pdp settings.
const (
	MaxPDPTimeout  = 30 * time.Second
	MaxPDPCacheTTL = time.Hour
)

// Policy returns the policy decision point client, or nil without one.
func (c Config) Policy() (*authz.PDP, error) {
	if c.PDP == nil {
		return nil, nil
	}
	p := &authz.PDP{BaseURL: strings.TrimSuffix(c.PDP.URL, "/"), Timeout: c.PDP.Timeout, CacheTTL: c.PDP.CacheTTL,
		Batch: c.PDP.Batch == nil || *c.PDP.Batch, Client: &http.Client{}}
	if c.PDP.TokenFile != "" {
		t, err := readSecret(c.PDP.TokenFile, "pdp.token_file")
		if err != nil {
			return nil, err
		}
		p.Token = t
	}
	return p, nil
}

// RunTokens returns the verifier of hiveD run tokens, or nil when no
// trusted issuers are configured.
func (c Config) RunTokens() (*identity.RunTokens, error) {
	if len(c.TrustedIssuers) == 0 {
		return nil, nil
	}
	hives := make([]identity.TrustedHive, 0, len(c.TrustedIssuers))
	for _, ti := range c.TrustedIssuers {
		h := identity.TrustedHive{Hive: ti.Hive, SPIFFEID: ti.SPIFFEID}
		for _, k := range ti.Keys {
			h.Keys = append(h.Keys, identity.TrustedKey{KID: k.KID, PublicKeyHex: k.PublicKeyHex})
		}
		hives = append(hives, h)
	}
	return identity.NewRunTokens(hives, nil)
}

// TLS names the certificate files; omit it when an ingress terminates TLS.
type TLS struct {
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// Encryption names the master key files for encryption at rest
// (spec/encryption.md). Without it profiles are stored as plain text.
type Encryption struct {
	KeyFile            string   `yaml:"key_file"`
	AdditionalKeyFiles []string `yaml:"additional_key_files"`
}

// Keys reads the master keys, or returns nil without encryption.
func (c Config) Keys() (*seal.Keyring, error) {
	if c.Encryption == nil {
		return nil, nil
	}
	read := func(path, name string) (seal.MasterKey, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return seal.MasterKey{}, fmt.Errorf("%s: %w", name, err)
		}
		k, err := seal.ParseMasterKey(b)
		if err != nil {
			return seal.MasterKey{}, fmt.Errorf("%s: %s: %w", name, path, err)
		}
		return k, nil
	}
	primary, err := read(c.Encryption.KeyFile, "encryption.key_file")
	if err != nil {
		return nil, err
	}
	var more []seal.MasterKey
	for _, path := range c.Encryption.AdditionalKeyFiles {
		k, err := read(path, "encryption.additional_key_files")
		if err != nil {
			return nil, err
		}
		more = append(more, k)
	}
	r, err := seal.NewKeyring(primary, more...)
	if err != nil {
		return nil, fmt.Errorf("encryption: %w", err)
	}
	return r, nil
}

// Database names where the connection URL is: exactly one of the two.
type Database struct {
	URLEnv  string `yaml:"url_env"`
	URLFile string `yaml:"url_file"`
}

// OIDC is the login provider.
type OIDC struct {
	Issuer           string   `yaml:"issuer"`
	ClientID         string   `yaml:"client_id"`
	ClientSecretFile string   `yaml:"client_secret_file"`
	GroupsClaim      string   `yaml:"groups_claim"`
	AllowedGroups    []string `yaml:"allowed_groups"`
	// ExtraScopes are requested besides openid and profile.
	ExtraScopes []string `yaml:"extra_scopes"`
}

// Roles maps groups to the org admin role and to teams.
type Roles struct {
	OrgAdmin []string              `yaml:"org_admin"`
	Teams    map[string]TeamGroups `yaml:"teams"`
}

// TeamGroups are the groups of one team.
type TeamGroups struct {
	Members []string `yaml:"members"`
	Admins  []string `yaml:"admins"`
}

// TrustedIssuer is a hiveD whose run tokens are accepted (ADR-0015).
type TrustedIssuer struct {
	Hive string      `yaml:"hive"`
	Keys []PublicKey `yaml:"keys"`
	// SPIFFEID is the Keeper's SPIFFE ID; its run tokens are then
	// accepted only over the mTLS listener from that ID (ADR-0021).
	SPIFFEID string `yaml:"spiffe_id"`
}

// PublicKey is one Ed25519 verification key.
type PublicKey struct {
	KID          string `yaml:"kid"`
	PublicKeyHex string `yaml:"public_key_hex"`
}

// Load reads and validates the file at path.
func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	c, err := Parse(b)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse decodes and validates a configuration, filling defaults.
func Parse(b []byte) (Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	if c.Mode == "" {
		c.Mode = ModeLocal
	}
	switch c.Mode {
	case ModeLocal:
		if c.Encryption != nil {
			return Config{}, errors.New("encryption is for shared mode; in local mode use disk encryption")
		}
		if c.SPIFFE != nil {
			return Config{}, errors.New("spiffe is for shared mode")
		}
		if c.PDP != nil {
			return Config{}, errors.New("pdp is for shared mode")
		}
		if c.Listen == "" {
			c.Listen = "127.0.0.1:7474"
		}
		if !Loopback(c.Listen) {
			return Config{}, fmt.Errorf("listen %q: local mode listens only on a loopback address", c.Listen)
		}
		return c, nil
	case ModeShared:
	default:
		return Config{}, fmt.Errorf("mode %q: use local or shared", c.Mode)
	}
	if c.Listen == "" {
		c.Listen = ":7474"
	}
	if c.OIDC.GroupsClaim == "" {
		c.OIDC.GroupsClaim = "groups"
	}
	if c.PDP != nil && c.PDP.Timeout == 0 {
		c.PDP.Timeout = authz.DefaultTimeout
	}
	if err := c.validateShared(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c Config) validateShared() error {
	var errs []error
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen %q: %v", c.Listen, err))
	}
	if err := checkPublicURL(c.PublicURL); err != nil {
		errs = append(errs, err)
	}
	if c.TLS != nil && (c.TLS.CertFile == "" || c.TLS.KeyFile == "") {
		errs = append(errs, errors.New("tls: cert_file and key_file are both required"))
	}
	if (c.Database.URLEnv == "") == (c.Database.URLFile == "") {
		errs = append(errs, errors.New("database: set exactly one of url_env and url_file"))
	}
	if c.OIDC.Issuer == "" || c.OIDC.ClientID == "" || c.OIDC.ClientSecretFile == "" {
		errs = append(errs, errors.New("oidc: issuer, client_id and client_secret_file are required"))
	} else if u, err := url.Parse(c.OIDC.Issuer); err != nil || u.Scheme != "https" && !(u.Scheme == "http" && Loopback(u.Host)) {
		errs = append(errs, fmt.Errorf("oidc.issuer %q: must be an https URL", c.OIDC.Issuer))
	}
	if c.Encryption != nil && c.Encryption.KeyFile == "" {
		errs = append(errs, errors.New("encryption: key_file is required"))
	}
	if p := c.PDP; p != nil {
		if u, err := url.Parse(p.URL); err != nil || u.Host == "" || u.RawQuery != "" || u.User != nil ||
			u.Scheme != "https" && !(u.Scheme == "http" && Loopback(u.Host)) {
			errs = append(errs, fmt.Errorf("pdp.url %q: must be an https URL (http only for localhost) with no query", p.URL))
		}
		if p.Timeout < 0 || p.Timeout > MaxPDPTimeout {
			errs = append(errs, fmt.Errorf("pdp.timeout %s: must be more than 0 and at most %s", p.Timeout, MaxPDPTimeout))
		}
		if p.CacheTTL < 0 || p.CacheTTL > MaxPDPCacheTTL {
			errs = append(errs, fmt.Errorf("pdp.cache_ttl %s: must be between 0 (no cache) and %s", p.CacheTTL, MaxPDPCacheTTL))
		}
	}
	if err := c.RoleConfig().Validate(); err != nil {
		errs = append(errs, fmt.Errorf("roles: %w", err))
	}
	if err := auth.CheckScopes(c.OIDC.ExtraScopes); err != nil {
		errs = append(errs, fmt.Errorf("oidc.extra_scopes: %w", err))
	}
	errs = append(errs, c.validateSPIFFE()...)
	hives := map[string]bool{}
	for i, ti := range c.TrustedIssuers {
		if !profile.ValidID(ti.Hive) || hives[ti.Hive] {
			errs = append(errs, fmt.Errorf("trusted_issuers[%d].hive %q: missing, invalid or repeated", i, ti.Hive))
		}
		hives[ti.Hive] = true
		if len(ti.Keys) == 0 {
			errs = append(errs, fmt.Errorf("trusted_issuers[%d]: at least one key is required", i))
		}
		kids := map[string]bool{}
		for j, k := range ti.Keys {
			if k.KID == "" || kids[k.KID] {
				errs = append(errs, fmt.Errorf("trusted_issuers[%d].keys[%d].kid %q: missing or repeated", i, j, k.KID))
			}
			kids[k.KID] = true
			if b, err := hex.DecodeString(k.PublicKeyHex); err != nil || len(b) != 32 {
				errs = append(errs, fmt.Errorf("trusted_issuers[%d].keys[%d].public_key_hex: must be 64 hex characters (an Ed25519 public key)", i, j))
			}
		}
	}
	return errors.Join(errs...)
}

// validateSPIFFE checks the spiffe block and the Keepers' SPIFFE IDs.
func (c Config) validateSPIFFE() []error {
	var errs []error
	var td spiffeid.TrustDomain
	if c.SPIFFE != nil {
		var err error
		if td, err = spiffeid.TrustDomainFromString(c.SPIFFE.TrustDomain); err != nil || c.SPIFFE.TrustDomain == "" {
			errs = append(errs, fmt.Errorf("spiffe.trust_domain %q: must be a trust domain name such as example.org", c.SPIFFE.TrustDomain))
		}
		if _, _, err := net.SplitHostPort(c.SPIFFE.Listen); err != nil {
			errs = append(errs, fmt.Errorf("spiffe.listen %q: required, host:port", c.SPIFFE.Listen))
		} else if c.SPIFFE.Listen == c.Listen {
			errs = append(errs, errors.New("spiffe.listen: must differ from listen"))
		}
	}
	seen := map[string]bool{}
	for i, ti := range c.TrustedIssuers {
		if ti.SPIFFEID == "" {
			continue
		}
		if c.SPIFFE == nil {
			errs = append(errs, fmt.Errorf("trusted_issuers[%d].spiffe_id: needs a spiffe block", i))
			continue
		}
		id, err := spiffeid.FromString(ti.SPIFFEID)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("trusted_issuers[%d].spiffe_id %q: not a SPIFFE ID", i, ti.SPIFFEID))
		case !td.IsZero() && !id.MemberOf(td):
			errs = append(errs, fmt.Errorf("trusted_issuers[%d].spiffe_id %q: not in the trust domain %s", i, ti.SPIFFEID, td))
		case seen[id.String()]:
			errs = append(errs, fmt.Errorf("trusted_issuers[%d].spiffe_id %q: used twice", i, ti.SPIFFEID))
		}
		seen[ti.SPIFFEID] = true
	}
	if c.SPIFFE != nil && len(seen) == 0 {
		errs = append(errs, errors.New("spiffe: no trusted_issuers entry has a spiffe_id, so the mTLS listener would accept nobody"))
	}
	return errs
}

// checkPublicURL requires scheme://host[:port] with no path; http only
// for a loopback host, since the session cookie is Secure.
func checkPublicURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return fmt.Errorf("public_url %q: must be https://host[:port] with no path", s)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && Loopback(u.Host)) {
		return fmt.Errorf("public_url %q: must use https (http only for localhost)", s)
	}
	return nil
}

// PublicBase is public_url without a trailing slash.
func (c Config) PublicBase() string { return strings.TrimSuffix(c.PublicURL, "/") }

// RoleConfig is the role mapping in identity's form.
func (c Config) RoleConfig() identity.RoleConfig {
	rc := identity.RoleConfig{AllowedGroups: c.OIDC.AllowedGroups, OrgAdmin: c.Roles.OrgAdmin}
	if len(c.Roles.Teams) > 0 {
		rc.Teams = map[string]identity.TeamGroups{}
		for id, g := range c.Roles.Teams {
			rc.Teams[id] = identity.TeamGroups{Members: g.Members, Admins: g.Admins}
		}
	}
	return rc
}

// DatabaseURL reads the connection URL from the named variable or file.
func (c Config) DatabaseURL() (string, error) {
	if c.Database.URLEnv != "" {
		v := strings.TrimSpace(os.Getenv(c.Database.URLEnv))
		if v == "" {
			return "", fmt.Errorf("database: environment variable %s is empty", c.Database.URLEnv)
		}
		return v, nil
	}
	return readSecret(c.Database.URLFile, "database.url_file")
}

// ClientSecret reads the OIDC client secret file.
func (c Config) ClientSecret() (string, error) {
	return readSecret(c.OIDC.ClientSecretFile, "oidc.client_secret_file")
}

func readSecret(path, name string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", fmt.Errorf("%s: %s is empty", name, path)
	}
	return s, nil
}

// Loopback reports whether hostport (or a bare host) names a loopback
// address or localhost.
func Loopback(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
