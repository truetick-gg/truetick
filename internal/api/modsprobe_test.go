package api

import (
	"context"
	"errors"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// modsProbeFunc is a ModsProbe made from a func; calls records every refs list
// it was asked about.
type modsProbeFunc struct {
	up    bool
	calls [][]string
}

func (f *modsProbeFunc) ModrinthFresh(_ context.Context, refs []string, _, _ string) bool {
	f.calls = append(f.calls, refs)
	return f.up
}

func modsWindowSvc(srv store.Server, rows []store.ServerMod) (*Service, *fakeCache, *fakeMods) {
	fc := &fakeCache{m: map[string]store.Server{srv.ID: srv}}
	fm := newFakeMods()
	fm.mods[srv.ID] = rows
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	return svc, fc, fm
}

var paperWithPlugins = []store.ServerMod{
	{ServerID: "s1", Source: "modrinth", ProjectID: "1u6JkXh5"},
	{ServerID: "s1", Source: "modrinth", ProjectID: "5kZMR4tZ", VersionSpec: "2.1.0"},
	{ServerID: "s1", Source: "upload", ProjectID: "custom.jar"},
}

// The window re-resolves the server's Modrinth projects as well as its jar, so
// on 2026-09-26 — Paper up, Modrinth hanging — opening it on Paper's answer
// alone would have sent the owner's start straight into the outage.
func TestStartServerWindowWaitsForModrinthToo(t *testing.T) {
	srv := store.Server{ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096}
	svc, fc, _ := modsWindowSvc(srv, paperWithPlugins)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) { return "132", true }))
	mp := &modsProbeFunc{up: false}
	svc.SetModsProbe(mp)

	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start must still succeed while Modrinth is down: %v", err)
	}
	if len(fc.buildUpdates) != 0 {
		t.Fatalf("Modrinth down: the window must stay closed so the plugins boot from disk, got %v", fc.buildUpdates)
	}
	if len(mp.calls) != 1 || len(mp.calls[0]) != 2 || mp.calls[0][0] != "1u6JkXh5" || mp.calls[0][1] != "5kZMR4tZ:2.1.0" {
		t.Fatalf("want the Modrinth rows probed as MODRINTH_PROJECTS spells them (uploads left out), got %v", mp.calls)
	}

	mp.up = true
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdates) != 1 {
		t.Fatalf("both vendors answered: want the window opened, got %v", fc.buildUpdates)
	}
}

// A Fabric server's jar is installed over the network on every start anyway,
// so the jar probe has nothing to say; without Modrinth deciding on its own,
// its unpinned mods would never update again.
func TestStartServerWindowForModsOnNetworkJarType(t *testing.T) {
	srv := store.Server{ID: "s1", AccountID: "a", Type: "FABRIC", Version: "1.21.1", State: "hibernated", RamMB: 4096}
	svc, fc, _ := modsWindowSvc(srv, []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "P7dR8mSH"}})
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) { return "", false }))
	svc.SetModsProbe(&modsProbeFunc{up: true})

	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdates) != 1 {
		t.Fatalf("Modrinth answered for a Fabric server: want the window opened, got %v", fc.buildUpdates)
	}
}

// Prod wiring for the plain case — probe set, no Modrinth rows: exactly the
// pre-branch behaviour, the window follows the jar vendor and Modrinth is
// never asked.
func TestStartServerPaperWithoutModsKeepsJarWindow(t *testing.T) {
	srv := store.Server{ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096}
	svc, fc, _ := modsWindowSvc(srv, []store.ServerMod{{ServerID: "s1", Source: "upload", ProjectID: "custom.jar"}})
	up := true
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) { return "132", up }))
	mp := &modsProbeFunc{up: false}
	svc.SetModsProbe(mp)

	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdates) != 1 || len(mp.calls) != 0 {
		t.Fatalf("no Modrinth rows: want the jar window alone, got window %v probes %v", fc.buildUpdates, mp.calls)
	}
	fc.buildUpdates = nil
	up = false
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdates) != 0 {
		t.Fatalf("jar vendor down: want no window, got %v", fc.buildUpdates)
	}
}

// VANILLA's jar and Paper on the default version are never probed (the jar
// vendor has no answer for them), so for them the window is Modrinth's alone —
// otherwise their datapacks and plugins would never update (review I1).
func TestStartServerWindowOnModrinthAloneForUnprobedJar(t *testing.T) {
	for name, srv := range map[string]store.Server{
		"vanilla datapacks":     {ID: "s1", AccountID: "a", Type: "VANILLA", Version: "1.21.11", State: "hibernated", RamMB: 4096},
		"paper default version": {ID: "s1", AccountID: "a", Type: "PAPER", State: "hibernated", RamMB: 4096},
	} {
		t.Run(name, func(t *testing.T) {
			svc, fc, _ := modsWindowSvc(srv, []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "terralith"}})
			svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) { return "", false }))
			svc.SetModsProbe(&modsProbeFunc{up: true})
			if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
				t.Fatalf("start: %v", err)
			}
			if len(fc.buildUpdates) != 1 {
				t.Fatalf("Modrinth answered: want the window opened, got %v", fc.buildUpdates)
			}
		})
	}
}

// A server with neither a disk-booting jar nor Modrinth rows gains nothing
// from a window, and must not get one.
func TestStartServerNoWindowWithoutAnyVendor(t *testing.T) {
	srv := store.Server{ID: "s1", AccountID: "a", Type: "FABRIC", Version: "1.21.1", State: "hibernated", RamMB: 4096}
	svc, fc, _ := modsWindowSvc(srv, nil)
	mp := &modsProbeFunc{up: true}
	svc.SetModsProbe(mp)

	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(fc.buildUpdates) != 0 || len(mp.calls) != 0 {
		t.Fatalf("no vendor to wait for: want no window and no probe, got window %v probes %v", fc.buildUpdates, mp.calls)
	}
}

// Rows that can't be read are rows nobody probed; the window stays closed even
// though the jar vendor answered.
func TestStartServerNoWindowWhenModsUnreadable(t *testing.T) {
	srv := store.Server{ID: "s1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", RamMB: 4096}
	svc, fc, fm := modsWindowSvc(srv, paperWithPlugins)
	fm.errByServer = map[string]error{"s1": errors.New("db down")}
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) { return "132", true }))
	svc.SetModsProbe(&modsProbeFunc{up: true})

	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start must still succeed: %v", err)
	}
	if len(fc.buildUpdates) != 0 {
		t.Fatalf("mods unreadable: want no window, got %v", fc.buildUpdates)
	}
}
