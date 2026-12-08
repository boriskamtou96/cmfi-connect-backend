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
	if len(key) != 32 {
		return nil, fmt.Errorf("vault: the key must be 32 bytes, not %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead}, nil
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

// Open gives back what [Seal] encrypted with the same [context].
func (v *Vault) Open(sealed, context []byte) ([]byte, error) {
	size := v.aead.NonceSize()
	if len(sealed) < 1+size+v.aead.Overhead() || sealed[0] != version1 {
		return nil, ErrUnreadable
	}
	plain, err := v.aead.Open(nil, sealed[1:1+size], sealed[1+size:], context)
	if err != nil {
		return nil, ErrUnreadable
	}
	return plain, nil
}
