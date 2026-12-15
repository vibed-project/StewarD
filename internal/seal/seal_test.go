package seal

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func master(t *testing.T, fill byte) MasterKey {
	t.Helper()
	m, err := ParseMasterKey([]byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)) + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func ring(t *testing.T, primary byte, additional ...byte) *Keyring {
	t.Helper()
	var more []MasterKey
	for _, b := range additional {
		more = append(more, master(t, b))
	}
	r, err := NewKeyring(master(t, primary), more...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestParseMasterKey(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	for _, s := range []string{good, good + "\n", good + "\r\n"} {
		if m, err := ParseMasterKey([]byte(s)); err != nil || m.ID() != master(t, 7).ID() || len(m.ID()) != 16 {
			t.Errorf("%q: %v", s, err)
		}
	}
	for name, s := range map[string]string{
		"empty":      "",
		"16 bytes":   base64.StdEncoding.EncodeToString(make([]byte, 16)),
		"33 bytes":   base64.StdEncoding.EncodeToString(make([]byte, 33)),
		"no padding": strings.TrimRight(good, "="),
		"hex":        strings.Repeat("ab", 32),
		"two lines":  good[:20] + "\n" + good[20:],
		"spaces":     " " + good,
		"raw bytes":  string(bytes.Repeat([]byte{7}, 32)),
	} {
		if _, err := ParseMasterKey([]byte(s)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if s != "" && strings.Contains(err.Error(), strings.TrimSpace(s)) {
			t.Errorf("%s: the error quotes the key", name)
		}
	}
}

func TestKeyringRefusesTheSameKeyTwice(t *testing.T) {
	if _, err := NewKeyring(master(t, 1), master(t, 2), master(t, 1)); err == nil {
		t.Error("accepted")
	}
	if _, err := NewKeyring(MasterKey{}); err == nil {
		t.Error("accepted an empty key")
	}
}

func TestSealOpensOnlyInItsPlace(t *testing.T) {
	r := ring(t, 1)
	ada, _ := r.NewDataKey("user:ada", "K1")
	other, _ := r.NewDataKey("user:ada", "K1")
	p := Place{"entry", "E1", "value"}
	s := ada.Seal(p, "secret")
	if got, err := ada.Open(p, s); err != nil || got != "secret" {
		t.Fatalf("open = %q, %v", got, err)
	}
	if s == ada.Seal(p, "secret") {
		t.Error("sealing twice gives the same text: the nonce repeats")
	}
	if e := ada.Seal(p, ""); e == "" {
		t.Error("an empty text is stored as empty")
	}
	raw, _ := base64.StdEncoding.DecodeString(s)
	raw[len(raw)-1] ^= 1
	for name, f := range map[string]func() (string, error){
		"other id":      func() (string, error) { return ada.Open(Place{"entry", "E2", "value"}, s) },
		"other column":  func() (string, error) { return ada.Open(Place{"entry", "E1", "schema"}, s) },
		"other kind":    func() (string, error) { return ada.Open(Place{"proposal", "E1", "value"}, s) },
		"other key":     func() (string, error) { return other.Open(p, s) },
		"changed":       func() (string, error) { return ada.Open(p, base64.StdEncoding.EncodeToString(raw)) },
		"cut":           func() (string, error) { return ada.Open(p, s[:8]) },
		"plain":         func() (string, error) { return ada.Open(p, `{"text":"secret"}`) },
		"empty":         func() (string, error) { return ada.Open(p, "") },
		"another owner": func() (string, error) { return (&DataKey{"K1", "user:bo", ada.aead}).Open(p, s) },
	} {
		got, err := f()
		if !errors.Is(err, ErrOpen) || got != "" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error quotes content: %v", name, err)
		}
	}
}

func TestUnwrap(t *testing.T) {
	_, w := ring(t, 1).NewDataKey("user:ada", "K1")
	if w.MasterID != master(t, 1).ID() {
		t.Errorf("wrapped by %s", w.MasterID)
	}
	if _, err := ring(t, 2, 1).Unwrap(w); err != nil {
		t.Errorf("with the key as an additional one: %v", err)
	}
	if _, err := ring(t, 2).Unwrap(w); !errors.Is(err, ErrUnknownMaster) || !strings.Contains(err.Error(), w.MasterID) {
		t.Errorf("without the key: %v", err)
	}
	moved := w
	moved.OwnerID = "user:bo"
	renamed := w
	renamed.MasterID = master(t, 2).ID()
	for name, x := range map[string]Wrapped{"another owner": moved, "another master id": renamed} {
		if _, err := ring(t, 1, 2).Unwrap(x); !errors.Is(err, ErrOpen) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Rewrapping changes the master key and nothing the data key sealed.
func TestRewrap(t *testing.T) {
	d, w := ring(t, 1).NewDataKey("user:ada", "K1")
	p := Place{"entry", "E1", "value"}
	s := d.Seal(p, "secret")
	w2, err := ring(t, 2, 1).Rewrap(w)
	if err != nil || w2.ID != w.ID || w2.MasterID != master(t, 2).ID() {
		t.Fatalf("rewrap = %+v, %v", w2, err)
	}
	d2, err := ring(t, 2).Unwrap(w2)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := d2.Open(p, s); err != nil || got != "secret" {
		t.Errorf("open = %q, %v", got, err)
	}
	if _, err := ring(t, 2).Rewrap(w); !errors.Is(err, ErrUnknownMaster) {
		t.Errorf("rewrap without the old key: %v", err)
	}
}

// The stored form is the one in spec/encryption.md, opened here with the
// standard library alone.
func TestFormatMatchesSpecIndependently(t *testing.T) {
	d, w := ring(t, 1).NewDataKey("user:ada", "K1")
	open := func(key []byte, text, aad string) []byte {
		t.Helper()
		raw, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		block, _ := aes.NewCipher(key)
		gcm, _ := cipher.NewGCM(block)
		plain, err := gcm.Open(nil, raw[:12], raw[12:], []byte(aad))
		if err != nil {
			t.Fatal(err)
		}
		return plain
	}
	dek := open(bytes.Repeat([]byte{1}, 32), w.Key, "steward-wrap/1\nuser:ada\nK1\n"+w.MasterID)
	got := open(dek, d.Seal(Place{"entry", "E1", "value"}, "secret"), "steward-seal/1\nuser:ada\nentry\nE1\nvalue")
	if string(got) != "secret" {
		t.Errorf("got %q", got)
	}

	if len(dek) != 32 {
		t.Errorf("data key has %d bytes", len(dek))
	}
}
