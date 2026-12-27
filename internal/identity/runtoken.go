package identity

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"aidanwoods.dev/go-paseto"

	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// hiveD run tokens (ADR-0015, spec/access.md): PASETO v4.public tokens
// that a hiveD Keeper signs for each Run. StewarD verifies them against
// configured keys and fetches nothing.

const (
	// RunTokenPrefix starts every run token.
	RunTokenPrefix = "v4.public."
	// RunTokenIssuer is the iss claim of hiveD Keeper tokens.
	RunTokenIssuer = "hived-keeper"
	// RunTokenAudience is the aud claim of a Keeper token meant for
	// StewarD. The Keeper mints one token per service, so a token for
	// another service (hived, vibed, mindd, a Tool) is refused here.
	RunTokenAudience = "steward"
	// RunTokenSkew is how far the Keeper's clock may differ.
	RunTokenSkew = 60 * time.Second

	maxRunTokenBytes = 8 << 10
)

// IsRunToken reports whether a bearer value is meant as a run token.
func IsRunToken(credential string) bool { return strings.HasPrefix(credential, RunTokenPrefix) }

// TrustedHive is a hive whose Keeper keys StewarD accepts.
type TrustedHive struct {
	Hive string
	Keys []TrustedKey
	// SPIFFEID, when set, is the Keeper's SPIFFE ID: the hive's tokens
	// are then accepted only over mTLS from that ID (ADR-0021).
	SPIFFEID string
}

// TrustedKey is one Keeper verification key.
type TrustedKey struct {
	KID          string
	PublicKeyHex string // Ed25519, 64 hex characters
}

// RunTokens verifies run tokens of the trusted hives.
type RunTokens struct {
	// keys maps a kid to its hive and key; a kid names one key only.
	keys  map[string]hiveKey
	hives map[string]bool
	// spiffe maps a hive to its Keeper's SPIFFE ID, for hives that have one.
	spiffe map[string]string
	now    func() time.Time
}

type hiveKey struct {
	hive string
	key  paseto.V4AsymmetricPublicKey
}

// NewRunTokens trusts the given hives; now defaults to time.Now.
func NewRunTokens(hives []TrustedHive, now func() time.Time) (*RunTokens, error) {
	if now == nil {
		now = time.Now
	}
	v := &RunTokens{keys: map[string]hiveKey{}, hives: map[string]bool{}, spiffe: map[string]string{}, now: now}
	for _, h := range hives {
		if !profile.ValidID(h.Hive) || v.hives[h.Hive] || len(h.Keys) == 0 {
			return nil, fmt.Errorf("identity: trusted hive %q: invalid, repeated or without keys", h.Hive)
		}
		v.hives[h.Hive] = true
		if h.SPIFFEID != "" {
			v.spiffe[h.Hive] = h.SPIFFEID
		}
		for _, k := range h.Keys {
			if _, dup := v.keys[k.KID]; dup || k.KID == "" {
				return nil, fmt.Errorf("identity: hive %s: kid %q missing or used twice", h.Hive, k.KID)
			}
			pk, err := paseto.NewV4AsymmetricPublicKeyFromHex(k.PublicKeyHex)
			if err != nil {
				// The cause is dropped: it could echo key material.
				return nil, fmt.Errorf("identity: hive %s kid %s: invalid public key", h.Hive, k.KID)
			}
			v.keys[k.KID] = hiveKey{hive: h.Hive, key: pk}
		}
	}
	return v, nil
}

