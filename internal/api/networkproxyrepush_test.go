package api

import (
	"sort"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// AttachProxy moves server_networks.config_changed_at (store.AddProxyToNetwork
// bumps it in the same transaction) and repushed only the backends already on
// the node — never the proxy that just joined (whole-branch review C4).
//
// The joining proxy is precisely the server whose spec has to change: before
// the attach it had no network_id at all, so its spec carried no auth mode and
// no member composition, and nothing else will hand it one until some
// unrelated edit happens to repush it. Its own render is the one the panel
// then reports on.
func TestAttachProxyRepushesTheProxyItself(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "px-na", "na")
	fc.m["px-eu"] = store.Server{ID: "px-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}

	if _, err := svc.AttachProxy(ownerCtx("acc-A"), &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "px-eu"}); err != nil {
		t.Fatalf("AttachProxy: %v", err)
	}

	sort.Strings(fc.repushed)
	found := false
	for _, id := range fc.repushed {
		if id == "px-eu" {
			found = true
		}
	}
	if !found {
		t.Fatalf("repushed = %v, want the joining proxy px-eu among them: its spec had no network at all before this call", fc.repushed)
	}
}
