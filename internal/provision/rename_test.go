package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

func renameFixture(t *testing.T) (*Provisioner, lifecycle.Engine, string, string) {
	t.Helper()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25700, 25799), Config{DataRoot: dataRoot, BackupRoot: backupRoot}, nil)
	if err := eng.Create(context.Background(), lifecycle.ContainerSpec{Name: "mc_maple"}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(dataRoot, "maple", "world"), filepath.Join(backupRoot, "maple")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "maple", "world", "level.dat"), []byte("w"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p, eng, dataRoot, backupRoot
}

type renameEngine interface {
	lifecycle.Engine
	Renames() []string
	Removed(string) bool
}

func TestProvisionerRenameMovesEverythingAndRecreatesNothing(t *testing.T) {
	p, eng, dataRoot, backupRoot := renameFixture(t)
	fe := eng.(renameEngine)
	if err := p.Rename(context.Background(), "maple", "quince"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got := fe.Renames(); len(got) != 1 || got[0] != "mc_maple->mc_quince" {
		t.Fatalf("container renames = %v", got)
	}
	if fe.Removed("mc_maple") {
		t.Fatal("the container was removed — a missing mc_<id> sends reconcile to Reprovision on a fresh port")
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "quince", "world", "level.dat")); err != nil {
		t.Fatalf("world did not move: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "maple")); !os.IsNotExist(err) {
		t.Fatalf("old data dir still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupRoot, "quince")); err != nil {
		t.Fatalf("backup dir did not move: %v", err)
	}
}

func TestProvisionerRenameIsIdempotentAndReversible(t *testing.T) {
	p, _, dataRoot, _ := renameFixture(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := p.Rename(ctx, "maple", "quince"); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	if err := p.Rename(ctx, "quince", "maple"); err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
		t.Fatalf("reverse did not restore the world: %v", err)
	}
}

// TestProvisionerRenameResumesFromAPartialStateAndReverses covers the
// "container renamed, dirs not yet moved" partial state directly (fix round
// 1's minors): Rename must resume and complete it, and from the now fully
// renamed state, the reverse call must restore the container name AND both
// dirs — not just the data dir, which a container-name bug could hide.
func TestProvisionerRenameResumesFromAPartialStateAndReverses(t *testing.T) {
	ctx := context.Background()
	p, eng, dataRoot, backupRoot := renameFixture(t)
	fe := eng.(renameEngine)

	// Simulate a crash between the container step and the dir steps: only
	// docker rename landed.
	if err := eng.Rename(ctx, "mc_maple", "mc_quince"); err != nil {
		t.Fatal(err)
	}

	if err := p.Rename(ctx, "maple", "quince"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if st, _ := eng.Status(ctx, "mc_quince"); st != lifecycle.ContainerStopped {
		t.Fatalf("mc_quince status = %v, want stopped", st)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "quince", "world", "level.dat")); err != nil {
		t.Fatalf("resume did not finish moving the data dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupRoot, "quince")); err != nil {
		t.Fatalf("resume did not finish moving the backup dir: %v", err)
	}

	if err := p.Rename(ctx, "quince", "maple"); err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if st, _ := eng.Status(ctx, "mc_maple"); st != lifecycle.ContainerStopped {
		t.Fatalf("mc_maple status = %v, want stopped", st)
	}
	if st, _ := eng.Status(ctx, "mc_quince"); st != lifecycle.ContainerMissing {
		t.Fatalf("mc_quince status = %v, want missing", st)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
		t.Fatalf("reverse did not restore the data dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupRoot, "maple")); err != nil {
		t.Fatalf("reverse did not restore the backup dir: %v", err)
	}
	if got := fe.Renames(); len(got) != 2 || got[0] != "mc_maple->mc_quince" || got[1] != "mc_quince->mc_maple" {
		t.Fatalf("container renames = %v", got)
	}
}

func TestProvisionerRenameRefuses(t *testing.T) {
	ctx := context.Background()
	t.Run("running", func(t *testing.T) {
		p, eng, dataRoot, _ := renameFixture(t)
		fe := eng.(renameEngine)
		if err := eng.Start(ctx, "mc_maple"); err != nil {
			t.Fatal(err)
		}
		if err := p.Rename(ctx, "maple", "quince"); !errors.Is(err, ErrRenameRunning) {
			t.Fatalf("err = %v, want ErrRenameRunning", err)
		}
		if got := fe.Renames(); len(got) != 0 {
			t.Fatalf("container renames = %v, want none", got)
		}
		if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
			t.Fatalf("old world moved despite the refusal: %v", err)
		}
	})
	// I2: a running container under the NEW name refuses too — the state a
	// resumed rename could find (container already renamed and started,
	// data still under the old id).
	t.Run("running under the new name mid-resume", func(t *testing.T) {
		p, eng, dataRoot, _ := renameFixture(t)
		fe := eng.(renameEngine)
		if err := eng.Rename(ctx, "mc_maple", "mc_quince"); err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(ctx, "mc_quince"); err != nil {
			t.Fatal(err)
		}
		if err := p.Rename(ctx, "maple", "quince"); !errors.Is(err, ErrRenameRunning) {
			t.Fatalf("err = %v, want ErrRenameRunning", err)
		}
		// Only the setup's own container rename is on record — Rename itself
		// must not have touched anything.
		if got := fe.Renames(); len(got) != 1 || got[0] != "mc_maple->mc_quince" {
			t.Fatalf("container renames = %v, want only the setup's own rename", got)
		}
		if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
			t.Fatalf("data moved despite the refusal: %v", err)
		}
	})
	t.Run("staging leftover", func(t *testing.T) {
		p, eng, dataRoot, _ := renameFixture(t)
		fe := eng.(renameEngine)
		if err := os.MkdirAll(filepath.Join(dataRoot, "maple.import"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := p.Rename(ctx, "maple", "quince"); !errors.Is(err, ErrRenameStaging) {
			t.Fatalf("err = %v, want ErrRenameStaging", err)
		}
		if got := fe.Renames(); len(got) != 0 {
			t.Fatalf("container renames = %v, want none", got)
		}
		if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
			t.Fatalf("old world moved despite the refusal: %v", err)
		}
	})
	t.Run("staging leftover of the new id", func(t *testing.T) {
		p, eng, dataRoot, _ := renameFixture(t)
		fe := eng.(renameEngine)
		if err := os.MkdirAll(filepath.Join(dataRoot, "quince.restore"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := p.Rename(ctx, "maple", "quince"); !errors.Is(err, ErrRenameStaging) {
			t.Fatalf("err = %v, want ErrRenameStaging", err)
		}
		if got := fe.Renames(); len(got) != 0 {
			t.Fatalf("container renames = %v, want none", got)
		}
		if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
			t.Fatalf("old world moved despite the refusal: %v", err)
		}
	})
	t.Run("container conflict", func(t *testing.T) {
		p, eng, dataRoot, _ := renameFixture(t)
		fe := eng.(renameEngine)
		if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_quince"}); err != nil {
			t.Fatal(err)
		}
		if err := p.Rename(ctx, "maple", "quince"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("err = %v, want ErrRenameConflict", err)
		}
		if got := fe.Renames(); len(got) != 0 {
			t.Fatalf("container renames = %v, want none — a container conflict must be caught before any mutation", got)
		}
		if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
			t.Fatalf("old world moved despite the refusal: %v", err)
		}
	})
	t.Run("target data dir exists", func(t *testing.T) {
		p, eng, dataRoot, _ := renameFixture(t)
		fe := eng.(renameEngine)
		if err := os.MkdirAll(filepath.Join(dataRoot, "quince"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := p.Rename(ctx, "maple", "quince"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("err = %v, want ErrRenameConflict", err)
		}
		if got := fe.Renames(); len(got) != 0 {
			t.Fatalf("container renames = %v, want none — a data-dir conflict must be caught before any mutation", got)
		}
		if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
			t.Fatalf("old world moved despite the refusal: %v", err)
		}
	})
	t.Run("target backup dir exists", func(t *testing.T) {
		p, eng, dataRoot, backupRoot := renameFixture(t)
		fe := eng.(renameEngine)
		if err := os.MkdirAll(filepath.Join(backupRoot, "quince"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := p.Rename(ctx, "maple", "quince"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("err = %v, want ErrRenameConflict", err)
		}
		if got := fe.Renames(); len(got) != 0 {
			t.Fatalf("container renames = %v, want none — a backup-dir conflict must be caught before any mutation", got)
		}
		if _, err := os.Stat(filepath.Join(dataRoot, "maple", "world", "level.dat")); err != nil {
			t.Fatalf("old world moved despite the refusal: %v", err)
		}
	})
	// I3: neither id has anything on this node at all — a misaddressed call,
	// not a no-op success (an idempotent retry always finds mc_new or
	// <dataRoot>/new; only a wrong call finds truly nothing).
	t.Run("nothing on this node", func(t *testing.T) {
		p, _, _, _ := renameFixture(t)
		if err := p.Rename(ctx, "ghost", "quince"); !errors.Is(err, ErrRenameNotFound) {
			t.Fatalf("err = %v, want ErrRenameNotFound", err)
		}
	})
	t.Run("path traversal", func(t *testing.T) {
		p, _, _, _ := renameFixture(t)
		if err := p.Rename(ctx, "maple", "../escape"); err == nil {
			t.Fatal("an id that is not a single path component must be refused")
		}
	})
}

func TestEnsureCurrentFollowsARenamedDataDir(t *testing.T) {
	ctx := context.Background()
	eng := lifecycle.NewFakeEngine()
	p := ensureProv(t, eng, &fixedMods{})
	srv := store.Server{ID: "maple", Container: "mc_maple", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	world := filepath.Join(p.cfg.DataRoot, "maple", "world")
	if err := os.MkdirAll(world, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.Rename(ctx, "maple", "quince"); err != nil {
		t.Fatal(err)
	}
	srv.ID, srv.Container = "quince", "mc_quince"
	if err := p.EnsureCurrent(ctx, srv); err != nil {
		t.Fatal(err)
	}
	spec, ok := eng.Created("mc_quince")
	if !ok {
		t.Fatal("no container after the first wake")
	}
	if want := filepath.Join(p.cfg.DataRoot, "quince"); spec.DataDir != want {
		t.Fatalf("data dir = %q, want %q — the server would boot an empty world", spec.DataDir, want)
	}
	port, _ := HostPort(addr)
	if spec.HostPort != port {
		t.Fatalf("host port %d, want %d — the recreate must not move the port", spec.HostPort, port)
	}
	// The fake never touches disk on Create/Remove, so this assertion cannot
	// actually fail under it — the real proof this test carries is the
	// spec.DataDir check above (a real daemon's empty <dataRoot>/maple is
	// what this guards against in production). Kept as documentation of the
	// invariant EnsureCurrent must never violate.
	if _, err := os.Stat(filepath.Join(p.cfg.DataRoot, "maple")); !os.IsNotExist(err) {
		t.Fatalf("the old data dir is back: %v", err)
	}
}

// TestEnsureCurrentFollowsARenamedDataDirEvenWhenTheOldNameIsReused is the
// reviewer's C1 probe: Provision maple, Rename it to quince, then let the
// freed "maple" name be claimed by a BRAND NEW server on the same node
// (its 30-day hold expired) — so <dataRoot>/maple exists again, but now
// belongs to someone else. EnsureCurrent(quince) must still follow its own
// data bind to <dataRoot>/quince, never read "maple still exists" as
// "still quince's".
func TestEnsureCurrentFollowsARenamedDataDirEvenWhenTheOldNameIsReused(t *testing.T) {
	ctx := context.Background()
	eng := lifecycle.NewFakeEngine()
	p := ensureProv(t, eng, &fixedMods{})
	srv := store.Server{ID: "maple", Container: "mc_maple", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	if err := os.MkdirAll(filepath.Join(p.cfg.DataRoot, "maple", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.Rename(ctx, "maple", "quince"); err != nil {
		t.Fatal(err)
	}
	quince := srv
	quince.ID, quince.Container = "quince", "mc_quince"
	quince.Addr = addr

	// A different, brand new server reuses the freed "maple" id.
	newMaple := store.Server{ID: "maple", Container: "mc_maple", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	if _, err := p.Provision(ctx, newMaple, UsedPorts([]store.Server{quince})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.cfg.DataRoot, "maple")); err != nil {
		t.Fatalf("setup: the new maple's data dir should exist: %v", err)
	}

	if err := p.EnsureCurrent(ctx, quince); err != nil {
		t.Fatal(err)
	}
	spec, ok := eng.Created("mc_quince")
	if !ok {
		t.Fatal("no container after ensure-current")
	}
	if want := filepath.Join(p.cfg.DataRoot, "quince"); spec.DataDir != want {
		t.Fatalf("data dir = %q, want %q — mc_quince would be handed the new maple's world", spec.DataDir, want)
	}
	port, _ := HostPort(addr)
	if spec.HostPort != port {
		t.Fatalf("host port %d, want %d — the recreate must not move the port", spec.HostPort, port)
	}
}

// TestEnsureCurrentRefusesWhenTheRenamedDirIsGone: the sibling-bind rule
// applies even when the desired dir is ALSO gone — there is nothing safe to
// recreate onto, so EnsureCurrent must abort the start, not silently let the
// daemon create an empty world.
func TestEnsureCurrentRefusesWhenTheRenamedDirIsGone(t *testing.T) {
	ctx := context.Background()
	eng := lifecycle.NewFakeEngine()
	p := ensureProv(t, eng, &fixedMods{})
	// The FIRST seed writer, writeProxyProtocolPatch, runs when this is on.
	// Before B01 it MkdirAll'd <dataRoot>/<id>/.mchost-patches, so were the
	// bind decided after the seeds, the missing desired dir would exist by then
	// and the start would be "followed" into an empty world instead of refused
	// (Task 11b re-review minor). Since B01 it opens the dir as an os.Root and
	// errors on a missing one instead, so an ordering regression would now be
	// refused for the wrong reason — the "stale rename leftover" message check
	// below is what still pins the before-seeds ordering.
	p.cfg.ProxyProtocolToBackend = true
	srv := store.Server{ID: "maple", Container: "mc_maple", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	if err := os.MkdirAll(filepath.Join(p.cfg.DataRoot, "maple", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.Rename(ctx, "maple", "quince"); err != nil {
		t.Fatal(err)
	}
	quince := srv
	quince.ID, quince.Container = "quince", "mc_quince"
	quince.Addr = addr

	// The rename's own target is gone too (disk wiped from under it).
	if err := os.RemoveAll(filepath.Join(p.cfg.DataRoot, "quince")); err != nil {
		t.Fatal(err)
	}

	before := eng.Creates("mc_quince")
	err = p.EnsureCurrent(ctx, quince)
	if err == nil {
		t.Fatal("EnsureCurrent should refuse to start into an empty world")
	}
	// Must be the deliberate sibling-bind refusal, not an accidental crash
	// from a seed writer touching the still-missing dir (which the ordering
	// fix rules out by deciding before any seed writer runs — without it
	// this scenario DOES already return non-nil, but for the wrong reason:
	// writeAcceptsTransfers failing to open server.properties.tmp in a
	// directory that isn't there, confirmed via the RED run in the report).
	if !strings.Contains(err.Error(), "stale rename leftover") {
		t.Fatalf("err = %v, want the dataBindAction refusal (got a different failure — the ordering fix is not effective)", err)
	}
	if eng.Creates("mc_quince") != before {
		t.Fatal("must not have recreated the container")
	}
}

// TestEnsureCurrentAbortsWhenBindsInspectFails is I1: a Binds inspect
// failure must abort the start exactly like an Env inspect failure does,
// never silently proceed as "nothing moved".
func TestEnsureCurrentAbortsWhenBindsInspectFails(t *testing.T) {
	ctx := context.Background()
	eng := lifecycle.NewFakeEngine()
	p := ensureProv(t, eng, &fixedMods{})
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	eng.SetBindsErr("mc_s1", errors.New("inspect boom"))
	createsBefore := eng.Creates("mc_s1")
	removedBefore := eng.Removed("mc_s1")
	if err := p.EnsureCurrent(ctx, srv); err == nil {
		t.Fatal("EnsureCurrent should have failed when Binds errors")
	}
	if eng.Creates("mc_s1") != createsBefore {
		t.Fatal("must not have recreated the container")
	}
	if eng.Removed("mc_s1") != removedBefore {
		t.Fatal("must not have removed the container")
	}
}

func TestEnsureCurrentNeverFollowsABindAwayFromAnExistingDir(t *testing.T) {
	ctx := context.Background()
	eng := lifecycle.NewFakeEngine()
	p := ensureProv(t, eng, &fixedMods{})
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	if err := os.MkdirAll(filepath.Join(p.cfg.DataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The live container binds a DIFFERENT dir that exists, genuinely OUTSIDE
	// the data root (a separate t.TempDir(), not a sibling of p.cfg.DataRoot
	// itself — say dataRoot moved in config): following it would swap the
	// world. A sibling under the SAME dataRoot is a different rule entirely
	// (see TestEnsureCurrentFollowsARenamedDataDirEvenWhenTheOldNameIsReused)
	// — always followed away, existing or not.
	spec, _ := eng.Created("mc_s1")
	spec.DataDir = t.TempDir()
	if err := eng.Remove(ctx, "mc_s1"); err != nil {
		t.Fatal(err)
	}
	if err := eng.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	before := eng.Creates("mc_s1")
	if err := p.EnsureCurrent(ctx, srv); err != nil {
		t.Fatal(err)
	}
	if eng.Creates("mc_s1") != before {
		t.Fatal("recreated onto another directory while the bound one still exists")
	}
}
