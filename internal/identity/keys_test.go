package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

func TestMintAndParse(t *testing.T) {
	k, err := MintKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(k, "stwd_") || len(k) != 57 || strings.ToLower(k) != k {
		t.Fatalf("key %q", k)
	}
	if got, err := ParseKey("  " + k + "\n"); err != nil || got != k {
		t.Errorf("ParseKey trims: %q %v", got, err)
	}
	k2, _ := MintKey()
	if k == k2 {
		t.Error("two keys are equal")
	}
	tok, _ := MintAdminToken()
	if !ValidAdminToken(tok) || ValidAdminToken(k) {
		t.Error("admin token / key prefixes are not distinguished")
	}
	for _, bad := range []string{"", "stwd_", k[:56], k + "a", "stwa_" + k[5:], strings.ToUpper(k), k[:20] + "1" + k[21:]} {
		if _, err := ParseKey(bad); !errors.Is(err, ErrMalformedKey) {
			t.Errorf("ParseKey(%q) = %v", bad, err)
		}
	}
}

func TestHashAndFingerprint(t *testing.T) {
	sum := sha256.Sum256([]byte("stwd_x"))
	want := hex.EncodeToString(sum[:])
	if Hash("stwd_x") != want {
		t.Fatalf("Hash = %s", Hash("stwd_x"))
	}
	if Fingerprint(want) != want[:16] {
		t.Errorf("Fingerprint = %s", Fingerprint(want))
	}
	if got := FormatFingerprint("a1b2c3d4e5f60718"); got != "a1b2-c3d4-e5f6-0718" {
		t.Errorf("FormatFingerprint = %s", got)
	}
}

func TestDefaultKeyPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/cfg")
	if p, err := DefaultKeyPath("claude-code"); err != nil || p != "/tmp/cfg/steward/keys/claude-code.key" {
		t.Errorf("DefaultKeyPath = %q %v", p, err)
	}
	for _, bad := range []string{"../etc", "a/b", ""} {
		if _, err := DefaultKeyPath(bad); err == nil {
			t.Errorf("DefaultKeyPath(%q) accepted", bad)
		}
	}
}

func TestKeyFileCreatedPrivateAndReused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "claude-code.key")
	k, created, err := LoadOrCreateKeyFile(path)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %o", p, fi.Mode().Perm(), want)
		}
	}
	again, created, err := LoadOrCreateKeyFile(path)
	if err != nil || created || again != k {
		t.Errorf("reuse: %q %v %v", again, created, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".tmp-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestKeyFileRefusesUnsafeOrBadFiles(t *testing.T) {
	dir := t.TempDir()
	good, _ := MintKey()
	tests := map[string]struct {
		content string
		mode    os.FileMode
		want    string
	}{
		"group readable": {good, 0o640, "chmod 600"},
		"garbage":        {"not a key", 0o600, "left unchanged"},
		"admin token":    {"stwa_" + good[5:], 0o600, "left unchanged"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
			if err := os.WriteFile(p, []byte(tt.content), tt.mode); err != nil {
				t.Fatal(err)
			}
			os.Chmod(p, tt.mode)
			if _, _, err := LoadOrCreateKeyFile(p); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			if b, _ := os.ReadFile(p); string(b) != tt.content {
				t.Error("file was changed")
			}
		})
	}
	if _, _, err := LoadOrCreateKeyFile(dir); err == nil {
		t.Error("a directory was accepted as key file")
	}
}

func TestKeyFileConcurrentCreatorsAgree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.key")
	const n = 16
	keys := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k, _, err := LoadOrCreateKeyFile(path)
			if err != nil {
				t.Error(err)
			}
			keys[i] = k
		}()
	}
	wg.Wait()
	for _, k := range keys {
		if k != keys[0] {
			t.Fatalf("creators disagree: %v", keys)
		}
	}
}

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestCheckKey(t *testing.T) {
	s := openStore(t)
	pendingKey, _ := MintKey()
	pk, created, err := RegisterStdioKey(ctx, s, "local", "claude-code", pendingKey, "claude-code")
	if err != nil || !created || pk.Status != store.KeyPending || pk.Origin != store.KeyOriginStdio || pk.Fingerprint != Fingerprint(Hash(pendingKey)) {
		t.Fatalf("register: %+v %v %v", pk, created, err)
	}
	if again, created, err := RegisterStdioKey(ctx, s, "local", "other-name", pendingKey, ""); err != nil || created || again.ID != pk.ID || again.AgentID != "claude-code" {
		t.Errorf("re-register: %+v %v %v", again, created, err)
	}
	issued, ik, err := IssueKey(ctx, s, "local", "http-agent", "")
	if err != nil || ik.Status != store.KeyApproved || ik.Origin != store.KeyOriginIssued {
		t.Fatalf("issue: %+v %v", ik, err)
	}
	revokedKey, _ := MintKey()
	rk, _, _ := RegisterStdioKey(ctx, s, "local", "codex", revokedKey, "")
	if _, err := s.RevokeKey(ctx, "local", rk.ID); err != nil {
		t.Fatal(err)
	}
	unknown, _ := MintKey()

	tests := []struct {
		name, key, agent string
		want             KeyCheck
		wantKey          bool
	}{
		{"no key", "", "claude-code", KeyNone, false},
		{"malformed", "stwd_nope", "claude-code", KeyUnknown, false},
		{"unknown", unknown, "claude-code", KeyUnknown, false},
		{"pending", pendingKey, "claude-code", KeyPending, true},
		{"pending, agent from key", pendingKey, "", KeyPending, true},
		{"wrong agent", pendingKey, "codex", KeyWrongAgent, true},
		{"issued approved", issued, "", KeyApproved, true},
		{"issued, matching agent", issued, "http-agent", KeyApproved, true},
		{"revoked", revokedKey, "codex", KeyRevoked, true},
		{"other owner", issued, "", KeyUnknown, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			owner := "local"
			if tt.name == "other owner" {
				owner = "someone-else"
			}
			got, k, err := CheckKey(ctx, s, owner, tt.key, tt.agent)
			if err != nil || got != tt.want || (k != nil) != tt.wantKey {
				t.Errorf("CheckKey = %s %+v %v, want %s key=%v", got, k, err, tt.want, tt.wantKey)
			}
		})
	}
	if _, _, err := RegisterStdioKey(ctx, s, "local", "claude-code", "bad", ""); !errors.Is(err, ErrMalformedKey) {
		t.Errorf("register malformed: %v", err)
	}
}
