package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePlainTarArchive writes an UNCOMPRESSED tar in the given header format —
// the shape a foreign host's `backup-<uuid>.tar.gz` arrived in on 2026-09-26
// (GNU tar, no gzip layer, .tar.gz name).
func writePlainTarArchive(t *testing.T, dest string, format tar.Format, entries []orderedEntry) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Format: format}
		if strings.HasSuffix(e.name, "/") {
			hdr.Typeflag, hdr.Mode, hdr.Size = tar.TypeDir, 0o755, 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

// writePlainTarMap is writeTarGzArchive's shape without the gzip layer, so a
// guard test can run the same fixture through both tar decoders.
func writePlainTarMap(t *testing.T, dest string, entries map[string]string) {
	t.Helper()
	var ordered []orderedEntry
	for name := range entries {
		if strings.HasSuffix(name, "/") {
			ordered = append(ordered, orderedEntry{name: name})
		}
	}
	for name, body := range entries {
		if !strings.HasSuffix(name, "/") {
			ordered = append(ordered, orderedEntry{name: name, body: body})
		}
	}
	writePlainTarArchive(t, dest, tar.FormatGNU, ordered)
}

// tarKinds are the two tar decoders sniffArchive routes to. Review of
// 8be5258c, I1: with only tar.gz fixtures, a plain-tar branch that dropped
// the jail or the staging caps passed the whole suite. The existing tar.gz
// guard tests stay as they are; the plain-tar twins live in this file.
var tarKinds = []struct {
	name  string
	write func(t *testing.T, dest string, entries map[string]string)
}{
	{"tar.gz", writeTarGzArchive},
	{"tar", writePlainTarMap},
}

func TestSniffArchive(t *testing.T) {
	tarHead := func(format tar.Format) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		if err := tw.WriteHeader(&tar.Header{Name: "hub2/", Typeflag: tar.TypeDir, Mode: 0o755, Format: format}); err != nil {
			t.Fatal(err)
		}
		_ = tw.Close()
		return b.Bytes()
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte("x"))
	_ = zw.Close()

	gnu, posix := tarHead(tar.FormatGNU), tarHead(tar.FormatUSTAR)
	// The fixtures must really carry the two magics this test is about, or a
	// Go default change would quietly test one format twice.
	if got := string(gnu[257:265]); got != "ustar  \x00" {
		t.Fatalf("GNU fixture magic = %q", got)
	}
	if got := string(posix[257:265]); got != "ustar\x0000" {
		t.Fatalf("POSIX fixture magic = %q", got)
	}

	cases := []struct {
		name string
		head []byte
		want archiveFormat
	}{
		{"zip", []byte("PK\x03\x04rest"), formatZip},
		{"gzip", gz.Bytes(), formatGzip},
		{"GNU tar", gnu, formatTar},
		{"POSIX tar", posix, formatTar},
		{"text", []byte("this is not an archive"), formatUnknown},
		{"empty", nil, formatUnknown},
		// "ustar" cut off mid-magic: 261 bytes reach offset 257 but not 262.
		{"truncated before the tar magic ends", gnu[:261], formatUnknown},
		{"512 zero bytes (a tar end-of-archive block alone)", make([]byte, 512), formatUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sniffArchive(bytes.NewReader(c.head)); got != c.want {
				t.Errorf("sniffArchive = %v, want %v", got, c.want)
			}
		})
	}
}

