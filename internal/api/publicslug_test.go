package api

import (
	"regexp"
	"strings"
	"testing"
)

func TestSlugifyName(t *testing.T) {
	cases := map[string]string{
		"My SMP":                 "my-smp",
		"  spaces  ":             "spaces",
		"Wéïrd!!Chars":           "w-rd-chars",
		"":                       "server",
		strings.Repeat("a", 100): strings.Repeat("a", 32), // capped at 32
	}
	for in, want := range cases {
		if got := slugifyName(in); got != want {
			t.Errorf("slugifyName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublicSlugCandidateShape(t *testing.T) {
	re := regexp.MustCompile(`^my-smp-[0-9a-hjkmnp-tv-z]{6}$`) // base32 w/o vowels & lookalikes
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		s := publicSlugCandidate("My SMP")
		if !re.MatchString(s) {
			t.Fatalf("candidate %q does not match shape", s)
		}
		seen[s] = true
	}
	if len(seen) < 190 { // suffix must be effectively random (allow a few collisions)
		t.Fatalf("only %d distinct of 200 — suffix not random", len(seen))
	}
}