// Hives lists the trusted hives, sorted; empty, not nil, without any.
func (v *RunTokens) Hives() []string {
	out := []string{}
	if v != nil {
		for h := range v.hives {
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}

// SPIFFEID is the Keeper SPIFFE ID configured for hive, or "".
func (v *RunTokens) SPIFFEID(hive string) string {
	if v == nil {
		return ""
	}
	return v.spiffe[hive]
}

// SPIFFEIDs lists the configured Keeper SPIFFE IDs, sorted: the peers the
// mTLS listener accepts.
func (v *RunTokens) SPIFFEIDs() []string {
	out := []string{}
	if v != nil {
		for _, id := range v.spiffe {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Trusts reports whether hive is configured.
func (v *RunTokens) Trusts(hive string) bool { return v != nil && v.hives[hive] }

// RunClaims is what a verified run token says.
type RunClaims struct {
	store.HivedAgent
	AgentVersion string
	Run          string
	// OnBehalfOf and OnBehalfOfIss are the OIDC subject and issuer of
	// the person the Run acts for. hiveD sets both or neither; both
	// empty means the Run acts for nobody in particular (ADR-0015).
	OnBehalfOf, OnBehalfOfIss string
}

// Client is how the access event names the caller.
func (c RunClaims) Client() string {
	if c.AgentVersion == "" {
		return "hived:" + c.Agent
	}
	return "hived:" + c.Agent + "@" + c.AgentVersion
}

type runClaims struct {
	Use           string          `json:"use"`
	Hive          string          `json:"hive"`
	Colony        string          `json:"colony"`
	Agent         string          `json:"agent"`
	AgentVersion  string          `json:"agentVersion"`
	Run           string          `json:"run"`
	OnBehalfOf    string          `json:"onBehalfOf"`
	OnBehalfOfIss string          `json:"onBehalfOfIss"`
	Aud           json.RawMessage `json:"aud"`
}

var errRunToken = errors.New("identity: not a valid run token")

// Verify checks a run token (spec/access.md, hiveD run tokens). Errors
// never contain the token.
func (v *RunTokens) Verify(token string) (RunClaims, error) {
	if v == nil || !IsRunToken(token) || len(token) > maxRunTokenBytes {
		return RunClaims{}, errRunToken
	}
	parser := paseto.NewParserWithoutExpiryCheck()
	// The footer only picks a key; the signature covers it.
	raw, err := parser.UnsafeParseFooter(paseto.V4Public, token)
	if err != nil {
		return RunClaims{}, errRunToken
	}
	var footer struct {
		KID string `json:"kid"`
	}
	if err := json.Unmarshal(raw, &footer); err != nil {
		return RunClaims{}, errRunToken
	}
	hk, ok := v.keys[footer.KID]
	if !ok {
		return RunClaims{}, fmt.Errorf("%w: unknown kid", errRunToken)
	}
	tok, err := parser.ParseV4Public(hk.key, token, nil)
	if err != nil {
		return RunClaims{}, fmt.Errorf("%w: signature", errRunToken)
	}
	now := v.now()
	iss, err := tok.GetIssuer()
	if err != nil || iss != RunTokenIssuer {
		return RunClaims{}, fmt.Errorf("%w: issuer", errRunToken)
	}
	exp, err := tok.GetExpiration()
	if err != nil || !now.Add(-RunTokenSkew).Before(exp) {
		return RunClaims{}, fmt.Errorf("%w: expired", errRunToken)
	}
	nbf, err := tok.GetNotBefore()
	if err != nil || nbf.After(now.Add(RunTokenSkew)) {
		return RunClaims{}, fmt.Errorf("%w: not yet valid", errRunToken)
	}
	var c runClaims
	if err := json.Unmarshal(tok.ClaimsJSON(), &c); err != nil {
		return RunClaims{}, errRunToken
	}
	if c.Use != "run" || c.Hive != hk.hive || !profile.ValidID(c.Colony) || !profile.ValidID(c.Agent) || c.Run == "" {
		return RunClaims{}, fmt.Errorf("%w: claims", errRunToken)
	}
	// aud must be the one string "steward": a missing aud, a list or any
	// other value is a token for some other service.
	var aud string
	if len(c.Aud) == 0 || json.Unmarshal(c.Aud, &aud) != nil || aud != RunTokenAudience {
		return RunClaims{}, fmt.Errorf("%w: audience", errRunToken)
	}
	if (c.OnBehalfOf == "") != (c.OnBehalfOfIss == "") {
		return RunClaims{}, fmt.Errorf("%w: onBehalfOf without onBehalfOfIss, or the reverse", errRunToken)
	}
	return RunClaims{HivedAgent: store.HivedAgent{Hive: c.Hive, Colony: c.Colony, Agent: c.Agent},
		AgentVersion: c.AgentVersion, Run: c.Run, OnBehalfOf: c.OnBehalfOf, OnBehalfOfIss: c.OnBehalfOfIss}, nil
}

// NewBindingHash is the key hash of a new binding: random, so no
// presentable secret hashes to it; bindings are found by FindBinding.
func NewBindingHash() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
