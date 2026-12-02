package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
)

// clearFixture is a provisioner over fresh roots holding server s1's data dir,
// a staging sibling a crashed import left, and its backup dir.
func clearFixture(t *testing.T) (p *Provisioner, eng lifecycleFake, dataRoot, backupRoot string) {
	t.Helper()
	fake := lifecycle.NewFakeEngine()
	dataRoot, backupRoot = t.TempDir(), t.TempDir()
	p = New(fake, NewPortAllocator(25600, 25699), Config{DataRoot: dataRoot, BackupRoot: backupRoot, RconPassword: "rc", CpusPerServer: 1}, nil)
	plantWorld(t, filepath.Join(dataRoot, "s1"))
	plantWorld(t, filepath.Join(dataRoot, "s1.import"))
	if err := os.MkdirAll(filepath.Join(backupRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupRoot, "s1", "b1.tar.gz"), []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p, fake, dataRoot, backupRoot
}

// lifecycleFake is the part of lifecycle's fake engine the Clear tests steer.
type lifecycleFake interface {
	Create(ctx context.Context, spec lifecycle.ContainerSpec) error
	Start(ctx context.Context, name string) error
	Removed(name string) bool
	SetStatusErr(name string, err error)
}

// Clear is Deprovision for the one caller that must know it all went — a
// server move clearing its target (orphan-guard review, M-3). Deprovision logs
// a directory it could not remove and reports success; Clear tries every one
// and returns each failure, so the move refuses instead of copying next to a
// leftover whose archives the backup sweep would adopt.
func TestClearReturnsEveryDirItCouldNotRemove(t *testing.T) {
	p, _, dataRoot, backupRoot := clearFixture(t)
	stuck := filepath.Join(backupRoot, "s1")
	p.removeAll = func(path string) error {
		if path == stuck {
			return errors.New("device or resource busy")
		}
		return os.RemoveAll(path)
	}

	err := p.Clear(context.Background(), freshSrv("s1"))
	if err == nil {
		t.Fatal("Clear reported success with the backup dir still on disk")
	}
	if !strings.Contains(err.Error(), stuck) {
		t.Fatalf("the error must name what was left, got %v", err)
	}
	assertAbsent(t, filepath.Join(dataRoot, "s1"), "one failure must not stop the other removals")
	assertAbsent(t, filepath.Join(dataRoot, "s1.import"), "the staging sibling goes too")

	// And when everything goes, Clear says so.
	p.removeAll = os.RemoveAll
	if err := p.Clear(context.Background(), freshSrv("s1")); err != nil {
		t.Fatalf("Clear on a node where everything could be removed: %v", err)
	}
	assertAbsent(t, stuck, "the retry removed it")
}

// On a move's target a RUNNING container under the server's name is not a
// leftover: a move only takes a server the database says is asleep, so
// something started this one around the platform. Clear refuses and touches
// nothing. It is not a guard against a wrong "it is still on fromNode" answer
// (orphan-guard review, I-1): the server is asleep then too, its container is
// stopped, and this refusal does not fire — servermove.Deps.NodeOf's
// agreement check is that guard. An engine that cannot say whether it runs
// refuses the same way: unknown is not stopped.
func TestClearRefusesARunningOrUnknownContainer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, eng lifecycleFake)
	}{
		{"running", func(t *testing.T, eng lifecycleFake) {
			if err := eng.Create(context.Background(), lifecycle.ContainerSpec{Name: "mc_s1"}); err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(context.Background(), "mc_s1"); err != nil {
				t.Fatal(err)
			}
		}},
		{"state unknown", func(t *testing.T, eng lifecycleFake) {
			eng.SetStatusErr("mc_s1", errors.New("daemon not answering"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, eng, dataRoot, backupRoot := clearFixture(t)
			tc.setup(t, eng)
			if err := p.Clear(context.Background(), freshSrv("s1")); err == nil {
				t.Fatal("Clear removed a server whose container runs, or may run")
			}
			if eng.Removed("mc_s1") {
				t.Fatal("the container was removed")
			}
			if got := mustRead(t, filepath.Join(dataRoot, "s1", "world", "level.dat")); got != "someone else's world" {
				t.Fatalf("the data dir was touched: %q", got)
			}
			if got := mustRead(t, filepath.Join(backupRoot, "s1", "b1.tar.gz")); got != "archive" {
				t.Fatalf("the backup dir was touched: %q", got)
			}
		})
	}
}

// Clear joins the id onto both roots, so an id that is not a single, undotted
// path component is refused before anything is looked at.
func TestClearRefusesAnIDThatIsNotAServerID(t *testing.T) {
	p, eng, dataRoot, _ := clearFixture(t)
	for _, id := range []string{"", ".", "..", "../s1", "a/b", ".rcon"} {
		if err := p.Clear(context.Background(), freshSrv(id)); err == nil {
			t.Fatalf("id %q: want a refusal", id)
		}
	}
	if eng.Removed("mc_../s1") {
		t.Fatal("an invalid id reached the engine")
	}
	if got := mustRead(t, filepath.Join(dataRoot, "s1", "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("s1 was touched by a refused clear: %q", got)
	}
}
