package backup

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedSizedWorld writes a server directory holding size bytes of data.
func seedSizedWorld(t *testing.T, dataRoot, id string, size int) {
	t.Helper()
	dir := filepath.Join(dataRoot, id, "world", "region")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "r.0.0.mca"), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// freeMB is a DiskGuard.FreeMB that reports a fixed amount, and counts calls.
func freeMB(mb int64, calls *int) func(string) (int64, error) {
	return func(string) (int64, error) {
		if calls != nil {
			*calls++
		}
		return mb, nil
	}
}

func onlyPartsOrNothing(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("left in %s: %s — a refused backup must write nothing", dir, e.Name())
	}
}

// The eu-2 case: the data does not fit in what is free above the floor. The
// backup is refused before a byte is written — no .part filling the disk.
func TestCreateFileRefusedWhenTheDataDoesNotFit(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	seedSizedWorld(t, dataRoot, "s1", 3<<20) // 3 MB of world
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 3)
	m.SetDiskGuard(DiskGuard{MinFreeMB: 2, FreeMB: freeMB(4, nil)}) // 4 free, 2 must stay: 2 for a 3 MB world

	_, err := m.CreateFile(context.Background(), "s1")
	if !errors.Is(err, ErrLowDisk) {
		t.Fatalf("err = %v, want ErrLowDisk", err)
	}
	if !strings.Contains(err.Error(), "the archive of s1") {
		t.Errorf("refusal %q does not name the server", err)
	}
	onlyPartsOrNothing(t, filepath.Join(backupRoot, "s1"))
}

func TestCreateFileGoesAheadWhenTheDataFits(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	seedSizedWorld(t, dataRoot, "s1", 1<<20)
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 3)
	calls := 0
	m.SetDiskGuard(DiskGuard{MinFreeMB: 2, FreeMB: freeMB(4, &calls)}) // 1 MB world, 2 MB above the floor

	b, err := m.CreateFile(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.Path); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("FreeMB called %d times, want 1", calls)
	}
	if m.reserved.bytes != 0 {
		t.Errorf("reservation left after the backup: %d bytes", m.reserved.bytes)
	}
}

// Off by default and with MinFreeMB <= 0 (minFreeDiskMb: -1); a FreeMB error
// lets the write go ahead, like the start-time low-disk gate.
func TestDiskGuardOffAndFailOpen(t *testing.T) {
	for name, g := range map[string]DiskGuard{
		"zero":         {},
		"floor off":    {MinFreeMB: -1, FreeMB: freeMB(0, nil)},
		"statfs fails": {MinFreeMB: 2, FreeMB: func(string) (int64, error) { return 0, errors.New("statfs: boom") }},
	} {
		dataRoot, backupRoot := t.TempDir(), t.TempDir()
		seedSizedWorld(t, dataRoot, "s1", 1<<20)
		m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 3)
		m.SetDiskGuard(g)
		if _, err := m.CreateFile(context.Background(), "s1"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Two writers that each fit alone do not both get through: statfs does not
// see what an archive in progress is still going to write (2026-10-16: a move
// snapshot and a restore together). The room comes back when the first ends.
func TestReservationsAddUp(t *testing.T) {
	m := New(t.TempDir(), t.TempDir(), &memStore{rows: map[string]Backup{}}, 3)
	m.SetDiskGuard(DiskGuard{MinFreeMB: 2, FreeMB: freeMB(10, nil)})

	release, err := m.reserveDisk(m.backupRoot, 5<<20, 2, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.reserveDisk(m.backupRoot, 5<<20, 2, "second"); !errors.Is(err, ErrLowDisk) {
		t.Fatalf("second while the first runs: %v, want ErrLowDisk", err)
	}
	release()
	release() // idempotent: a second call must not free room twice
	if m.reserved.bytes != 0 {
		t.Fatalf("reserved = %d after release, want 0", m.reserved.bytes)
	}
	second, err := m.reserveDisk(m.backupRoot, 5<<20, 2, "second")
	if err != nil {
		t.Fatalf("second after the first ended: %v", err)
	}
	second()
}

// A move's transfer snapshot (kind "") still goes ahead below the node's floor,
// down to transferFloorMB: moving servers off is how a full node is emptied
// (eu-2 had 1.2 GB free against 2048). A backup of any kind does not.
func TestTransferSnapshotKeepsALowerFloor(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	seedSizedWorld(t, dataRoot, "s1", 1<<20)
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 3)
	m.SetDiskGuard(DiskGuard{MinFreeMB: 2048, FreeMB: freeMB(1200, nil)})

	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); !errors.Is(err, ErrLowDisk) {
		t.Fatalf("daily backup at 1200 MB free, floor 2048: %v, want ErrLowDisk", err)
	}
	if _, err := m.CreateFile(context.Background(), "s1"); err != nil {
		t.Fatalf("transfer snapshot at 1200 MB free: %v, want it to go ahead (floor %d)", err, transferFloorMB)
	}
	m.SetDiskGuard(DiskGuard{MinFreeMB: 2048, FreeMB: freeMB(transferFloorMB, nil)})
	if _, err := m.CreateFile(context.Background(), "s1"); !errors.Is(err, ErrLowDisk) {
		t.Fatalf("transfer snapshot at the transfer floor: %v, want ErrLowDisk", err)
	}
}

// The restore's estimate is the archive grown by restoreRatio, not the archive
// alone: restored onto a fresh, small world, a 34 GB archive of a 43 GB world
// writes 43 GB.
func TestRestoreEstimateCoversTheExtractedWorld(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	dir := filepath.Join(dataRoot, "s1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	world := make([]byte, 10<<20) // incompressible: the archive is ~10 MB
	if _, err := rand.Read(world); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "r.0.0.mca"), world, 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 3)
	b, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "r.0.0.mca"), []byte("fresh"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 13 MB free, 1 must stay: 12 is room for the 10 MB archive, not for 1.3×.
	m.SetDiskGuard(DiskGuard{MinFreeMB: 1, FreeMB: freeMB(13, nil)})
	if err := m.Restore(ctx, "s1", b.ID); !errors.Is(err, ErrLowDisk) {
		t.Fatalf("err = %v, want ErrLowDisk", err)
	}
	m.SetDiskGuard(DiskGuard{MinFreeMB: 1, FreeMB: freeMB(16, nil)})
	if err := m.Restore(ctx, "s1", b.ID); err != nil {
		t.Fatalf("with room for 1.3× the archive: %v", err)
	}
}

// A restore extracts a full copy next to the world it replaces. Refused for
// lack of room, it leaves the world as it was and no staging directory.
func TestRestoreRefusedWhenTheCopyDoesNotFit(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	seedSizedWorld(t, dataRoot, "s1", 3<<20)
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 3)
	b, err := m.Create(ctx, "s1") // unguarded: the archive exists
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dataRoot, "s1", "marker.txt")
	if err := os.WriteFile(marker, []byte("current world"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.SetDiskGuard(DiskGuard{MinFreeMB: 2, FreeMB: freeMB(4, nil)}) // 2 MB above the floor, 3 MB world

	if err := m.Restore(ctx, "s1", b.ID); !errors.Is(err, ErrLowDisk) {
		t.Fatalf("err = %v, want ErrLowDisk", err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "current world" {
		t.Fatalf("world changed by a refused restore: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1.restore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging dir left by a refused restore: %v", err)
	}
	if m.reserved.bytes != 0 {
		t.Errorf("reservation left after the refusal: %d bytes", m.reserved.bytes)
	}
}
