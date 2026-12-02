package provision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/levelnbt"
	"mchost/internal/store"
)

// seedWorld writes a real level.dat fixture into dataDir/<world>/level.dat.
func seedWorld(t *testing.T, dataDir, world string, hardcore bool) string {
	t.Helper()
	name := "level-hardcore-off.dat"
	if hardcore {
		name = "level-hardcore-generated-on.dat"
	}
	src, err := os.ReadFile(filepath.Join("..", "levelnbt", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	dir := filepath.Join(dataDir, world)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "level.dat")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readHardcore(t *testing.T, path string) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	on, found, err := levelnbt.Hardcore(b)
	if err != nil || !found {
		t.Fatalf("%s: found=%v err=%v", path, found, err)
	}
	return on
}

func TestApplyHardcoreFlagPatchesWorldAndDimensions(t *testing.T) {
	dataDir := t.TempDir()
	main := seedWorld(t, dataDir, "world", false)
	nether := seedWorld(t, dataDir, "world_nether", false)
	end := seedWorld(t, dataDir, "world_the_end", false)

	srv := store.Server{ID: "s1", Properties: map[string]string{"hardcore": "true"}}
	applyHardcoreFlag(srv, dataDir)

	for _, p := range []string{main, nether, end} {
		if !readHardcore(t, p) {
			t.Fatalf("%s: hardcore not applied", p)
		}
	}
	// Копия «до патча» лежит рядом и всё ещё не хардкорная.
	if readHardcore(t, main+"_mchost.bak") {
		t.Fatal("backup carries the patched flag, so it is no rollback at all")
	}
}

func TestApplyHardcoreFlagFollowsLevelName(t *testing.T) {
	dataDir := t.TempDir()
	smp := seedWorld(t, dataDir, "smp", false)
	other := seedWorld(t, dataDir, "world", false)

	srv := store.Server{ID: "s1", Properties: map[string]string{"hardcore": "true", "level-name": "smp"}}
	applyHardcoreFlag(srv, dataDir)

	if !readHardcore(t, smp) {
		t.Fatal("active world (level-name=smp) not patched")
	}
	if readHardcore(t, other) {
		t.Fatal("patched a world the server will not even load")
	}
}

func TestApplyHardcoreFlagLeavesUnsetPropertyAlone(t *testing.T) {
	dataDir := t.TempDir()
	main := seedWorld(t, dataDir, "world", false)
	before, _ := os.ReadFile(main)

	applyHardcoreFlag(store.Server{ID: "s1"}, dataDir)

	after, _ := os.ReadFile(main)
	if string(before) != string(after) {
		t.Fatal("touched the world although the owner never set hardcore")
	}
	if _, err := os.Stat(main + "_mchost.bak"); err == nil {
		t.Fatal("wrote a backup for a no-op run")
	}
}

func TestApplyHardcoreFlagIsIdempotent(t *testing.T) {
	dataDir := t.TempDir()
	main := seedWorld(t, dataDir, "world", true)
	before, _ := os.Stat(main)

	srv := store.Server{ID: "s1", Properties: map[string]string{"hardcore": "true"}}
	applyHardcoreFlag(srv, dataDir)

	after, _ := os.Stat(main)
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("rewrote level.dat although the flag already matched")
	}
}

func TestApplyHardcoreFlagSurvivesBrokenInput(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "world")
	os.MkdirAll(dir, 0o755)
	broken := filepath.Join(dir, "level.dat")
	os.WriteFile(broken, []byte("this is not a level"), 0o600)

	srv := store.Server{ID: "s1", Properties: map[string]string{"hardcore": "true"}}
	applyHardcoreFlag(srv, dataDir) // не паникует, не роняет старт

	b, _ := os.ReadFile(broken)
	if string(b) != "this is not a level" {
		t.Fatal("mangled a file it could not parse")
	}
}

