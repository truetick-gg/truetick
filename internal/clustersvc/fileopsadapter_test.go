package clustersvc

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/files"
)

// TestFileOpsAdapterCreateAndWriteDelegateToTheRightFileStoreMethod is the
// agent-node half of M1 (whole-branch review) — the same finding as
// cmd/controlplane's clusterFileStore (the control-node half): fileStoreAdapter's
// Create and Write share one signature, so a swapped call — "func (a
// *fileStoreAdapter) Create(...) { return a.fs.Write(...) }" instead of
// a.fs.Create — compiles clean and returns nil on the happy path, and no
// test referenced fileStoreAdapter's Create or Write before this one.
//
// fileStoreAdapter wraps the CONCRETE *files.FileStore, so — same as
// clusterFileStore — there is no interface seam to inject a recording fake
// behind; this proves the delegation BEHAVIORALLY against a real FileStore:
// Create must refuse an occupied path (files.ErrDestinationExists, content
// untouched — Write does not have this refusal), and Write must overwrite
// that same occupied path (Create does not have this — it would refuse). A
// swap in either direction flips one of the two assertions below.
func TestFileOpsAdapterCreateAndWriteDelegateToTheRightFileStoreMethod(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := files.New(root)
	a := NewFileOpsAdapter(fs)

	if err := a.Write("s1", "server.properties", []byte("original")); err != nil {
		t.Fatalf("seed Write: %v", err)
	}

	if err := a.Create("s1", "server.properties", []byte("clobber")); !errors.Is(err, files.ErrDestinationExists) {
		t.Fatalf("Create onto existing: err = %v, want ErrDestinationExists (Create must not have been swapped for Write)", err)
	}
	if b, _, err := a.Read("s1", "server.properties"); err != nil || string(b) != "original" {
		t.Fatalf("content after refused Create = %q err=%v, want %q untouched", b, err, "original")
	}

	if err := a.Write("s1", "server.properties", []byte("updated")); err != nil {
		t.Fatalf("Write onto existing: err = %v, want nil (Write must not have been swapped for Create)", err)
	}
	if b, _, err := a.Read("s1", "server.properties"); err != nil || string(b) != "updated" {
		t.Fatalf("content after Write = %q err=%v, want %q", b, err, "updated")
	}
}
