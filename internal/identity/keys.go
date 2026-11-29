package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// Prefixes of the two secret kinds (spec/access.md).
const (
	ClientKeyPrefix  = "stwd_"
	AdminTokenPrefix = "stwa_"
)

// secretLen is the length of a key or token: prefix + base32 of 32 bytes.
const secretLen = 5 + 52

var b32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// ErrMalformedKey is returned for text that is not a client key.
var ErrMalformedKey = errors.New("malformed client key")

func mint(prefix string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("identity: random: %w", err)
	}
	return prefix + b32.EncodeToString(b[:]), nil
}

// MintKey returns a new client key.
func MintKey() (string, error) { return mint(ClientKeyPrefix) }

// MintAdminToken returns a new admin token (ADR-0008).
func MintAdminToken() (string, error) { return mint(AdminTokenPrefix) }

// wellFormed reports whether s is prefix followed by 52 base32 characters
// that decode to 32 bytes.
func wellFormed(s, prefix string) bool {
	body, ok := strings.CutPrefix(s, prefix)
	if !ok || len(s) != secretLen {
		return false
	}
	b, err := b32.DecodeString(body)
	return err == nil && len(b) == 32
}

// ParseKey trims surrounding whitespace and checks that s is a client key.
func ParseKey(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !wellFormed(s, ClientKeyPrefix) {
		return "", ErrMalformedKey
	}
	return s, nil
}

// ValidAdminToken reports whether s is a well-formed admin token.
func ValidAdminToken(s string) bool { return wellFormed(s, AdminTokenPrefix) }

// Hash returns lower_hex(SHA-256(secret)), the form stored in the database.
func Hash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// Fingerprint returns the first 16 characters of a key hash.
func Fingerprint(keyHash string) string {
	if len(keyHash) < 16 {
		return keyHash
	}
	return keyHash[:16]
}

// FormatFingerprint groups a fingerprint in fours for display.
func FormatFingerprint(fp string) string {
	var parts []string
	for len(fp) > 4 {
		parts, fp = append(parts, fp[:4]), fp[4:]
	}
	return strings.Join(append(parts, fp), "-")
}

// ConfigDir is the per-user configuration directory StewarD uses:
// $XDG_CONFIG_HOME, macOS ~/Library/Application Support, else ~/.config.
func ConfigDir() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "steward"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "steward"), nil
	}
	return filepath.Join(home, ".config", "steward"), nil
}

// DefaultKeyPath is the key file for agentID when --key-file is not given.
func DefaultKeyPath(agentID string) (string, error) {
	if !profile.ValidID(agentID) {
		return "", fmt.Errorf("identity: agent id %q is malformed", agentID)
	}
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "keys", agentID+".key"), nil
}

// LoadOrCreateSecret reads the secret in path, or creates the file with a
// new secret from mintFn if it does not exist. The file is written to a
// temporary name and linked into place, so a concurrent creator never
// sees a partial file and exactly one secret wins. An existing file must
// not be readable or writable by group or others, and must hold a
// well-formed secret with the given prefix; it is never replaced.
func LoadOrCreateSecret(path, prefix string, mintFn func() (string, error)) (secret string, created bool, err error) {
	if s, err := readSecret(path, prefix); err == nil {
		return s, false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", false, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false, fmt.Errorf("identity: create %s: %w", dir, err)
	}
	s, err := mintFn()
	if err != nil {
		return "", false, err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", false, fmt.Errorf("identity: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", false, fmt.Errorf("identity: %w", err)
	}
	if _, err := tmp.WriteString(s + "\n"); err != nil {
		tmp.Close()
		return "", false, fmt.Errorf("identity: write %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		return "", false, fmt.Errorf("identity: %w", err)
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, fs.ErrExist) { // another process won; use its secret
			s, err := readSecret(path, prefix)
			return s, false, err
		}
		return "", false, fmt.Errorf("identity: create %s: %w", path, err)
	}
	return s, true, nil
}

