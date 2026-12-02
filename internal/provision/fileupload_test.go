package provision

import (
	"errors"
	"strings"
	"testing"
)

func TestSanitizeUploadName(t *testing.T) {
	good := []string{"data.zip", "config.yml", "build.litematic", "no-ext", "Weird Name 1.2.json", strings.Repeat("a", 255)}
	for _, in := range good {
		got, err := SanitizeUploadName(in)
		if err != nil || got != in {
			t.Errorf("SanitizeUploadName(%q) = (%q,%v), want (%q,nil)", in, got, err, in)
		}
	}
	bad := []string{"", "../escape", "dir/file", `dir\file`, "x\x00", "..", ".", strings.Repeat("a", 256)}
	for _, in := range bad {
		if _, err := SanitizeUploadName(in); !errors.Is(err, ErrBadUploadName) {
			t.Errorf("SanitizeUploadName(%q) err = %v, want ErrBadUploadName", in, err)
		}
	}
}
