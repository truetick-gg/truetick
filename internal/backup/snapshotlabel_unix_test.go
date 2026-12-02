//go:build !windows

package backup

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts' own pick, run for real on the nodes' OS: the snapshot is the
// newer file, and `ls -1t "$sdir"*.tar.gz | head -1` still takes the backup
// (ADR-0102 §6, R-N4 B6). Not on Windows: there is no ls there, and the nodes
// are Linux.
func TestTheOffsiteScriptPickPassesOverASafetySnapshot(t *testing.T) {
	backupRoot := t.TempDir()
	m := New(platformDataRoot(t, "s1"), backupRoot, nil, 7)
	regular, err := m.CreateFileOfKind(context.Background(), "s1", KindManual)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindPreop); err != nil {
		t.Fatal(err)
	}
	sdir := filepath.Join(backupRoot, "s1") + "/"
	out, err := exec.Command("sh", "-c", `ls -1t "$1"*.tar.gz 2>/dev/null | head -1`, "sh", sdir).Output()
	if err != nil {
		t.Fatalf("the scripts' pick: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != regular.Path {
		t.Fatalf("ls -1t picked %q, want the backup %q, not the snapshot", got, regular.Path)
	}
}
