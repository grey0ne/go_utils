package secretkey

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

var secret = []byte("an example secret of the tests, 48+ bytes long....")

func TestNew(t *testing.T) {
	if _, err := New(nil); !errors.Is(err, ErrMissing) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := New([]byte("short")); !errors.Is(err, ErrShort) {
		t.Fatalf("short: %v", err)
	}
	t.Setenv(Env, "  ")
	if _, err := FromEnv(); !errors.Is(err, ErrMissing) {
		t.Fatalf("blank env: %v", err)
	}
	t.Setenv(Env, string(secret))
	k, err := FromEnv()
	if err != nil || k.IsZero() {
		t.Fatalf("env: %v", err)
	}
	if _, err := (Key{}).Box("x"); !errors.Is(err, ErrMissing) {
		t.Fatalf("zero box: %v", err)
	}
}

// TestDerive: the derivation is HKDF-SHA256(secret, no salt, info = purpose) — pinned, so the keys
// of the projects never change with a refactoring (secstore's TOTP secrets were sealed this way
// before the package existed); purposes give independent keys.
func TestDerive(t *testing.T) {
	k, _ := New(secret)
	want, _ := hkdf.Key(sha256.New, secret, nil, "secstore two-factor secrets", 32)
	if got := k.Derive("secstore two-factor secrets", 32); !bytes.Equal(got, want) {
		t.Fatal("not HKDF-SHA256 with the purpose as the info")
	}
	if got := hex.EncodeToString(k.Derive("a", 16)); got != hex.EncodeToString(mustHKDF("a", 16)) {
		t.Fatal(got)
	}
	if bytes.Equal(k.Derive("a", 32), k.Derive("b", 32)) {
		t.Fatal("two purposes, one key")
	}
	for _, f := range []func(){func() { (Key{}).Derive("a", 32) }, func() { k.Derive("", 32) }} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			f()
		}()
	}
}

func mustHKDF(info string, n int) []byte {
	b, err := hkdf.Key(sha256.New, secret, nil, info, n)
	if err != nil {
		panic(err)
	}
	return b
}

func TestBox(t *testing.T) {
	k, _ := New(secret)
	box, err := k.Box("test tokens")
	if err != nil {
		t.Fatal(err)
	}
	sealed := box.Seal([]byte("refresh-token"), []byte("org-1"))
	if again := box.Seal([]byte("refresh-token"), []byte("org-1")); bytes.Equal(sealed, again) {
		t.Fatal("the nonce repeats")
	}
	if plain, err := box.Open(sealed, []byte("org-1")); err != nil || string(plain) != "refresh-token" {
		t.Fatalf("open: %q %v", plain, err)
	}
	// Negative: other additional data, a tampered or truncated value, another purpose or secret.
	if _, err := box.Open(sealed, []byte("org-2")); !errors.Is(err, ErrOpen) {
		t.Fatalf("other owner: %v", err)
	}
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 1
	if _, err := box.Open(tampered, []byte("org-1")); !errors.Is(err, ErrOpen) {
		t.Fatalf("tampered: %v", err)
	}
	if _, err := box.Open(sealed[:10], []byte("org-1")); !errors.Is(err, ErrOpen) {
		t.Fatalf("truncated: %v", err)
	}
	other, _ := k.Box("other tokens")
	if _, err := other.Open(sealed, []byte("org-1")); !errors.Is(err, ErrOpen) {
		t.Fatalf("other purpose: %v", err)
	}
	k2, _ := New(append([]byte("another "), secret...))
	box2, _ := k2.Box("test tokens")
	if _, err := box2.Open(sealed, []byte("org-1")); !errors.Is(err, ErrOpen) {
		t.Fatalf("other secret: %v", err)
	}
}

// TestBoxFormat: nonce ‖ AES-256-GCM(Derive(purpose)) — what secstore's twofactor.Box stores, so
// its rows open with a Box of the same purpose.
func TestBoxFormat(t *testing.T) {
	k, _ := New(secret)
	block, _ := aes.NewCipher(mustHKDF("secstore two-factor secrets", 32))
	aead, _ := cipher.NewGCM(block)
	nonce := make([]byte, aead.NonceSize())
	legacy := aead.Seal(append([]byte(nil), nonce...), nonce, []byte("JBSWY3DPEHPK3PXP"), []byte("user-1"))
	box, _ := k.Box("secstore two-factor secrets")
	if plain, err := box.Open(legacy, []byte("user-1")); err != nil || string(plain) != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("legacy: %q %v", plain, err)
	}
}