func readSecret(path, prefix string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("identity: %s is not a regular file", path)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("identity: %s has mode %o; it must be private to you (chmod 600)", path, perm)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if !wellFormed(s, prefix) {
		return "", fmt.Errorf("identity: %s does not contain a valid %s secret; it was left unchanged", path, prefix)
	}
	return s, nil
}

// LoadOrCreateKeyFile is LoadOrCreateSecret for a client key.
func LoadOrCreateKeyFile(path string) (key string, created bool, err error) {
	return LoadOrCreateSecret(path, ClientKeyPrefix, MintKey)
}

// KeyCheck is the outcome of checking a presented client key.
type KeyCheck string

const (
	KeyNone       KeyCheck = "none"        // no key presented
	KeyUnknown    KeyCheck = "unknown"     // malformed, or not registered
	KeyWrongAgent KeyCheck = "wrong_agent" // registered to another agent
	KeyRevoked    KeyCheck = "revoked"
	KeyPending    KeyCheck = "pending"
	KeyApproved   KeyCheck = "approved"
)

// CheckKey looks up key for ownerID. If agentID is not empty the key must
// belong to that agent; if it is empty (HTTP) the key decides the agent.
// The returned key is set whenever the key is registered, including when
// it belongs to another agent.
func CheckKey(ctx context.Context, r store.AccessReader, ownerID, key, agentID string) (KeyCheck, *store.ClientKey, error) {
	if key == "" {
		return KeyNone, nil, nil
	}
	key, err := ParseKey(key)
	if err != nil {
		return KeyUnknown, nil, nil
	}
	k, err := r.GetKeyByHash(ctx, ownerID, Hash(key))
	if errors.Is(err, store.ErrNotFound) {
		return KeyUnknown, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	switch {
	case agentID != "" && k.AgentID != agentID:
		return KeyWrongAgent, &k, nil
	case k.Status == store.KeyRevoked:
		return KeyRevoked, &k, nil
	case k.Status == store.KeyPending:
		return KeyPending, &k, nil
	case k.Status == store.KeyApproved:
		return KeyApproved, &k, nil
	}
	return "", nil, fmt.Errorf("identity: key %s has unknown status %q", k.ID, k.Status)
}

// RegisterStdioKey registers key for agentID as pending if it is not yet
// known (first connect, ADR-0006), and returns the stored key. A key that
// is already registered is returned unchanged, whatever its agent or
// status; CheckKey then decides.
func RegisterStdioKey(ctx context.Context, st store.Store, ownerID, agentID, key, client string) (store.ClientKey, bool, error) {
	key, err := ParseKey(key)
	if err != nil {
		return store.ClientKey{}, false, err
	}
	h := Hash(key)
	var (
		out     store.ClientKey
		created bool
	)
	err = st.InTx(ctx, func(tx store.Tx) error {
		k, err := tx.GetKeyByHash(ctx, ownerID, h)
		if err == nil {
			out = k
			return nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		out, err = tx.CreateKey(ctx, ownerID, store.ClientKey{AgentID: agentID, KeyHash: h, Fingerprint: Fingerprint(h),
			Status: store.KeyPending, Origin: store.KeyOriginStdio, Client: client})
		created = err == nil
		return err
	})
	return out, created, err
}

// IssueKey creates an approved key for agentID (an HTTP client the user set
// up) and returns the secret, which is not retrievable again.
func IssueKey(ctx context.Context, w store.AccessWriter, ownerID, agentID, client string) (string, store.ClientKey, error) {
	key, err := MintKey()
	if err != nil {
		return "", store.ClientKey{}, err
	}
	h := Hash(key)
	k, err := w.CreateKey(ctx, ownerID, store.ClientKey{AgentID: agentID, KeyHash: h, Fingerprint: Fingerprint(h),
		Status: store.KeyApproved, Origin: store.KeyOriginIssued, Client: client})
	if err != nil {
		return "", store.ClientKey{}, err
	}
	return key, k, nil
}
