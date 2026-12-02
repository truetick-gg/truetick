package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/lifecycle"
)

// Task 16b item 6: provision.Rename raises a conflict in two places — its
// pre-checks, before anything is touched, and moveDir, after the container
// may already have been renamed. The agent freezes a pair only when a
// mutation may have split it, so the two must be told apart.

// racingEngine acts right after the container rename: the one moment the
// pre-checks no longer protect (a target dir that appears then is found by
// moveDir, not by the pre-checks).
type racingEngine struct {
	lifecycle.Engine
	afterRename func()
}

func (e *racingEngine) Rename(ctx context.Context, oldName, newName string) error {
	if err := e.Engine.Rename(ctx, oldName, newName); err != nil {
		return err
	}
	if e.afterRename != nil {
		e.afterRename()
	}
	return nil
}

func midwayFixture(t *testing.T, afterRename func(dataRoot, backupRoot string)) (*Provisioner, *racingEngine, string, string) {
	t.Helper()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	inner := lifecycle.NewFakeEngine()
	eng := &racingEngine{Engine: inner}
	eng.afterRename = func() { afterRename(dataRoot, backupRoot) }
	p := New(eng, NewPortAllocator(25700, 25799), Config{DataRoot: dataRoot, BackupRoot: backupRoot}, nil)
	if err := inner.Create(context.Background(), lifecycle.ContainerSpec{Name: "mc_maple"}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(dataRoot, "maple", "world"), filepath.Join(backupRoot, "maple")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return p, eng, dataRoot, backupRoot
}

func TestProvisionerRenameConflictAfterAMutationIsMidway(t *testing.T) {
	for _, c := range []struct {
		name   string
		appear func(dataRoot, backupRoot string) string
	}{
		{"the target data dir appears after the container moved", func(d, _ string) string { return filepath.Join(d, "quince") }},
		{"the target backup dir appears after the container moved", func(_, b string) string { return filepath.Join(b, "quince") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, eng, _, _ := midwayFixture(t, func(d, b string) {
				if err := os.MkdirAll(c.appear(d, b), 0o755); err != nil {
					t.Fatal(err)
				}
			})
			err := p.Rename(context.Background(), "maple", "quince")
			if !errors.Is(err, ErrRenameConflictMidway) {
				t.Fatalf("err = %v, want ErrRenameConflictMidway — the container was already renamed", err)
			}
			if errors.Is(err, ErrRenameConflict) {
				t.Fatalf("err = %v also matches the pre-check ErrRenameConflict — the agent would read it as untouched", err)
			}
			if got := eng.Engine.(renameEngine).Renames(); len(got) != 1 || got[0] != "mc_maple->mc_quince" {
				t.Fatalf("container renames = %v — the fixture must have mutated before the conflict", got)
			}
		})
	}
}

// A conflict the pre-checks find touched nothing: it stays the plain
// ErrRenameConflict and never reads as Midway.
func TestProvisionerRenamePreCheckConflictIsNotMidway(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, eng lifecycle.Engine, dataRoot, backupRoot string)
	}{
		{"both containers", func(t *testing.T, eng lifecycle.Engine, _, _ string) {
			if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_quince"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"both data dirs", func(t *testing.T, _ lifecycle.Engine, d, _ string) {
			if err := os.MkdirAll(filepath.Join(d, "quince"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"both backup dirs", func(t *testing.T, _ lifecycle.Engine, _, b string) {
			if err := os.MkdirAll(filepath.Join(b, "quince"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, eng, dataRoot, backupRoot := renameFixture(t)
			c.setup(t, eng, dataRoot, backupRoot)
			err := p.Rename(ctx, "maple", "quince")
			if !errors.Is(err, ErrRenameConflict) || errors.Is(err, ErrRenameConflictMidway) {
				t.Fatalf("err = %v, want the pre-check ErrRenameConflict and not Midway", err)
			}
			if got := eng.(renameEngine).Renames(); len(got) != 0 {
				t.Fatalf("container renames = %v, want none", got)
			}
		})
	}
}
