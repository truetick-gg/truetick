package api

import (
	"crypto/rand"
	"encoding/base64"
)

// userCodeAlphabet excludes look-alike chars (0/O, 1/I/L) for human transcription.
const userCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// genDeviceCode returns a 32-byte URL-safe opaque token the CLI polls with.
// It's a var (not a func) so tests can force the crypto/rand-exhaustion path
// without touching global RNG state.
var genDeviceCode = func() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// genUserCode returns a short human code formatted XXXX-XXXX from the safe
// alphabet. Also a var — see genDeviceCode.
var genUserCode = func() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 9)
	for i, x := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, userCodeAlphabet[int(x)%len(userCodeAlphabet)])
	}
	return string(out), nil
}
