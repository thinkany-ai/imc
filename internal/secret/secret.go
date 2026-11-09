// Package secret holds imc's small crypto helpers: random ids and keys,
// API key hashing, and at-rest encryption of channel credentials and
// webhook secrets.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// ID returns prefix + 24 random hex chars, e.g. "acc_3f9c…".
func ID(prefix string) string { return prefix + RandomHex(12) }

// RandomHex returns 2n random hex characters.
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("secret: crypto/rand failed: %v", err))
	}
	return hex.EncodeToString(b)
}

// NewAPIKey returns a fresh app API key ("imc_…"). Only its hash is stored.
func NewAPIKey() string { return "imc_" + RandomHex(24) }

// NewWebhookSecret returns a fresh webhook signing secret ("whsec_…").
func NewWebhookSecret() string { return "whsec_" + RandomHex(24) }

// HashKey is the stored form of an API key.
func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// Sign returns the X-Imc-Signature value for a webhook body:
// "t=<unix>,v1=<hex hmac-sha256(secret, t + "." + body)>".
func Sign(webhookSecret string, unix int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	fmt.Fprintf(mac, "%d.", unix)
	mac.Write(body)
	return fmt.Sprintf("t=%d,v1=%s", unix, hex.EncodeToString(mac.Sum(nil)))
}

const encPrefix = "enc:v1:"

// Box encrypts values at rest with AES-256-GCM. A Box without a key stores
// plaintext (development); set IMC_SECRET_KEY in production. Keep the key
// stable: rotating it makes stored credentials unreadable.
type Box struct{ aead cipher.AEAD }

// NewBox derives a 256-bit key from key (any string; sha256). Empty key →
// plaintext box.
func NewBox(key string) (*Box, error) {
	if key == "" {
		return &Box{}, nil
	}
	sum := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Encrypted reports whether this box encrypts.
func (b *Box) Encrypted() bool { return b.aead != nil }

// Seal encrypts plaintext (no-op without a key).
func (b *Box) Seal(plaintext string) string {
	if b.aead == nil || plaintext == "" {
		return plaintext
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic(fmt.Sprintf("secret: crypto/rand failed: %v", err))
	}
	out := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefix + base64.StdEncoding.EncodeToString(out)
}

// Open decrypts a Seal'ed value. Plaintext values (written without a key)
// pass through.
func (b *Box) Open(value string) (string, error) {
	if !strings.HasPrefix(value, encPrefix) {
		return value, nil
	}
	if b.aead == nil {
		return "", errors.New("secret: value is encrypted but IMC_SECRET_KEY is not set")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, encPrefix))
	if err != nil {
		return "", fmt.Errorf("secret: decode: %w", err)
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("secret: ciphertext too short")
	}
	pt, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("secret: decrypt (wrong IMC_SECRET_KEY?): %w", err)
	}
	return string(pt), nil
}
