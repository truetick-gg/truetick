package sftp

import (
	"encoding/base64"
	"fmt"
	"runtime"
	"testing"

	"golang.org/x/crypto/argon2"
)

// TestVerifyPasswordMemoryIsBounded: every SFTP password attempt pays one
// argon2id verify — against dummyHash when the user is unknown — and the
// verifies of concurrent attempts add up in the process that also runs the
// wake proxy, metering and provisioning (sec-07). The passwords are 192-bit
// random tokens, so the memory cost buys no brute-force resistance; one verify
// must stay near OWASP's 19 MiB floor, not the 64 MiB it used to take.
func TestVerifyPasswordMemoryIsBounded(t *testing.T) {
	fresh, err := HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, hash string }{
		{"new hash", fresh},
		{"unknown-user dummy", dummyHash},
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		VerifyPassword(tc.hash, "pw")
		runtime.ReadMemStats(&after)
		if got := after.TotalAlloc - before.TotalAlloc; got > 24<<20 {
			t.Errorf("%s: one verify allocated %d MiB, want at most 24", tc.name, got>>20)
		}
	}
}

// TestVerifyPasswordAcceptsLegacyHashes: hashes stored before the memory cost
// was lowered carry their own m/t/p and must keep verifying — servers hold
// them until their owner rotates the SFTP password.
func TestVerifyPasswordAcceptsLegacyHashes(t *testing.T) {
	salt := []byte("0123456789abcdef")
	key := argon2.IDKey([]byte("legacy-pw"), salt, 2, 64*1024, 1, 32)
	enc := fmt.Sprintf("$argon2id$v=%d$m=65536,t=2,p=1$%s$%s", argon2.Version,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
	if !VerifyPassword(enc, "legacy-pw") {
		t.Fatal("a hash stored with the old 64 MiB parameters no longer verifies")
	}
	if VerifyPassword(enc, "legacy-pw!") {
		t.Fatal("a wrong password verified against a legacy hash")
	}
}

func TestHashVerifyRoundTrip(t *testing.T) {
	pw, err := GeneratePassword()
	if err != nil {
		t.Fatal(err)
	}
	if len(pw) < 20 {
		t.Fatalf("password too short: %q", pw)
	}
	enc, err := HashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(enc, pw) {
		t.Fatal("correct password should verify")
	}
	if VerifyPassword(enc, pw+"x") {
		t.Fatal("wrong password must not verify")
	}
	if VerifyPassword("not-a-valid-hash", pw) {
		t.Fatal("malformed hash must not verify (no panic)")
	}
	// Two hashes of the same password differ (random salt).
	enc2, _ := HashPassword(pw)
	if enc == enc2 {
		t.Fatal("hashes should differ by salt")
	}
}
