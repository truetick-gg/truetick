// Package apikey generates and hashes per-account API key secrets (ttk_…).
package apikey

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

const Prefix = "ttk_"

// AppPrefix marks a user-bound third-party app token (ADR-0084). Distinct from
// Prefix so the public interceptor routes the two kinds before any gate runs.
const AppPrefix = "tta_"

// Generate returns a fresh secret, its display prefix, and its sha256 hash.
// secret = "ttk_" + 32 random bytes (url-safe base64, no padding → 43 chars).
func Generate() (secret, prefix string, hash []byte, err error) {
	return GenerateWith(Prefix)
}

// GenerateWith is Generate for an arbitrary token prefix.
func GenerateWith(prefix string) (secret, display string, hash []byte, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", nil, err
	}
	secret = prefix + base64.RawURLEncoding.EncodeToString(buf)
	return secret, secret[:12], Hash(secret), nil
}

// Hash returns sha256(secret) — the stored/looked-up form.
func Hash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}