// The incident itself: a plain GNU tar named .tar.gz, extracted in place.
func TestExtractArchiveAcceptsAPlainTarNamedTarGz(t *testing.T) {
	for _, format := range []tar.Format{tar.FormatGNU, tar.FormatUSTAR} {
		t.Run(format.String(), func(t *testing.T) {
			m, dataRoot := newExtractManager(t)
			root := filepath.Join(dataRoot, "s1")
			writePlainTarArchive(t, filepath.Join(root, "backup.tar.gz"), format, []orderedEntry{
				{name: "hub2/"},
				{name: "hub2/level.dat", body: "LEVEL"},
				{name: "plugins/AuthMe/config.yml", body: "auth"},
			})

			got, err := m.ExtractArchive(context.Background(), "s1", "backup.tar.gz", "", 1<<20, 100)
			if err != nil {
				t.Fatalf("ExtractArchive: %v", err)
			}
			if got.Files != 2 {
				t.Errorf("Files = %d, want 2", got.Files)
			}
			// hub2/ (own header) and plugins/AuthMe/ (implicit; plugins/ already exists).
			if got.Dirs != 2 {
				t.Errorf("Dirs = %d, want 2", got.Dirs)
			}
			if want := int64(len("LEVEL") + len("auth")); got.Bytes != want {
				t.Errorf("Bytes = %d, want %d", got.Bytes, want)
			}
			if b, _ := os.ReadFile(filepath.Join(root, "hub2", "level.dat")); string(b) != "LEVEL" {
				t.Errorf("hub2/level.dat = %q", b)
			}
			if b, _ := os.ReadFile(filepath.Join(root, "plugins", "AuthMe", "config.yml")); string(b) != "auth" {
				t.Errorf("plugins/AuthMe/config.yml = %q", b)
			}
		})
	}
}

// Import (the /data-replacing path, and the staging half of a world import)
// sniffs through the same helper.
func TestImportArchiveAcceptsAPlainTar(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "world.tar")
	writePlainTarArchive(t, arch, tar.FormatGNU, []orderedEntry{
		{name: "world/"},
		{name: "world/level.dat", body: "LEVEL"},
	})

	if err := m.ImportArchive(context.Background(), "s1", arch); err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dataRoot, "s1", "world", "level.dat")); err != nil || string(b) != "LEVEL" {
		t.Fatalf("world/level.dat = %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1", "old.txt")); err == nil {
		t.Fatal("old content survived import (wipe semantics violated)")
	}
}

// The jail on the entries themselves, not just on dest: a tenant plants
// `plugins` as a link out of their data dir, then extracts into the server
// root an archive carrying plugins/evil.jar. dest ("") is clean, so only the
// per-entry jail (rootMkdirAllReporting / root.OpenFile) stands between that
// entry and a write outside /data as root.
func TestExtractArchiveJailsEntriesThroughAPlantedDirLink(t *testing.T) {
	for _, kind := range tarKinds {
		t.Run(kind.name, func(t *testing.T) {
			m, dataRoot := newExtractManager(t)
			root := filepath.Join(dataRoot, "s1")
			outside := t.TempDir()
			if err := os.RemoveAll(filepath.Join(root, "plugins")); err != nil {
				t.Fatal(err)
			}
			mkDirLink(t, filepath.Join(root, "plugins"), outside)
			arch := "a." + kind.name
			kind.write(t, filepath.Join(root, arch), map[string]string{"plugins/evil.jar": "pwned"})

			if _, err := m.ExtractArchive(context.Background(), "s1", arch, "", 1<<20, 100); err == nil {
				t.Fatal("want an error, got nil — an entry under a planted link must be refused, not followed")
			}
			if _, err := os.Stat(filepath.Join(outside, "evil.jar")); err == nil {
				t.Error("extraction followed the planted link and wrote outside the server's data dir")
			}
		})
	}
}

// TestExtractArchiveRefusesADestSymlinkEscape (extract_test.go), for a plain tar.
func TestExtractArchiveRefusesADestSymlinkEscapeForAPlainTar(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	outside := t.TempDir()
	mkDirLink(t, filepath.Join(dataRoot, "s1", "evil"), outside)
	writePlainTarMap(t, filepath.Join(dataRoot, "s1", "a.tar"), map[string]string{"pwned.txt": "pwned"})

	if _, err := m.ExtractArchive(context.Background(), "s1", "a.tar", "evil", 1<<20, 100); err == nil {
		t.Fatal("want an error, got nil — a symlinked/junctioned destination must be refused, not followed")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); err == nil {
		t.Error("extraction followed the link and wrote outside the server's data dir")
	}
}

