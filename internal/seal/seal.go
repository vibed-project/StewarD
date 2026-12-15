// Package seal encrypts content at rest (spec/encryption.md, ADR-0020):
// master keys that the deployment holds wrap one data key per owner, and
// data keys seal columns. It knows nothing about the database, and its
// errors never contain key material or content.
package seal

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const keySize = 32

var (
	// ErrOpen: the text is not what was sealed for this place with this
	// key: another key, another record, or changed text.
	ErrOpen = errors.New("cannot decrypt")
	// ErrUnknownMaster: no configured master key has this id.
	ErrUnknownMaster = errors.New("unknown master key")
)

// MasterKey wraps data keys.
type MasterKey struct {
	id   string
	aead cipher.AEAD
}

// ParseMasterKey reads a key file's content: 32 bytes in standard base64
// with padding, optionally followed by one newline.
func ParseMasterKey(b []byte) (MasterKey, error) {
	b = bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
	// The decoder skips line breaks; a key is one line.
	if bytes.ContainsAny(b, "\r\n") {
		return MasterKey{}, errors.New("a master key is one line: 32 random bytes in base64")
	}
	key, err := base64.StdEncoding.Strict().DecodeString(string(b))
	if err != nil || len(key) != keySize {
		return MasterKey{}, errors.New("a master key is 32 random bytes in base64")
	}
	sum := sha256.Sum256(append([]byte("steward-master-key/1\n"), key...))
	return MasterKey{id: hex.EncodeToString(sum[:])[:16], aead: newAEAD(key)}, nil
}

// ID names the key in the database, logs and errors.
func (m MasterKey) ID() string { return m.id }

// Keyring is the set of master keys a deployment accepts.
type Keyring struct {
	primary string
	keys    map[string]MasterKey
}

// NewKeyring returns a keyring that wraps with primary and unwraps with
// any of the keys. The same key twice is an error.
func NewKeyring(primary MasterKey, additional ...MasterKey) (*Keyring, error) {
	r := &Keyring{primary: primary.id, keys: map[string]MasterKey{}}
	for _, k := range append([]MasterKey{primary}, additional...) {
		if k.aead == nil {
			return nil, errors.New("seal: empty master key")
		}
		if _, dup := r.keys[k.id]; dup {
			return nil, fmt.Errorf("master key %s is given twice", k.id)
		}
		r.keys[k.id] = k
	}
	return r, nil
}

// Primary is the id of the master key that wraps new data keys.
func (r *Keyring) Primary() string { return r.primary }

// Has reports whether the keyring holds the master key with this id.
func (r *Keyring) Has(masterID string) bool { _, ok := r.keys[masterID]; return ok }

// Wrapped is a data key as it is stored.
type Wrapped struct {
	ID       string // the data key's id
	OwnerID  string
	MasterID string // the master key that wraps it
	Key      string
}

// NewDataKey creates a data key for ownerID, wrapped by the primary key.
func (r *Keyring) NewDataKey(ownerID, id string) (*DataKey, Wrapped) {
	key := make([]byte, keySize)
	rand.Read(key) // never fails (crypto/rand)
	w := Wrapped{ID: id, OwnerID: ownerID, MasterID: r.primary}
	w.Key = sealText(r.keys[r.primary].aead, key, wrapAAD(w))
	return &DataKey{id: id, ownerID: ownerID, aead: newAEAD(key)}, w
}

// Unwrap opens a stored data key.
func (r *Keyring) Unwrap(w Wrapped) (*DataKey, error) {
	key, err := r.unwrap(w)
	if err != nil {
		return nil, err
	}
	return &DataKey{id: w.ID, ownerID: w.OwnerID, aead: newAEAD(key)}, nil
}

// Rewrap returns the same data key wrapped by the primary key.
func (r *Keyring) Rewrap(w Wrapped) (Wrapped, error) {
	key, err := r.unwrap(w)
	if err != nil {
		return Wrapped{}, err
	}
	w.MasterID = r.primary
	w.Key = sealText(r.keys[r.primary].aead, key, wrapAAD(w))
	return w, nil
}

func (r *Keyring) unwrap(w Wrapped) ([]byte, error) {
	m, ok := r.keys[w.MasterID]
	if !ok {
		return nil, fmt.Errorf("data key %s: %w %s", w.ID, ErrUnknownMaster, w.MasterID)
	}
	key, err := openText(m.aead, w.Key, wrapAAD(w))
	if err != nil || len(key) != keySize {
		return nil, fmt.Errorf("data key %s with master key %s: %w", w.ID, w.MasterID, ErrOpen)
	}
	return key, nil
}

// DataKey seals the content of one owner.
type DataKey struct {
	id, ownerID string
	aead        cipher.AEAD
}

// ID is the key's id, stored with each row it seals.
func (d *DataKey) ID() string { return d.id }

// Place is the column of a record a text belongs to. Sealed text opens
// only in its own place.
type Place struct {
	Kind   string // entry, proposal or access_request
	ID     string // the record's id
	Column string
}

// Seal encrypts text for p.
func (d *DataKey) Seal(p Place, text string) string {
	return sealText(d.aead, []byte(text), d.aad(p))
}

// Open decrypts what Seal returned for the same place.
func (d *DataKey) Open(p Place, sealed string) (string, error) {
	b, err := openText(d.aead, sealed, d.aad(p))
	if err != nil {
		return "", fmt.Errorf("%s %s %s: %w", p.Kind, p.ID, p.Column, err)
	}
	return string(b), nil
}

func (d *DataKey) aad(p Place) []byte {
	return []byte(strings.Join([]string{"steward-seal/1", d.ownerID, p.Kind, p.ID, p.Column}, "\n"))
}

func wrapAAD(w Wrapped) []byte {
	return []byte(strings.Join([]string{"steward-wrap/1", w.OwnerID, w.ID, w.MasterID}, "\n"))
}

// newAEAD is AES-256-GCM with a random nonce put before the ciphertext.
// Its errors are impossible for a 32-byte key.
func newAEAD(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	a, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return a
}

func sealText(a cipher.AEAD, plain, aad []byte) string {
	return base64.StdEncoding.EncodeToString(a.Seal(nil, nil, plain, aad))
}

func openText(a cipher.AEAD, sealed string, aad []byte) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return nil, ErrOpen
	}
	plain, err := a.Open(nil, nil, b, aad)
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}
