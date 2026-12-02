package backup

import (
	"bytes"
	"strings"
	"testing"
)

// TestCopyExactlyStopsAtTheDeclaredSizeWhenTheFileGrew pins the grow half of
// the fix directly: the tar header is already written and immutable, so the
// body must be truncated to it rather than carrying the extra bytes that
// arrived after the stat.
func TestCopyExactlyStopsAtTheDeclaredSizeWhenTheFileGrew(t *testing.T) {
	var got bytes.Buffer
	if err := copyExactly(&got, strings.NewReader("abcdefghij"), 4); err != nil {
		t.Fatalf("copyExactly: %v", err)
	}
	if got.String() != "abcd" {
		t.Fatalf("wrote %q, want %q", got.String(), "abcd")
	}
}

// TestCopyExactlyZeroPadsWhenTheFileShrank pins the other half. A file
// truncated between stat and read (a rotated log, a compacted database) leaves
// the body short, and archive/tar rejects the entry at flush time with
// "missed writing N bytes" — the same class of whole-snapshot failure, from
// the opposite direction.
func TestCopyExactlyZeroPadsWhenTheFileShrank(t *testing.T) {
	var got bytes.Buffer
	if err := copyExactly(&got, strings.NewReader("ab"), 5); err != nil {
		t.Fatalf("copyExactly: %v", err)
	}
	if got.String() != "ab\x00\x00\x00" {
		t.Fatalf("wrote %q, want %q", got.String(), "ab\x00\x00\x00")
	}
}
