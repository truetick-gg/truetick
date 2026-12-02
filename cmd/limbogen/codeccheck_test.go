package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCodecCheckClasspath: the classpath is the unpacked server jar plus every
// library jar the bundler unpacked next to it (nested, maven-style), and
// nothing else in the work dir.
func TestCodecCheckClasspath(t *testing.T) {
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "versions", "26.3", "server-26.3.jar"))
	touch(t, filepath.Join(dir, "libraries", "io", "netty", "netty-buffer", "4.2.7", "netty-buffer-4.2.7.jar"))
	touch(t, filepath.Join(dir, "libraries", "com", "mojang", "datafixerupper", "9.0.19", "datafixerupper-9.0.19.jar"))
	touch(t, filepath.Join(dir, "server.jar"))                           // the bundler itself: not on the classpath
	touch(t, filepath.Join(dir, "generated", "reports", "packets.json")) // not a jar

	cp, err := codecCheckClasspath(dir)
	if err != nil {
		t.Fatalf("codecCheckClasspath: %v", err)
	}
	if len(cp) != 3 {
		t.Fatalf("classpath has %d entries, want 3: %v", len(cp), cp)
	}
	if !strings.HasSuffix(filepath.ToSlash(cp[0]), "versions/26.3/server-26.3.jar") {
		t.Fatalf("server jar must come first, got %v", cp)
	}
	for _, e := range cp {
		if filepath.Base(e) == "server.jar" {
			t.Fatalf("the bundler jar must not be on the classpath: %v", cp)
		}
	}
}

// TestCodecCheckClasspathNeedsUnpackedJar: without the unpacked server jar
// (the data generator never ran there) there is nothing to check against.
func TestCodecCheckClasspathNeedsUnpackedJar(t *testing.T) {
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "libraries", "a", "b.jar"))
	if _, err := codecCheckClasspath(dir); err == nil {
		t.Fatal("a work dir without versions/*/*.jar must be an error")
	}
}

// TestJavaArgfileQuotesAndSlashes: in a java @argfile a backslash inside quotes
// is an escape, so Windows paths must be written with forward slashes, and the
// whole classpath must be one quoted argument (paths may contain spaces).
func TestJavaArgfileQuotesAndSlashes(t *testing.T) {
	got := javaClasspathArgfile([]string{`C:\Users\a b\x.jar`, `C:\lib\y.jar`})
	want := "-cp\n\"C:/Users/a b/x.jar" + string(os.PathListSeparator) + "C:/lib/y.jar\"\n"
	if got != want {
		t.Fatalf("argfile = %q, want %q", got, want)
	}
}

// TestCodecCheckRefusesObfuscatedJars: the harness names Mojang's classes, so
// it can only run against the unobfuscated jars Mojang ships from 26.1 (775)
// on — every protocol limbogen takes from the vanilla report.
func TestCodecCheckRefusesObfuscatedJars(t *testing.T) {
	if err := codecCheckable(774); err == nil {
		t.Fatal("774 (1.21.11, obfuscated jar) must be refused")
	}
	if err := codecCheckable(777); err != nil {
		t.Fatalf("777 must be checkable: %v", err)
	}
	if err := codecCheckable(999); err == nil {
		t.Fatal("a protocol missing from versionTable must be refused")
	}
}
