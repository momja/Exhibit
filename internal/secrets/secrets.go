// Package secrets protects short secrets at rest. The server root key also
// derives separate keys for connectors and other application purposes.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Box encrypts and decrypts small secrets with a fixed 256-bit key.
type Box struct {
	key [32]byte
}

// Load builds a Box from envSecret when non-empty (any string, hashed to 256
// bits), otherwise from a random key persisted at keyFile (created 0600 on
// first use).
func Load(envSecret, keyFile string) (*Box, error) {
	b := &Box{}
	if envSecret != "" {
		b.key = sha256.Sum256([]byte(envSecret))
		return b, nil
	}
	raw, err := os.ReadFile(keyFile)
	if errors.Is(err, os.ErrNotExist) {
		raw = make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return nil, fmt.Errorf("generate server secret: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(keyFile), 0o755); err != nil {
			return nil, fmt.Errorf("create secret dir: %w", err)
		}
		if err := os.WriteFile(keyFile, raw, 0o600); err != nil {
			return nil, fmt.Errorf("persist server secret: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("read server secret: %w", err)
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("server secret %s: want 32 bytes, got %d", keyFile, len(raw))
	}
	copy(b.key[:], raw)
	return b, nil
}

// DeriveKey returns a 32-byte key for purpose, derived from the same server
// secret this Box encrypts with. Other subsystems that need a key (the render
// tokens of av-c5aq) take one from here rather than adding a second thing for
// an operator to configure and lose. Each purpose string yields an independent
// key, so a weakness in one use can't be replayed against another — in
// particular the derived keys are one-way from, and never equal to, the AES-GCM
// key above.
func (b *Box) DeriveKey(purpose string) [32]byte {
	mac := hmac.New(sha256.New, b.key[:])
	mac.Write([]byte(purpose))
	var out [32]byte
	copy(out[:], mac.Sum(nil))
	return out
}

// Encrypt seals plaintext and returns base64(nonce || ciphertext).
func (b *Box) Encrypt(plaintext string) (string, error) {
	return b.encrypt([]byte(plaintext), nil)
}

// EncryptFor authenticates a record's context alongside the encrypted bytes.
// Each purpose uses its own key, independent of the unscoped storage format.
func (b *Box) EncryptFor(purpose string, plaintext, context []byte) (string, error) {
	scoped := Box{key: b.DeriveKey(purpose)}
	return scoped.encrypt(plaintext, context)
}

func (b *Box) encrypt(plaintext, context []byte) (string, error) {
	gcm, err := b.gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, context)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt.
func (b *Box) Decrypt(encoded string) (string, error) {
	return b.decrypt(encoded, nil)
}

// DecryptFor requires the same purpose and context as EncryptFor.
func (b *Box) DecryptFor(purpose, encoded string, context []byte) (string, error) {
	scoped := Box{key: b.DeriveKey(purpose)}
	return scoped.decrypt(encoded, context)
}

func (b *Box) decrypt(encoded string, context []byte) (string, error) {
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	gcm, err := b.gcm()
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], context)
	if err != nil {
		return "", fmt.Errorf("decrypt secret: %w", err)
	}
	return string(plain), nil
}

func (b *Box) gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(b.key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
