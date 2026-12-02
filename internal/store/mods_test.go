package store

import (
	"context"
	"testing"
)

func TestServerModsCRUDAndModpackColumns(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	srv, err := s.CreateServer(ctx, Server{
		ID: "modtest1", Hostname: "modtest1", Container: "mc_modtest1",
		ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "ver123",
		State: "installing",
	})
	if err != nil {
		t.Fatal(err)
	}
	if srv.ModpackPlatform != "MODRINTH" || srv.ModpackRef != "adrenaline" || srv.ModpackVersion != "ver123" {
		t.Fatalf("modpack fields not persisted: %+v", srv)
	}

	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "modtest1", Source: "modrinth", ProjectID: "sodium", Name: "Sodium"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "modtest1", Source: "modrinth", ProjectID: "sodium", Name: "Sodium", VersionSpec: "v5"}); err != nil {
		t.Fatal(err)
	}
	mods, err := s.ListServerMods(ctx, "modtest1")
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 1 || mods[0].VersionSpec != "v5" {
		t.Fatalf("want 1 mod with v5, got %+v", mods)
	}

	if err := s.SetServerInstallError(ctx, "modtest1", "boom"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetServer(ctx, "modtest1")
	if err != nil {
		t.Fatal(err)
	}
	if got.InstallError != "boom" {
		t.Fatalf("install_error = %q, want boom", got.InstallError)
	}

	n, err := s.DeleteServerMod(ctx, "modtest1", "modrinth", "sodium")
	if err != nil || n != 1 {
		t.Fatalf("delete: n=%d err=%v", n, err)
	}
}

func TestServerModsCascadeOnDeleteServer(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	_, err := s.CreateServer(ctx, Server{
		ID: "casc1", Hostname: "casc1", Container: "mc_casc1",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "casc1", Source: "modrinth", ProjectID: "iris", Name: "Iris"}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.DeleteServer(ctx, "casc1"); err != nil {
		t.Fatal(err)
	}

	mods, err := s.ListServerMods(ctx, "casc1")
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 0 {
		t.Fatalf("expected server_mods cascade-deleted, got %d rows", len(mods))
	}
}

func TestPopularModProjectsCountsServersNotRows(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	// Four servers carry "chunky", one also carries "grimac".
	for _, id := range []string{"pop1", "pop2", "pop3", "pop4"} {
		if _, err := s.CreateServer(ctx, Server{ID: id, Hostname: id, Container: "mc_" + id, State: "stopped"}); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertServerMod(ctx, ServerMod{ServerID: id, Source: "modrinth", ProjectID: "chunky", Name: "Chunky"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "pop1", Source: "modrinth", ProjectID: "grimac", Name: "Grim"}); err != nil {
		t.Fatal(err)
	}

	// A fifth server carries an UPLOADED jar whose project_id is the SAME
	// string as the catalog project ("chunky"), but no modrinth row of its
	// own. There is no FK forcing project_id uniqueness across source, so
	// this collision is legal data — it is what the real fleet looks like:
	// the same plugin arrives on some servers via the catalog and on others
	// as a hand-uploaded jar. It must NOT count toward the catalog
	// threshold: the badge speaks only to catalog installs. Without the
	// source filter this server would wrongly push "chunky" to 5 (4 modrinth
	// + this 1 upload) one server before a real catalog install does.
	if _, err := s.CreateServer(ctx, Server{ID: "pop5", Hostname: "pop5", Container: "mc_pop5", State: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "pop5", Source: "upload", ProjectID: "chunky", Name: "chunky.jar"}); err != nil {
		t.Fatal(err)
	}

	// Boundary: four servers carry the catalog project, below a threshold of
	// five. The upload on pop5 must not be enough to reach it.
	got, err := s.PopularModProjects(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("threshold 5 with 4 modrinth servers (+1 same-id upload): want none, got %v", got)
	}

	// A sixth server, this time a genuine catalog install, crosses the
	// threshold.
	if _, err := s.CreateServer(ctx, Server{ID: "pop6", Hostname: "pop6", Container: "mc_pop6", State: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "pop6", Source: "modrinth", ProjectID: "chunky", Name: "Chunky"}); err != nil {
		t.Fatal(err)
	}
	got, err = s.PopularModProjects(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "chunky" {
		t.Fatalf("threshold 5 with 5 modrinth servers: want [chunky], got %v", got)
	}
}

// version_label (migration 0084) rides with the pin: written by the upsert,
// replaced on re-add, cleared with the pin, and read back by every list.
func TestServerModsVersionLabel(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "labeltest", Hostname: "labeltest", Container: "mc_labeltest", State: "hibernated"}); err != nil {
		t.Fatal(err)
	}
	get := func() ServerMod {
		t.Helper()
		mods, err := s.ListServerMods(ctx, "labeltest")
		if err != nil || len(mods) != 1 {
			t.Fatalf("mods = %+v, err = %v", mods, err)
		}
		return mods[0]
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "labeltest", Source: "modrinth", ProjectID: "59ZceYlU", Name: "Pixelmon", VersionSpec: "tY57GRtu", VersionLabel: "9.4.1"}); err != nil {
		t.Fatal(err)
	}
	if m := get(); m.VersionSpec != "tY57GRtu" || m.VersionLabel != "9.4.1" {
		t.Fatalf("after pin: %+v", m)
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "labeltest", Source: "modrinth", ProjectID: "59ZceYlU", Name: "Pixelmon"}); err != nil {
		t.Fatal(err)
	}
	if m := get(); m.VersionSpec != "" || m.VersionLabel != "" {
		t.Fatalf("after unpin: %+v", m)
	}
}

// The revalidator's write lands only while the row carries the pin the
// verdict was computed for (review M-1): a re-pin in between makes it a no-op.
func TestSetServerModInstallStateForSpec(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "spectest", Hostname: "spectest", Container: "mc_spectest", State: "hibernated"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "spectest", Source: "modrinth", ProjectID: "p", VersionSpec: "new"}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.SetServerModInstallStateForSpec(ctx, "spectest", "modrinth", "p", "old", ModStatePinMismatch); err != nil || found {
		t.Fatalf("stale spec: found=%v err=%v, want not found", found, err)
	}
	prev, found, err := s.SetServerModInstallStateForSpec(ctx, "spectest", "modrinth", "p", "new", ModStateOK)
	if err != nil || !found || prev != "" {
		t.Fatalf("current spec: prev=%q found=%v err=%v", prev, found, err)
	}
	mods, _ := s.ListServerMods(ctx, "spectest")
	if mods[0].InstallState != ModStateOK {
		t.Fatalf("state = %q", mods[0].InstallState)
	}
}
