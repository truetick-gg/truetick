package lifecycle

import (
	"context"
	"errors"
	"testing"
)

// The fake must model a rename faithfully — Phase 3's provisioner tests
// assert "renamed, never removed or created", which is only meaningful if
// the fake moves the container instead of forgetting it.
func TestFakeEngineRenameMovesTheContainer(t *testing.T) {
	ctx := context.Background()
	e := NewFakeEngine()
	if err := e.Create(ctx, ContainerSpec{Name: "mc_a"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(ctx, "mc_a", "mc_b"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if st, _ := e.Status(ctx, "mc_a"); st != ContainerMissing {
		t.Fatalf("old name status = %v, want missing", st)
	}
	if st, _ := e.Status(ctx, "mc_b"); st != ContainerStopped {
		t.Fatalf("new name status = %v, want stopped", st)
	}
	if got := e.Renames(); len(got) != 1 || got[0] != "mc_a->mc_b" {
		t.Fatalf("Renames = %v", got)
	}
	if e.Removed("mc_a") {
		t.Fatal("a rename must not register as a removal")
	}
	if err := e.Rename(ctx, "mc_missing", "mc_c"); err == nil {
		t.Fatal("renaming a container that does not exist must fail, like the daemon")
	}
	if err := e.Create(ctx, ContainerSpec{Name: "mc_c"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(ctx, "mc_b", "mc_c"); err == nil {
		t.Fatal("renaming onto an existing container name must fail, like the daemon")
	}
}

// TestFakeEngineRenameNeverRecreatesAndMovesExtraState extends the brief's
// test per the controller's ruling: Creates(newName) must stay 0 (the rename
// must not look like a recreate to a caller checking the history counter),
// and every other name-keyed map the fake maintains — not just
// created/running/starts/cpuRes — must follow the container to its new name.
func TestFakeEngineRenameNeverRecreatesAndMovesExtraState(t *testing.T) {
	ctx := context.Background()
	e := NewFakeEngine()
	if err := e.Create(ctx, ContainerSpec{Name: "mc_a"}); err != nil {
		t.Fatal(err)
	}
	e.SetLogs("mc_a", "hello from mc_a")
	e.SetStats("mc_a", ContainerStats{MemUsageBytes: 42}, nil)

	if err := e.Rename(ctx, "mc_a", "mc_b"); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	if got := e.Creates("mc_b"); got != 0 {
		t.Fatalf("Creates(mc_b) = %d, want 0 (rename must not count as a create)", got)
	}
	if got := e.Creates("mc_a"); got != 1 {
		t.Fatalf("Creates(mc_a) = %d, want 1 (create history stays under the old name)", got)
	}

	if out, _ := e.Logs(ctx, "mc_b", 0); out != "hello from mc_a" {
		t.Fatalf("Logs(mc_b) = %q, want the log seeded under mc_a", out)
	}
	if out, _ := e.Logs(ctx, "mc_a", 0); out != "" {
		t.Fatalf("Logs(mc_a) = %q, want empty — the old name must not keep the log", out)
	}

	st, err := e.Stats(ctx, "mc_b")
	if err != nil || st.MemUsageBytes != 42 {
		t.Fatalf("Stats(mc_b) = %+v, %v, want MemUsageBytes=42, nil err", st, err)
	}
	if _, err := e.Stats(ctx, "mc_a"); err == nil {
		t.Fatal("Stats(mc_a) should error — the old name must not keep the stats reading")
	}
}

// develop's port-drift fix (2ccb41d2) added hostPortErr, another per-container
// map; the Task 10 ruling says every such map follows the container. A stale
// entry under the old name would make a future server reusing it fail its
// port read, and the renamed one would silently lose its injected failure.
func TestFakeEngineRenameMovesHostPortErr(t *testing.T) {
	ctx := context.Background()
	e := NewFakeEngine()
	if err := e.Create(ctx, ContainerSpec{Name: "mc_a", HostPort: 25710}); err != nil {
		t.Fatal(err)
	}
	e.SetHostPortErr("mc_a", errors.New("daemon busy"))
	if err := e.Rename(ctx, "mc_a", "mc_b"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.HostPort(ctx, "mc_b", 0); err == nil {
		t.Fatal("HostPort(mc_b) succeeded — the injected error must follow the rename")
	}
	if err := e.Create(ctx, ContainerSpec{Name: "mc_a", HostPort: 25711}); err != nil {
		t.Fatal(err)
	}
	if p, err := e.HostPort(ctx, "mc_a", 0); err != nil || p != 25711 {
		t.Fatalf("HostPort(new mc_a) = %d, %v; want 25711, nil — the old name must not keep the error", p, err)
	}
}

func TestFakeEngineBindsFollowTheSpecNotTheName(t *testing.T) {
	ctx := context.Background()
	e := NewFakeEngine()
	dir := t.TempDir()
	if err := e.Create(ctx, ContainerSpec{Name: "mc_a", DataDir: dir}); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(ctx, "mc_a", "mc_b"); err != nil {
		t.Fatal(err)
	}
	binds, err := e.Binds(ctx, "mc_b")
	if err != nil {
		t.Fatal(err)
	}
	// Like the daemon: a rename changes the name, not the bind.
	if want := (ContainerSpec{DataDir: dir}).DataBind(); len(binds) != 1 || binds[0] != want {
		t.Fatalf("binds = %v, want [%s]", binds, want)
	}
}
