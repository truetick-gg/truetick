package provision

import (
	"errors"
	"testing"
)

func TestModUploadDir(t *testing.T) {
	cases := map[string]struct {
		dir string
		ok  bool
	}{
		"PAPER":    {"plugins", true},
		"PURPUR":   {"plugins", true},
		"FABRIC":   {"mods", true},
		"FORGE":    {"mods", true},
		"NEOFORGE": {"mods", true},
		"VANILLA":  {"", false},
		"":         {"", false},
		"BOGUS":    {"", false},
	}
	for typ, want := range cases {
		dir, ok := ModUploadDir(typ)
		if dir != want.dir || ok != want.ok {
			t.Errorf("ModUploadDir(%q) = (%q,%v), want (%q,%v)", typ, dir, ok, want.dir, want.ok)
		}
	}
}

func TestSanitizeJarName(t *testing.T) {
	good := map[string]string{
		"Foo.jar":             "Foo.jar",
		"my-plugin_1.2.3.jar": "my-plugin_1.2.3.jar",
		"WEIRD.JAR":           "WEIRD.JAR",
	}
	for in, want := range good {
		got, err := SanitizeJarName(in)
		if err != nil || got != want {
			t.Errorf("SanitizeJarName(%q) = (%q,%v), want (%q,nil)", in, got, err, want)
		}
	}
	bad := []string{"", "noext", "../escape.jar", "dir/Foo.jar", `dir\Foo.jar`, "Foo.jar\x00", "..", "."}
	for _, in := range bad {
		if _, err := SanitizeJarName(in); !errors.Is(err, ErrBadJarName) {
			t.Errorf("SanitizeJarName(%q) err = %v, want ErrBadJarName", in, err)
		}
	}
}

// A Velocity proxy supports plugins in the plugins/ directory — without this,
// the panel refuses the upload and a cracked network has nowhere to put its auth
// plugin (spec §1.3).
func TestModUploadDirVelocity(t *testing.T) {
	dir, ok := ModUploadDir("VELOCITY")
	if !ok || dir != "plugins" {
		t.Fatalf("ModUploadDir(VELOCITY) = %q, %v; want plugins, true", dir, ok)
	}
}
