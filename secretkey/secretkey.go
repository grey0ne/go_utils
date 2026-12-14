// Package secretkey is the one secret of a service, SECRET_KEY, and the keys derived from it: a
// project keeps a single secret in its environment, and every use (encrypting tokens at rest,
// signing cookies, …) takes a key of its own, derived with HKDF-SHA256 for a purpose.
//
//	key, err := secretkey.FromEnv()                    // SECRET_KEY, at least 32 bytes
//	box, err := key.Box("money bank tokens")           // AES-256-GCM of that purpose
//	sealed := box.Seal(token, []byte(userID))          // bound to the row's owner
//	token, err := box.Open(sealed, []byte(userID))
//	mac := key.Derive("money cookie signatures", 32)   // any other key
//
// The purpose names the project and the use; changing it (or SECRET_KEY) changes the key, so
// what was sealed with the old one no longer opens. Keys of different purposes are independent:
// one never reveals another or the secret.
package secretkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/grey0ne/go_utils/env"
)

// Env: the variable of the secret.
const Env = "SECRET_KEY"

// MinLen: the shortest secret (bytes of the value as it is: `openssl rand -base64 48` gives 64).
const MinLen = 32

var (
	// ErrMissing: SECRET_KEY is not set.
	ErrMissing = errors.New(Env + " is not set: openssl rand -base64 48")
	// ErrShort: the secret is shorter than MinLen.
	ErrShort = fmt.Errorf("%s: at least %d bytes (openssl rand -base64 48)", Env, MinLen)
	// ErrOpen: a sealed value does not open — tampered, of another purpose, other additional data
	// or another secret.
	ErrOpen = errors.New("secretkey: the sealed value does not open")
)

// Key: the secret. The zero Key has none (IsZero): its methods fail or panic.
type Key struct{ secret []byte }

// New: a Key of the secret (its bytes as they are, at least MinLen).
func New(secret []byte) (Key, error) {
	if len(secret) == 0 {
		return Key{}, ErrMissing
	}
	if len(secret) < MinLen {
		return Key{}, ErrShort
	}
	return Key{secret: append([]byte(nil), secret...)}, nil
}

// FromEnv: the Key of SECRET_KEY (ErrMissing when unset: a service that needs it only for an
// optional feature may go on without it).
func FromEnv() (Key, error) { return New([]byte(env.String(Env, ""))) }

func (k Key) IsZero() bool { return len(k.secret) == 0 }

// Derive: n bytes of the key of the purpose — HKDF-SHA256 of the secret, no salt, the purpose as
// the info. Panics on the zero Key or an empty purpose (programming errors).
func (k Key) Derive(purpose string, n int) []byte {
	if k.IsZero() {
		panic("secretkey: Derive of the zero Key")
	}
	if purpose == "" {
		panic("secretkey: an empty purpose")
	}
	key, err := hkdf.Key(sha256.New, k.secret, nil, purpose, n)
	if err != nil {
		panic(err)
	}
	return key
}

// Box: authenticated encryption (AES-256-GCM) with the key of a purpose.
type Box struct{ aead cipher.AEAD }

// Box of the purpose; an error for the zero Key.
func (k Key) Box(purpose string) (*Box, error) {
	if k.IsZero() {
		return nil, ErrMissing
	}
	block, err := aes.NewCipher(k.Derive(purpose, 32))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal: a random nonce, then the ciphertext. The additional data (e.g. the id of the row's owner)
// is not stored but must be given to Open again: a value copied to another owner's row fails.
func (b *Box) Seal(plaintext, additional []byte) []byte {
	nonce := make([]byte, b.aead.NonceSize(), b.aead.NonceSize()+len(plaintext)+b.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return b.aead.Seal(nonce, nonce, plaintext, additional)
}

// Open: the plaintext of a Seal with the same additional data, ErrOpen otherwise.
func (b *Box) Open(sealed, additional []byte) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(sealed) < n+b.aead.Overhead() {
		return nil, ErrOpen
	}
	plain, err := b.aead.Open(nil, sealed[:n], sealed[n:], additional)
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}
