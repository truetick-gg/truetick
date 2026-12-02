package api

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// newRegionTestService builds a minimal *Service for regionCapabilityRefusal
// tests: two active nodes, na-1 (region "na") and eu-1 (region "eu"), and a
// fakeRouter whose CapacityForNode answers per cf, keyed by node id — a node
// present in cf reports ok=true with that CurseForgeEnabled value; a node
// absent from cf (including every node when cf is nil) reports ok=false, the
// "we have no readable snapshot for this node" shape (mirrors
// unreadableNode/capacityUnknownByNode in admin_migrate_test.go's
// fakeRouter, reused rather than duplicated). s.mods is wired to an empty
// *fakeMods (mods_test.go) so serverUsesCurseForge's mod-list path has
// something to read; individual tests overwrite it via s.mods = ... to seed
// specific mod rows.
func newRegionTestService(t *testing.T, cf map[string]bool) *Service {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{
		capacityOK:            true,
		capacityByNode:        map[string]lifecycle.CapacitySnapshot{},
		capacityUnknownByNode: map[string]bool{},
	}
	for _, nodeID := range []string{"na-1", "eu-1"} {
		if enabled, ok := cf[nodeID]; ok {
			fr.capacityByNode[nodeID] = lifecycle.CapacitySnapshot{CurseForgeEnabled: enabled}
			continue
		}
		fr.capacityUnknownByNode[nodeID] = true
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, nil,
		&fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "eu-1", Region: "eu", State: "active"},
	})
	return svc
}

// TestRegionCapabilityRefusesCurseForgeServerOnKeylessRegion is the whole
// reason this file exists: provision.BuildEnv refuses a CurseForge spec on a
// node without CF_API_KEY, and in servermove.Move that call happens AFTER the
// node flip — so without this pre-flight the owner gets a server that lives on
// the target with no container. Measured on the boxes 2026-09-11: na-1 has the
// key, eu-1 has no CF_API_KEY line at all.
func TestRegionCapabilityRefusesCurseForgeServerOnKeylessRegion(t *testing.T) {
	s := newRegionTestService(t, map[string]bool{"eu-1": false})
	srv := store.Server{ID: "s1", NodeID: "na-1", ModpackPlatform: "CURSEFORGE", ModpackRef: "pack", ModpackVersion: "1"}

	err := s.regionCapabilityRefusal(srv, "eu", s.hostNeedsFor(context.Background(), srv))

	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
}

// TestRegionCapabilityAllowsPlainServerOnKeylessRegion proves the gate is
// scoped to servers that actually need the rail: a Paper server has no
// CurseForge reference, so a keyless region is a perfectly good home for it.
func TestRegionCapabilityAllowsPlainServerOnKeylessRegion(t *testing.T) {
	s := newRegionTestService(t, map[string]bool{"eu-1": false})
	srv := store.Server{ID: "s1", NodeID: "na-1", Type: "PAPER"}

	if err := s.regionCapabilityRefusal(srv, "eu", s.hostNeedsFor(context.Background(), srv)); err != nil {
		t.Fatalf("a plain server must be allowed onto a keyless region: %v", err)
	}
}

// TestRegionCapabilityFailsClosedOnUnreadableNode proves "we could not check"
// resolves to a refusal, never to permission — the same fail-closed rule
// serverHasDatabase follows in moveblockers.go.
func TestRegionCapabilityFailsClosedOnUnreadableNode(t *testing.T) {
	s := newRegionTestService(t, nil) // no snapshot for any node
	srv := store.Server{ID: "s1", NodeID: "na-1", ModpackPlatform: "CURSEFORGE", ModpackRef: "pack", ModpackVersion: "1"}

	if err := s.regionCapabilityRefusal(srv, "eu", s.hostNeedsFor(context.Background(), srv)); err == nil {
		t.Fatal("an unreadable node must refuse, not pass")
	}
}

// TestRegionCapabilityCountsCurseForgeMods proves the predicate covers the
// second CurseForge path: individual CF mods hit the identical refusal in
// provision.BuildEnv (internal/provision/env.go:217), so a Paper server with
// one CF plugin is just as stranded on a keyless node as a CF modpack.
func TestRegionCapabilityCountsCurseForgeMods(t *testing.T) {
	s := newRegionTestService(t, map[string]bool{"eu-1": false})
	fm := s.mods.(*fakeMods)
	fm.mods["s1"] = []store.ServerMod{{Source: "curseforge", ProjectID: "123"}}
	srv := store.Server{ID: "s1", NodeID: "na-1", Type: "PAPER"}

	if err := s.regionCapabilityRefusal(srv, "eu", s.hostNeedsFor(context.Background(), srv)); err == nil {
		t.Fatal("a server with a CurseForge mod must be refused on a keyless region")
	}
}

// TestRegionCapabilityFailsClosedOnUnreadableModList proves the OTHER half of
// serverUsesCurseForge's fail-closed contract: an unreadable mod list must
// refuse, never resolve to permission. "We could not check" must never read
// as "there is nothing there" — the same class of bug capacityUnknownByNode
// was added to fakeRouter to catch (final fix wave, CRITICAL 1a,
// admin_migrate_test.go:812-819): a shared fake that could not express
// "unreadable" meant no test could catch a gate laundering an unreadable
// answer into a pass.
//
// eu-1 is wired CurseForgeEnabled=true — a node that WOULD accept a
// CurseForge spec — so the only possible source of the refusal is the
// unreadable mod list, not a keyless region. srv carries no modpack platform,
// forcing serverUsesCurseForge down the ListServerMods path.
func TestRegionCapabilityFailsClosedOnUnreadableModList(t *testing.T) {
	s := newRegionTestService(t, map[string]bool{"eu-1": true})
	fm := s.mods.(*fakeMods)
	fm.errByServer = map[string]error{"s1": errors.New("mod list read failed")}
	srv := store.Server{ID: "s1", NodeID: "na-1", Type: "PAPER"}

	err := s.regionCapabilityRefusal(srv, "eu", s.hostNeedsFor(context.Background(), srv))

	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("an unreadable mod list must refuse (FailedPrecondition), got %v", err)
	}
}
