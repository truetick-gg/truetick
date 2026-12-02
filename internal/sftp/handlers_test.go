package sftp

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/sftp"
)

// openRootAt opens an os.Root jailed to dir (created if needed) for tests.
func openRootAt(t *testing.T, dir string) *os.Root {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestHandlersRoundTripAndJail(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s1")
	root := openRootAt(t, dir)
	h := newHandlers(root)

	// Mkdir
	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Mkdir", Filepath: "/world"}); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Write a file via the WriterAt the handler returns.
	w, err := h.FilePut.Filewrite(&sftp.Request{Method: "Put", Filepath: "/world/a.txt"})
	if err != nil {
		t.Fatalf("filewrite: %v", err)
	}
	if _, err := w.WriteAt([]byte("hello"), 0); err != nil {
		t.Fatalf("writeat: %v", err)
	}
	if c, ok := w.(io.Closer); ok {
		c.Close()
	}
	// Read it back via the ReaderAt.
	r, err := h.FileGet.Fileread(&sftp.Request{Method: "Get", Filepath: "/world/a.txt"})
	if err != nil {
		t.Fatalf("fileread: %v", err)
	}
	buf := make([]byte, 5)
	if n, _ := r.ReadAt(buf, 0); n != 5 || string(buf) != "hello" {
		t.Fatalf("readat = %q", buf[:n])
	}
	if c, ok := r.(io.Closer); ok {
		c.Close()
	}
	// List the dir.
	la, err := h.FileList.Filelist(&sftp.Request{Method: "List", Filepath: "/world"})
	if err != nil {
		t.Fatalf("filelist: %v", err)
	}
	infos := make([]os.FileInfo, 8)
	n, _ := la.ListAt(infos, 0)
	if n != 1 || infos[0].Name() != "a.txt" {
		t.Fatalf("list n=%d", n)
	}
	// Rename, then Stat the new path.
	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Rename", Filepath: "/world/a.txt", Target: "/world/b.txt"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if _, err := h.FileList.Filelist(&sftp.Request{Method: "Stat", Filepath: "/world/b.txt"}); err != nil {
		t.Fatalf("stat after rename: %v", err)
	}
	// Remove.
	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Remove", Filepath: "/world/b.txt"}); err != nil {
		t.Fatalf("remove: %v", err)
	}

	// Jail: traversal rejected on every op.
	if _, err := h.FileGet.Fileread(&sftp.Request{Method: "Get", Filepath: "/../escape"}); err == nil {
		t.Fatal("traversal read should fail")
	}
	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Mkdir", Filepath: "/../evil"}); err == nil {
		t.Fatal("traversal mkdir should fail")
	}
	// Symlink rejected.
	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Symlink", Filepath: "/l", Target: "/world"}); err == nil {
		t.Fatal("symlink should be rejected")
	}
}