// level-name приходит из properties, а serverprops.Validate для KindText
// проверяет только длину и переводы строк — путь с ".." прошёл бы валидацию.
// Патч обязан отказаться, а не писать за пределы data-dir.
func TestApplyHardcoreFlagRefusesPathLikeLevelName(t *testing.T) {
	dataDir := t.TempDir()
	outside := filepath.Join(dataDir, "..", "escaped")
	os.MkdirAll(outside, 0o755)
	victim := filepath.Join(outside, "level.dat")
	src, _ := os.ReadFile(filepath.Join("..", "levelnbt", "testdata", "level-hardcore-off.dat"))
	os.WriteFile(victim, src, 0o600)

	srv := store.Server{ID: "s1", Properties: map[string]string{"hardcore": "true", "level-name": "../escaped"}}
	applyHardcoreFlag(srv, dataDir)

	if readHardcore(t, victim) {
		t.Fatal("wrote outside the server's data dir")
	}
}

// The write goes through a temp file + rename, and rename replaces the inode —
// so the new file is owned by whoever runs the control-plane/agent (root in our
// containers), not by the game container's uid. That silently strips the game
// server of write access to its own level.dat: the container exits 1 on the
// next autosave, unable to write the world (class incident 2026-07-20, elmsmp).
// patchLevelHardcore must therefore hand both the replacement file and the
// backup back to the original owner before the rename.
func TestPatchLevelHardcoreChownsToGameUid(t *testing.T) {
	dataDir := t.TempDir()
	path := seedWorld(t, dataDir, "world", false)

	// The game container runs as uid/gid 1000; the writer runs as root.
	// The patch takes its target owner from the data dir.
	calls := fakeOwnership(t, map[string][2]int{dataDir: {1000, 1000}}, nil)

	if err := patchLevelHardcore(path, dataDir, true); err != nil {
		t.Fatal(err)
	}

	if len(*calls) < 2 {
		t.Fatalf("want at least two chowns (temp file + backup), got %d: %+v", len(*calls), *calls)
	}

	// chown must land on paths before they become the live level.dat:
	// we expect chowns on the temp file and the backup.
	var tempChown, backupChown *chownCall
	for i := range *calls {
		c := &(*calls)[i]
		if strings.HasSuffix(c.path, ".tmp") {
			tempChown = c
		} else if strings.HasSuffix(c.path, "_mchost.bak") {
			backupChown = c
		}
	}

	if tempChown == nil {
		t.Errorf("no chown on the temp file before rename; calls: %+v", *calls)
	} else if tempChown.path == path {
		t.Errorf("temp chown targeted the live path %q — it must target the temp file before the rename", tempChown.path)
	} else if !strings.HasPrefix(tempChown.path, path) {
		t.Errorf("temp chown path %q is not in the same dir as %q", tempChown.path, path)
	} else if tempChown.uid != 1000 || tempChown.gid != 1000 {
		t.Errorf("temp chown to %d:%d, want 1000:1000 (the owner of the file being replaced)", tempChown.uid, tempChown.gid)
	}

	if backupChown == nil {
		t.Errorf("no chown on the _mchost.bak backup; calls: %+v", *calls)
	} else if backupChown.uid != 1000 || backupChown.gid != 1000 {
		t.Errorf("backup chown to %d:%d, want 1000:1000 (the owner of the file being backed up)", backupChown.uid, backupChown.gid)
	}
}

