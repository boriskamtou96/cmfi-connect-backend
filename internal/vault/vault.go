// Package vault encrypts the data the server keeps for a member without
// reading it (the items the app synchronises): AES-256-GCM, with a key that
// lives only in the server's configuration, never in the database or its
// backups. A copy of the database alone can't be read.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// version 1: AES-256-GCM, a random nonce of 12 bytes. The first byte of what
// is sealed says the version, so that the key can change one day.
const version1 = 1

// ErrUnreadable: sealed with another key, changed, or not sealed by us.
var ErrUnreadable = errors.New("vault: unreadable")

type Vault struct {
	aead cipher.AEAD
	// the keys used before (SYNC_PREVIOUS_ENCRYPTION_KEYS): they still open,
	// they no longer seal
	previous []cipher.AEAD
}

// Parse takes the key as SYNC_ENCRYPTION_KEY gives it: 32 bytes in base64
// (`openssl rand -base64 32`).
func Parse(key string) (*Vault, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil {
		return nil, fmt.Errorf("vault: the key is not base64: %w", err)
	}
	return New(raw)
}

func New(key []byte) (*Vault, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead}, nil
}

// WithPrevious adds the keys used before the current one, in the form of
// [Parse]: what they sealed still opens, while everything written from now on
// is sealed with the current key. A key can thus change without losing data.
func (v *Vault) WithPrevious(keys ...string) (*Vault, error) {
	previous := append([]cipher.AEAD{}, v.previous...)
	for i, key := range keys {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
		if err != nil {
			return nil, fmt.Errorf("vault: previous key %d is not base64: %w", i+1, err)
		}
		aead, err := newAEAD(raw)
		if err != nil {
			return nil, fmt.Errorf("vault: previous key %d: %w", i+1, err)
		}
		previous = append(previous, aead)
	}
	return &Vault{aead: v.aead, previous: previous}, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("vault: the key must be 32 bytes, not %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts [plain]. [context] (whose item it is) is bound to it: what
// is sealed for one item can't be opened as another's.
func (v *Vault) Seal(plain, context []byte) []byte {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic(err) // crypto/rand never fails on the systems we run
	}
	sealed := append([]byte{version1}, nonce...)
	return v.aead.Seal(sealed, nonce, plain, context)
}

// Open gives back what [Seal] encrypted with the same [context], with the
// current key or one of the previous ones.
func (v *Vault) Open(sealed, context []byte) ([]byte, error) {
	size := v.aead.NonceSize()
	if len(sealed) < 1+size+v.aead.Overhead() || sealed[0] != version1 {
		return nil, ErrUnreadable
	}
	nonce, ciphertext := sealed[1:1+size], sealed[1+size:]
	for _, aead := range append([]cipher.AEAD{v.aead}, v.previous...) {
		if plain, err := aead.Open(nil, nonce, ciphertext, context); err == nil {
			return plain, nil
		}
	}
	return nil, ErrUnreadable
}
