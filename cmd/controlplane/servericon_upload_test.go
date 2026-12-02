package main

import (
	"strings"
	"testing"

	"mchost/internal/servericon"
)

// A 64×64 PNG that passes servericon.Validate but is padded past
// servericon.MaxBytes used to upload "fine" through the POST
// /v1/servers/{id}/server-icon handler (which only enforced its own 1 MB
// body cap) and then be silently dropped from a sleeping server's list
// entry by servericon.Loader.Load, which enforces the 20 KiB cap. The
// handler must refuse an oversize-but-valid icon with the same number
// rather than let the two rules diverge (review finding, 2026-09-19).
func TestIconSizeErrorNamesTheLimit(t *testing.T) {
	n := servericon.MaxBytes + 4096 // 24576 bytes
	msg := iconSizeError(n)
	if !strings.Contains(msg, "24576 bytes") {
		t.Errorf("msg = %q, want it to name the icon's size (24576 bytes)", msg)
	}
	if !strings.Contains(msg, "20480") {
		t.Errorf("msg = %q, want it to name the limit (20480)", msg)
	}
}