// level.dat is customer-writable (SFTP + the file manager), so an oversized
// file is attacker-chosen, not just a huge world. patchLevelHardcore must
// refuse it via os.Stat BEFORE os.ReadFile pulls the whole thing into the
// agent process's memory — and must not touch the file at all: no backup, no
// temp file, and the caller (applyHardcoreFlag) just logs and moves on.
//
// Asserts errors.Is(err, levelnbt.ErrLevelTooLarge), not just err != nil: the
// all-zero fixture used here is ALSO not valid NBT, so with NEITHER cap in
// place (this guard AND levelnbt.decode()'s own) patchLevelHardcore would
// still return a non-nil error — the parser's "root tag is 0, want compound"
// — which would let a bare err != nil check pass with zero size protection
// anywhere in the call chain. errors.Is rules that out.
//
// What this test still cannot prove: whether THIS os.Stat guard is what
// caught it, versus levelnbt.SetHardcore -> decode() catching the same
// oversized byte slice on its own after a full os.ReadFile. Both paths wrap
// the identical sentinel at this file size (16 MiB + 1, deliberately kept
// small enough to write/read in a fast unit test), so they are
// indistinguishable from here. Telling them apart would need either a
// multi-GB fixture (unsafe to write in a unit test) or intercepting
// os.ReadFile via dependency injection — disproportionate for what the guard
// buys (avoiding one full read of an oversized file before the sentinel
// check that already exists one layer down). The guard exists in the code
// for the memory-safety reason given above; this test proves the size cap
// exists somewhere in the call chain, not which layer of it fired.
func TestPatchLevelHardcoreSkipsOversizedFile(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "world")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "level.dat")
	oversized := make([]byte, levelnbt.MaxLevelDatBytes+1)
	if err := os.WriteFile(path, oversized, 0o600); err != nil {
		t.Fatal(err)
	}

	err := patchLevelHardcore(path, dataDir, true)
	if !errors.Is(err, levelnbt.ErrLevelTooLarge) {
		t.Fatalf("want ErrLevelTooLarge for a level.dat above the size cap, got %v", err)
	}

	if _, statErr := os.Stat(path + "_mchost.bak"); statErr == nil {
		t.Fatal("wrote a backup for a file the size guard should have rejected before reading it")
	}
	// Any *.tmp, not just path+".tmp": the jail names its temp files
	// unpredictably (level.dat.mchost-<random>.tmp), so a fixed-name Stat
	// would pass whether or not one was left behind.
	if statErr := jailTempLeftover(dir); statErr != nil {
		t.Fatal("wrote a temp file for a file the size guard should have rejected before reading it")
	}
}

// Renaming a file we could not hand back to its owner is exactly the bug, so a
// failed chown must abandon the write rather than publish a root-owned file:
// the old content stays, no temp file is left behind, and the caller gets an
// error instead of the breakage surfacing days later as a container that will
// not boot.
func TestPatchLevelHardcoreAbortsWhenChownFails(t *testing.T) {
	dataDir := t.TempDir()
	path := seedWorld(t, dataDir, "world", false)
	orig, _ := os.ReadFile(path)

	// The patch takes its target owner from the data dir.
	fakeOwnership(t, map[string][2]int{dataDir: {1000, 1000}}, errors.New("operation not permitted"))

	err := patchLevelHardcore(path, dataDir, true)
	if err == nil {
		t.Fatal("want an error when the replacement file cannot be chowned back")
	}

	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != string(orig) {
		t.Errorf("original content was replaced despite the failed chown")
	}

	dir, _ := os.Open(filepath.Join(dataDir, "world"))
	entries, readErr := dir.Readdirnames(-1)
	dir.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, e := range entries {
		if e == "level.dat" {
			// OK, the original
			continue
		}
		if strings.HasSuffix(e, ".tmp") || strings.HasSuffix(e, "_mchost.bak") {
			t.Errorf("leftover file after aborted write: %s", e)
		}
	}
}

// The pre-jail patch wrote through the PREDICTABLE temp name level.dat.tmp:
// whatever sat at that name — a tenant's own file, or on Linux a symlink planted
// to steer the write out of the data dir (TestJailHardcoreRefusesSymlinkEscapes)
// — was overwritten and then renamed over level.dat. The jail's temp name is
// unpredictable, so an entry already at level.dat.tmp is not ours and must be
// left byte-for-byte alone while the world still gets patched.
func TestPatchLevelHardcoreLeavesAPlantedPredictableTempAlone(t *testing.T) {
	dataDir := t.TempDir()
	path := seedWorld(t, dataDir, "world", false)
	planted := path + ".tmp"
	if err := os.WriteFile(planted, []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := patchLevelHardcore(path, dataDir, true); err != nil {
		t.Fatalf("patchLevelHardcore: %v", err)
	}
	if !readHardcore(t, path) {
		t.Fatal("level.dat was not patched")
	}
	if b, err := os.ReadFile(planted); err != nil || string(b) != "not ours" {
		t.Fatalf("the patch wrote through the predictable temp name: err=%v content=%q", err, b)
	}
}
