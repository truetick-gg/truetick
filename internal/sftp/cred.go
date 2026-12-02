package sftp

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters for new hashes: OWASP's floor for argon2id (19 MiB, t=2,
// p=1; Password Storage Cheat Sheet, read 2026-09-23:
// https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html).
// The passwords are 192-bit random tokens (GeneratePassword), so the KDF cost
// adds no brute-force resistance that matters; what it does add is memory held
// by every login attempt — unknown users included, via dummyHash — in the
// process that also runs the wake proxy, metering and provisioning (sec-07).
// VerifyPassword reads m/t/p from the stored hash, so hashes made with the old
// 64 MiB cost keep verifying (at that cost) until their password is rotated.
const (
	a2Time    = 2
	a2Memory  = 19 * 1024 // KiB
	a2Threads = 1
	a2KeyLen  = 32
	a2SaltLen = 16
)

// GeneratePassword returns a 24-byte url-safe random token (~32 chars).
func GeneratePassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashPassword returns a self-describing argon2id encoded string.
func HashPassword(plain string) (string, error) {
	salt := make([]byte, a2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(plain), salt, a2Time, a2Memory, a2Threads, a2KeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, a2Memory, a2Time, a2Threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword reports whether plain matches the argon2id encoded string.
// Returns false (never panics) on any parse error.
func VerifyPassword(encoded, plain string) bool {
	parts := strings.Split(encoded, "$")
	// ["", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash]
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version, mem, time, threads int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return false
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &time, &threads); err != nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(plain), salt, uint32(time), uint32(mem), uint8(threads), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}
