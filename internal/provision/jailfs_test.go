package provision

import (
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/levelnbt"
)

// The default jailed-read cap (maxJailReadBytes, 1 MiB) fits server.properties
// and the install manifests, but not every file the jail will serve: B02 routes
// hardcore's level.dat read through it, and level.dat's own cap is
// levelnbt.MaxLevelDatBytes (16 MiB). Reading it with readFile would reject a
// legitimate 1-16 MiB level.dat, and hardcore patching would then be skipped
// with only a log line. readFileMax takes the cap per call; readFile keeps the
// 1 MiB default.
func TestJailReadFileMaxHonoursPerCallCap(t *testing.T) {
	dataDir := t.TempDir()
	rel := filepath.Join("world", "level.dat")
	if err := os.MkdirAll(filepath.Join(dataDir, "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	size := int64(maxJailReadBytes + 1<<20) // 2 MiB: over the default cap, under level.dat's
	f, err := os.Create(filepath.Join(dataDir, rel))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := openJail(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()

	if _, err := j.readFile(rel); err == nil {
		t.Fatal("readFile read a file over its default 1 MiB cap")
	}
	b, err := j.readFileMax(rel, levelnbt.MaxLevelDatBytes)
	if err != nil {
		t.Fatalf("readFileMax with level.dat's cap refused a %d-byte file: %v", size, err)
	}
	if int64(len(b)) != size {
		t.Fatalf("readFileMax returned %d bytes, want %d", len(b), size)
	}
	if _, err := j.readFileMax(rel, size-1); err == nil {
		t.Fatal("readFileMax read a file over the cap it was given")
	}
}
