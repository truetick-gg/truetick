//go:build !windows

package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Only "does not exist" is no data: any other answer from looking at the
// server's directory — here a symlink loop, ELOOP — is not, or a restore could
// overwrite files it did not snapshot (B4+B5 delta review, I1). CreateFile may
// even succeed here (filepath.Walk Lstats the root and archives the link);
// what it must never say is "no data". The root holds another server, so the
// data root is in use and only the stat decides. Not on Windows: a symlink
// there needs a privilege, and the nodes are Linux.
func TestCreateFileStatFailureIsNotErrNoData(t *testing.T) {
	root := platformDataRoot(t, "other")
	loop := filepath.Join(root, "s1")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	m := New(root, t.TempDir(), nil, 7)
	if _, err := m.CreateFile(context.Background(), "s1"); errors.Is(err, ErrNoData) {
		t.Fatalf("err = %v — a directory that could not be read is not \"no data\"", err)
	}
}
