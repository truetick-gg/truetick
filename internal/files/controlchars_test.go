package files

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A control character in a path is never a real file name — it is always a UI
// mistake being taken literally. Prod evidence (firsmp, 2026-07-27): the
// panel's "New Folder" prompt takes a NAME but hands it to mkdir as a PATH, so a
// pasted Skript body became a directory tree —
//
//	plugins/Skript/scripts/hazelffa.sk/          <- directory
//	  "every 15 seconds:\n    loop blocks …"     <- directory named after the script
//
// The owner believed they had written a script; the script silently did not
// exist. `play` carries the same shape (scripts/string.sk is a directory).
// Rejecting control characters at this boundary covers every entry point at
// once — panel, CLI, public API — instead of one form at a time.
func TestCleanRelRejectsControlCharacters(t *testing.T) {
	cases := map[string]string{
		"pasted script body":  "hazelffa.sk/every 15 seconds:\n    loop blocks between a and b:",
		"carriage return":     "scripts/clear\rffa.sk",
		"tab":                 "scripts/clear\tffa.sk",
		"escape":              "scripts/clear\x1bffa.sk",
		"delete":              "scripts/clear\x7fffa.sk",
		"NUL (already known)": "scripts/clear\x00ffa.sk",
		"bare newline name":   "\n",
	}
	for name, p := range cases {
		if _, err := CleanRel(p); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%s: CleanRel(%q) err = %v, want ErrInvalidPath", name, p, err)
		}
	}
}

// Ordinary names must keep working — spaces, parentheses, unicode and dots are
// all legitimate in a server's data dir (uploaded jars routinely carry them).
func TestCleanRelKeepsOrdinaryNames(t *testing.T) {
	for _, p := range []string{
		"plugins/My Plugin (1).jar",
		"config/paper-world-defaults.yml",
		"конфиг.yml",
		"mods/fabric-api-0.141.5+1.21.11.jar",
		"world/DIM-1/region/r.0.0.mca",
	} {
		if _, err := CleanRel(p); err != nil {
			t.Errorf("CleanRel(%q) = %v, want ok", p, err)
		}
	}
}

// The guard must hold through the API surface, not just the helper: Mkdir is the
// exact path that created the directory-named-after-a-script on prod.
func TestMkdirRejectsControlCharacters(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)
	bad := "scripts/hazelffa.sk/every 15 seconds:\n    loop blocks:"
	if err := s.Mkdir("s1", bad); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Mkdir err = %v, want ErrInvalidPath", err)
	}
	if _, err := os.Stat(filepath.Join(root, "s1", "scripts")); !os.IsNotExist(err) {
		t.Fatalf("rejected mkdir still created a tree: %v", err)
	}
}
