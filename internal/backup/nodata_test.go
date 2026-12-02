package backup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// ErrNoData lets a restore go ahead without its safety snapshot (R-N4 B5), so
// it is only for one case: the server's directory is missing from a data root
// that is in use. Everything else is a failure to save, and the restore is
// refused.

// platformDataRoot is a data root as a running node has it: what the
// platform writes there itself at startup — .rcon, .tmp, .sftp on every node,
// cluster/ on na-1, .orphans after a sweep — plus a stray file, and the given
// servers' directories.
func platformDataRoot(t *testing.T, servers ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range append([]string{".rcon", ".tmp", ".sftp", ".orphans", "cluster"}, servers...) {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "stray"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// A server with no data directory has nothing to archive: CreateFile says so
// with ErrNoData instead of a walk error, so a restore's safety snapshot can
// tell "nothing to save" from "could not save".
func TestCreateFileWithoutADataDirectoryIsErrNoData(t *testing.T) {
	m := New(platformDataRoot(t, "other"), t.TempDir(), nil, 7)
	if _, err := m.CreateFile(context.Background(), "gone"); !errors.Is(err, ErrNoData) {
		t.Fatalf("err = %v, want ErrNoData", err)
	}
}

// A data root without any server's directory — the mount point of a volume
// that is not mounted, where the node has still written its own .rcon, .tmp
// and .sftp — is the node's fault, as is a missing root or one that is not a
// directory: every server on it would look empty, and a restore would extract
// onto the system disk (B4+B5 delta reviews, M3 and I1). A plain error, not
// ErrNoData — and not fs.ErrNotExist either, which nothing upstream should
// read as "no data".
func TestCreateFileOnABrokenDataRootIsNotErrNoData(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{
		"missing":                 filepath.Join(t.TempDir(), "unmounted"),
		"empty":                   t.TempDir(),
		"not a dir":               file,
		"only the platform's own": platformDataRoot(t),
	} {
		m := New(root, t.TempDir(), nil, 7)
		_, err := m.CreateFile(context.Background(), "s1")
		if err == nil || errors.Is(err, ErrNoData) || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: err = %v, want a plain error", name, err)
		}
	}
}

// A stat failure other than "does not exist" is in nodata_unix_test.go.
