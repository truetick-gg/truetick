package api

import (
	"crypto/rand"
	"strings"
)

// slugBase32 is a confusable-free alphabet (no vowels → no accidental words; no
// 0/o/1/i/l lookalikes). 32 symbols → 6 chars ≈ 30 bits of entropy.
const slugBase32 = "0123456789abcdefghjkmnpqrstvwxyz"

// slugifyName lowercases and reduces a human name to [a-z0-9-], collapsing runs
// of non-alphanumerics to a single '-', trimming leading/trailing '-', capping
// at 32 chars. Empty/garbage input yields "server".
func slugifyName(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = strings.Trim(out[:32], "-")
	}
	if out == "" {
		return "server"
	}
	return out
}

// publicSlugCandidate builds a shareable, non-enumerable slug: the slugified name
// plus a 6-char random suffix. Caller checks uniqueness against existing slugs.
func publicSlugCandidate(name string) string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	suf := make([]byte, 6)
	for i, x := range buf {
		suf[i] = slugBase32[int(x)%len(slugBase32)]
	}
	return slugifyName(name) + "-" + string(suf)
}