// TestStagingKeepsTheUploadCaps (stagedimport_test.go), for a plain tar — and
// the entry ceiling, which that test does not cover for either format.
func TestStagingKeepsTheUploadCapsForAPlainTar(t *testing.T) {
	cases := []struct {
		name    string
		tighten func(m *Manager)
		entries map[string]string
	}{
		{"bytes", func(m *Manager) { m.extractCap = 16 }, map[string]string{"world/": "", "world/level.dat": strings.Repeat("L", 64)}},
		{"entries", func(m *Manager) { m.maxEntries = 2 }, map[string]string{"a": "1", "b": "2", "c": "3"}},
	}
	for _, kind := range tarKinds {
		for _, c := range cases {
			t.Run(kind.name+"/"+c.name, func(t *testing.T) {
				m, dataRoot := newImportManager(t)
				seedOldWorld(t, dataRoot)
				c.tighten(m)
				arch := filepath.Join(t.TempDir(), "big."+kind.name)
				kind.write(t, arch, c.entries)
				if err := m.StageArchive(context.Background(), "s1", arch); !errors.Is(err, ErrTooLarge) {
					t.Fatalf("StageArchive over the %s ceiling: %v, want ErrTooLarge", c.name, err)
				}
				assertOldWorldSurvives(t, dataRoot)
				if _, err := os.Stat(filepath.Join(dataRoot, "s1.import")); err == nil {
					t.Fatal("staging dir left behind after a refused import")
				}
			})
		}
	}
}

// No gzip layer must not mean fewer guards: the entry ceiling, the entry-type
// jail and the byte cap all live in the tar walk both paths now share.
func TestPlainTarKeepsTheUploadGuards(t *testing.T) {
	t.Run("entry ceiling", func(t *testing.T) {
		m, dataRoot := newExtractManager(t)
		writePlainTarArchive(t, filepath.Join(dataRoot, "s1", "a.tar"), tar.FormatGNU, []orderedEntry{
			{name: "a", body: "1"}, {name: "b", body: "2"}, {name: "c", body: "3"},
		})
		_, err := m.ExtractArchive(context.Background(), "s1", "a.tar", "", 1<<20, 2)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
	})
	t.Run("byte cap", func(t *testing.T) {
		m, dataRoot := newExtractManager(t)
		writePlainTarArchive(t, filepath.Join(dataRoot, "s1", "a.tar"), tar.FormatGNU, []orderedEntry{
			{name: "big", body: strings.Repeat("x", 64)},
		})
		_, err := m.ExtractArchive(context.Background(), "s1", "a.tar", "", 16, 100)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
	})
	t.Run("symlink entry", func(t *testing.T) {
		m, dataRoot := newExtractManager(t)
		arch := filepath.Join(dataRoot, "s1", "a.tar")
		f, err := os.Create(arch)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(f)
		_ = tw.WriteHeader(&tar.Header{Name: "evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Format: tar.FormatGNU})
		_ = tw.Close()
		_ = f.Close()
		_, err = m.ExtractArchive(context.Background(), "s1", "a.tar", "", 1<<20, 100)
		if !errors.Is(err, ErrBadArchive) {
			t.Fatalf("err = %v, want ErrBadArchive", err)
		}
		if _, lerr := os.Lstat(filepath.Join(dataRoot, "s1", "evil")); lerr == nil {
			t.Fatal("symlink entry was written")
		}
	})
	t.Run("unknown format names tar as accepted", func(t *testing.T) {
		m, dataRoot := newExtractManager(t)
		if err := os.WriteFile(filepath.Join(dataRoot, "s1", "notes.tar.gz"), []byte("this is not an archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := m.ExtractArchive(context.Background(), "s1", "notes.tar.gz", "", 1<<20, 100)
		if !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "expected zip, tar.gz or tar") {
			t.Fatalf("err = %v, want ErrBadArchive naming zip, tar.gz or tar", err)
		}
	})
}
