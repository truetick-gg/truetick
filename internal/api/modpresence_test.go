package api

import (
	"context"
	"os"
	"path"
	"testing"

	"mchost/internal/cluster"
	"mchost/internal/store"
)

// presenceRouter answers only the two calls modsMissingOnDisk makes. files maps
// a path to its contents; present maps a path to whether it is a directory
// (true) or a regular file (false) — both count as "an entry exists there",
// but only a non-directory entry counts as the jar being present.
//
// readFileCalls / listFilesCalls record every call the code under test makes,
// so a test can assert the COST shape (manifest read at most once, one
// listing per distinct parent directory, never once per row) and not just the
// verdict — nothing else would fail if a future edit read the manifest
// unconditionally or re-listed a directory for every row in it.
type presenceRouter struct {
	fakeRouter // the package's existing no-op router, embedded for the rest
	files      map[string]string
	present    map[string]bool // path -> isDir

	readFileCalls  int
	listFilesCalls []string // dir argument of every ListFiles call, in order
}

func (r *presenceRouter) ReadFile(_ context.Context, _, path string) ([]byte, bool, error) {
	r.readFileCalls++
	body, ok := r.files[path]
	if !ok {
		return nil, false, os.ErrNotExist
	}
	return []byte(body), false, nil
}

func (r *presenceRouter) ListFiles(_ context.Context, _, dir string) ([]cluster.FileEntry, error) {
	r.listFilesCalls = append(r.listFilesCalls, dir)
	var out []cluster.FileEntry
	for p, isDir := range r.present {
		if path.Dir(p) == dir {
			out = append(out, cluster.FileEntry{Name: path.Base(p), IsDir: isDir})
		}
	}
	return out, nil
}

// presenceSvc also returns the router so a test can inspect its call counts
// after invoking modsMissingOnDisk. present maps a path to isDir; pass a
// plain map[string]bool of path->true (file) via presentFiles for the common
// case where nothing under test is a directory.
func presenceSvc(t *testing.T, files map[string]string, present map[string]bool) (*Service, *presenceRouter) {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11"}}}
	r := &presenceRouter{files: files, present: present}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, r)
	return svc, r
}

