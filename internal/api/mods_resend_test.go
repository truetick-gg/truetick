package api

import (
	"reflect"
	"testing"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// A mods add or remove changes nothing the cache holds about a server — the
// mods list lives in the spec, which WatchServers reads from the store when
// it sends — so its push is the re-send (registry.ResendServerSpecs), not the
// row-reloading repush. The repush replaced every cached field with a read
// that could already be stale, reverting a node flip, a plan change or the
// quota sweep that landed meanwhile, and it carried the control plane's
// state, which could roll back a state the agent had reached ahead of it.
// Every catalog add and remove pushes, so this is the path both hit most.
func TestModsChangeResendsTheCachedSpec(t *testing.T) {
	cat := &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}
	svc := depSvc(t, cat, store.Server{ID: "rs", AccountID: "a", Type: "FABRIC", Version: "1.21.1", State: "hibernated"}, &modsFolderRouter{})
	fc := svc.cache.(*fakeCache)

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "rs", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RemoveServerMod(ownerCtx("a"), &pb.RemoveServerModRequest{Id: "rs", Source: "modrinth", ProjectId: "MAIN0001"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"rs", "rs"}; !reflect.DeepEqual(fc.resent, want) {
		t.Fatalf("resent = %v, want %v — one re-send per change, dependency rows included in the add's", fc.resent, want)
	}
	if len(fc.repushed) != len(fc.resent) {
		t.Errorf("repushed = %v beside resent = %v: a mods change reloaded the row", fc.repushed, fc.resent)
	}
}
