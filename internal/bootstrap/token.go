// Package bootstrap implements the token-gated node bootstrap endpoint: it
// consumes a single-use join token and signs the calling node's CSR via the
// online intermediate CA (internal/nodeca). It also renders the agent
// cloud-init script.
package bootstrap

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
)

var nodeIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// ValidNodeID reports whether s is a safe node id: lowercase alphanumerics and
// hyphens, 2–63 chars, starting alphanumeric. No wildcards, dots, whitespace,
// or uppercase — so a node id can never become a wildcard SAN.
func ValidNodeID(s string) bool { return nodeIDRe.MatchString(s) }

// HashToken returns hex(sha256(raw)) — what gets stored for a join token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// MintToken generates a fresh single-use join token. raw is handed to the node
// (via cloud-init); only hash is stored. raw is 32 random bytes hex-encoded.
func MintToken() (raw, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("read random: %w", err)
	}
	raw = hex.EncodeToString(b)
	return raw, HashToken(raw), nil
}