// Matching a row to a jar FILENAME is impossible: itzg's .modrinth-manifest.json
// carries files[] and projects[] as unaligned arrays (files[0] is
// ClickVillagers-paper-1.6.3.jar while projects[0] is 1u6JkXh5, WorldEdit,
// whose jar is seventeenth). Set membership over projects[] is exact and needs
// no mapping at all.
func TestModsMissingOnDiskUsesProjectIDSetsNotFilenames(t *testing.T) {
	manifest := `{"files":["plugins/Chunky-Bukkit-1.4.40.jar"],"projects":["chunky"]}`
	svc, _ := presenceSvc(t, map[string]string{".modrinth-manifest.json": manifest}, nil)

	missing := svc.modsMissingOnDisk(context.Background(), "s1", []store.ServerMod{
		{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
		{Source: "modrinth", ProjectID: "ghost", InstallState: store.ModStateOK},
	})
	if missing["modrinth|chunky"] {
		t.Error("chunky is in projects[] — present")
	}
	if !missing["modrinth|ghost"] {
		t.Error("ghost is not in projects[] — missing")
	}
}

// For an upload the check is exact without any manifest: project_id IS the path
// RemoveServerMod deletes. 292 upload rows across 14 servers on 2026-08-23 —
// more than the catalog rail — and DB/disk drift there was already observed on
// `play` (rows for AuthMe and InteractiveChat whose files were gone).
func TestModsMissingOnDiskStatsUploadPathsDirectly(t *testing.T) {
	svc, _ := presenceSvc(t, map[string]string{}, map[string]bool{"plugins/here.jar": false})

	missing := svc.modsMissingOnDisk(context.Background(), "s1", []store.ServerMod{
		{Source: "upload", ProjectID: "plugins/here.jar"},
		{Source: "upload", ProjectID: "plugins/gone.jar"},
	})
	if missing["upload|plugins/here.jar"] {
		t.Error("here.jar exists")
	}
	if !missing["upload|plugins/gone.jar"] {
		t.Error("gone.jar does not")
	}
}

// An unreadable manifest is not evidence of absence. A server that has never
// started has no manifest at all, and flagging its whole list as "not
// installed" would be a fabricated claim on every fresh server.
func TestModsMissingOnDiskSaysNothingWhenTheManifestIsUnreadable(t *testing.T) {
	svc, _ := presenceSvc(t, nil, nil)

	missing := svc.modsMissingOnDisk(context.Background(), "s1", []store.ServerMod{
		{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
	})
	if len(missing) != 0 {
		t.Fatalf("no manifest must mean no claim, got %+v", missing)
	}
}

// CurseForge rows must never be judged against .modrinth-manifest.json:
// projects[] holds only Modrinth ids, so a CF project id can never appear
// there — testing membership against it would flag every working CurseForge
// install as absent. The fix (review round 2, fix round 2): CurseForge gets
// no claim at all, deliberately, while a Modrinth row in the SAME call is
// still judged normally against the SAME manifest.
func TestModsMissingOnDiskLeavesCurseForgeUnjudged(t *testing.T) {
	manifest := `{"files":["plugins/Chunky-Bukkit-1.4.40.jar"],"projects":["chunky"]}`
	svc, _ := presenceSvc(t, map[string]string{".modrinth-manifest.json": manifest}, nil)

	missing := svc.modsMissingOnDisk(context.Background(), "s1", []store.ServerMod{
		{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
		{Source: "modrinth", ProjectID: "ghost", InstallState: store.ModStateOK},
		{Source: "curseforge", ProjectID: "238222", InstallState: store.ModStateOK},
	})
	if missing["curseforge|238222"] {
		t.Error("curseforge rows must get no claim, not a false positive")
	}
	if _, judged := missing["curseforge|238222"]; judged {
		t.Error("curseforge key must not appear in the result map at all")
	}
	if missing["modrinth|chunky"] {
		t.Error("chunky is in projects[] — present")
	}
	if !missing["modrinth|ghost"] {
		t.Error("ghost is not in projects[] — missing, and CF's presence must not suppress this")
	}
}

// Cost shape: an all-upload mod list must never read the Modrinth manifest at
// all — there is nothing in it that could answer an upload row, so touching
// it would be a wasted RouterPort call on every panel load for the (larger,
// per the brief) upload-only population.
func TestModsMissingOnDiskSkipsManifestReadWhenAllUploads(t *testing.T) {
	svc, r := presenceSvc(t, map[string]string{}, map[string]bool{"plugins/here.jar": false})

	svc.modsMissingOnDisk(context.Background(), "s1", []store.ServerMod{
		{Source: "upload", ProjectID: "plugins/here.jar"},
		{Source: "upload", ProjectID: "plugins/gone.jar"},
	})
	if r.readFileCalls != 0 {
		t.Errorf("readFileCalls = %d, want 0 — no modrinth row means no reason to read the manifest", r.readFileCalls)
	}
}

// Cost shape: many upload rows sharing a parent directory must produce ONE
// ListFiles call for that directory, not one per row.
func TestModsMissingOnDiskListsEachParentDirOnce(t *testing.T) {
	svc, r := presenceSvc(t, map[string]string{}, map[string]bool{
		"plugins/a.jar": false,
		"plugins/b.jar": false,
	})

	svc.modsMissingOnDisk(context.Background(), "s1", []store.ServerMod{
		{Source: "upload", ProjectID: "plugins/a.jar"},
		{Source: "upload", ProjectID: "plugins/b.jar"},
		{Source: "upload", ProjectID: "plugins/c.jar"},
	})
	if len(r.listFilesCalls) != 1 {
		t.Fatalf("listFilesCalls = %v, want exactly one call for the shared parent %q", r.listFilesCalls, "plugins")
	}
	if r.listFilesCalls[0] != "plugins" {
		t.Errorf("listed dir = %q, want %q", r.listFilesCalls[0], "plugins")
	}
}

// A directory sharing the expected jar's name must not read as the jar being
// present — matching the entry NAME alone would let a directory shadow a
// missing file.
func TestModsMissingOnDiskUploadDirectoryIsNotAFile(t *testing.T) {
	svc, _ := presenceSvc(t, map[string]string{}, map[string]bool{"plugins/here.jar": true})

	missing := svc.modsMissingOnDisk(context.Background(), "s1", []store.ServerMod{
		{Source: "upload", ProjectID: "plugins/here.jar"},
	})
	if !missing["upload|plugins/here.jar"] {
		t.Error("a directory named like the jar is not the jar — must be reported missing")
	}
}
