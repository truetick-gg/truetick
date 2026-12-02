package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
)

// Parked minor (Task 11b re-review): a bind written in another but equivalent
// form — a legacy "…/s1/" with a trailing slash — is the SAME directory. It
// used to fall through to the sibling rule (same parent after Clean) and
// recreate the container onto the very dir it already had.
func TestDataBindActionComparesCleanForms(t *testing.T) {
	root := t.TempDir()
	want := filepath.Join(root, "s1")
	if err := os.MkdirAll(want, 0o755); err != nil {
		t.Fatal(err)
	}
	desired := lifecycle.ContainerSpec{DataDir: want}
	src := strings.TrimSuffix(desired.DataBind(), ":"+desired.DataMountPath())
	for _, b := range []string{src + "/:/data", src + "/.:/data", src + ":/data"} {
		recreate, err := dataBindAction("s1", []string{b}, desired)
		if err != nil || recreate {
			t.Errorf("bind %q: recreate=%v err=%v, want no action — it is the desired dir", b, recreate, err)
		}
	}
}

// The two outside-dataRoot branches the EnsureCurrent tests never reached
// (Task 11b re-review): a bound source outside the data root that is GONE is
// followed to the desired dir when that exists, and left alone when that is
// gone too (nothing safe to recreate onto; the start proceeds as before).
func TestDataBindActionOutsideDataRoot(t *testing.T) {
	root := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "old-root", "s1") // not under root, never created
	bind := filepath.ToSlash(elsewhere) + ":/data"

	t.Run("gone, desired exists", func(t *testing.T) {
		want := filepath.Join(root, "exists", "s1")
		if err := os.MkdirAll(want, 0o755); err != nil {
			t.Fatal(err)
		}
		recreate, err := dataBindAction("s1", []string{bind}, lifecycle.ContainerSpec{DataDir: want})
		if err != nil || !recreate {
			t.Fatalf("recreate=%v err=%v, want a recreate onto the desired dir", recreate, err)
		}
	})
	t.Run("gone, desired gone too", func(t *testing.T) {
		want := filepath.Join(root, "missing", "s1")
		recreate, err := dataBindAction("s1", []string{bind}, lifecycle.ContainerSpec{DataDir: want})
		if err != nil || recreate {
			t.Fatalf("recreate=%v err=%v, want no action", recreate, err)
		}
	})
}
