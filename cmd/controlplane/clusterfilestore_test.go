package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/files"
)

// TestClusterFileStoreCreateAndWriteDelegateToTheRightFileStoreMethod is
// M1 (whole-branch review): clusterFileStore's Create and Write share the
// exact same signature (serverID, path string, content []byte) error, so a
// call swapped between the two at this adapter — "func (a clusterFileStore)
// Create(...) { return a.fs.Write(...) }" instead of a.fs.Create — compiles
// clean and returns nil on the happy path, invisible to any test that only
// checks err == nil. No test referenced clusterFileStore at all before this
// one, on either its Create or Write half.
//
// Since clusterFileStore wraps the CONCRETE *files.FileStore (not an
// interface — there is nothing to inject a recording fake behind here), this
// proves the delegation BEHAVIORALLY against a real FileStore instead:
// Create must refuse a path that is already occupied (files.ErrDestinationExists,
// content left untouched — that is Create's whole contract, and Write does
// not have it), and Write must overwrite that same occupied path (that is
// Write's whole contract, and Create does not have it — it would refuse).
// A swap in either direction flips one of these two assertions.
func TestClusterFileStoreCreateAndWriteDelegateToTheRightFileStoreMethod(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := files.New(root)
	a := clusterFileStore{fs}

	// Occupy the path first via the real Write, so the assertions below
	// exercise a REAL collision, not an absent-path coincidence.
	if err := a.Write("s1", "server.properties", []byte("original")); err != nil {
		t.Fatalf("seed Write: %v", err)
	}

	// Create onto an occupied path must refuse — proves Create reaches
	// fs.Create, not fs.Write (which would silently overwrite here).
	if err := a.Create("s1", "server.properties", []byte("clobber")); !errors.Is(err, files.ErrDestinationExists) {
		t.Fatalf("Create onto existing: err = %v, want ErrDestinationExists (Create must not have been swapped for Write)", err)
	}
	if b, _, err := a.Read("s1", "server.properties"); err != nil || string(b) != "original" {
		t.Fatalf("content after refused Create = %q err=%v, want %q untouched", b, err, "original")
	}

	// Write onto the SAME occupied path must succeed and overwrite — proves
	// Write reaches fs.Write, not fs.Create (which would refuse here).
	if err := a.Write("s1", "server.properties", []byte("updated")); err != nil {
		t.Fatalf("Write onto existing: err = %v, want nil (Write must not have been swapped for Create)", err)
	}
	if b, _, err := a.Read("s1", "server.properties"); err != nil || string(b) != "updated" {
		t.Fatalf("content after Write = %q err=%v, want %q", b, err, "updated")
	}
}
