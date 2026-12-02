package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Final fix wave, I5. AttachServer/AttachProxy/DetachServer gated on
// ownServer alone, so a "limited" member scoped to one server could write
// into the account's network through it: detach the backend (breaking player
// routing for everyone else on the network) or, with a VELOCITY server in
// scope, join a proxy and rewrite the forwarding spec of every backend on its
// node. Reading was already refused — ListNetworks is "member"-gated — so the
// role could write into a network it cannot see. ADR-0077 listed networks
// among what "limited" cannot do; the code now says so too.

// limitedNetworkSvc: account acc-A with a network anchored on proxy-a (node
// na-1), a backend already attached, plus an owner, a plain member and a
// limited member scoped to EVERY server involved. The scope is deliberately
// generous — the refusal must come from the role, not from a missing ACL row.
func limitedNetworkSvc(t *testing.T) (*Service, *fakeCache, store.Network) {
	t.Helper()
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}
	fc.m["proxy-b"] = store.Server{ID: "proxy-b", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	fm := svc.members.(*fakeMembers)
	fm.roles = map[string]map[string]string{
		"acc-A": {"owner-1": "owner", "mem-1": "member", "lim-1": "limited"},
	}
	for _, id := range []string{"proxy-a", "proxy-b", "backend-a"} {
		fm.grantServer("acc-A", "lim-1", id)
	}
	return svc, fc, net
}

func TestNetworkWritesRefuseLimitedMember(t *testing.T) {
	ctx := userCtx("acc-A", "lim-1")

	t.Run("AttachServer", func(t *testing.T) {
		svc, _, net := limitedNetworkSvc(t)
		_, err := svc.AttachServer(ctx, &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a", Private: true})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("limited AttachServer: %v, want PermissionDenied", err)
		}
	})
	t.Run("AttachProxy", func(t *testing.T) {
		svc, fc, net := limitedNetworkSvc(t)
		_, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "proxy-b"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("limited AttachProxy: %v, want PermissionDenied", err)
		}
		if fc.m["proxy-b"].NetworkID != "" {
			t.Fatalf("proxy-b joined the network despite the gate: %+v", fc.m["proxy-b"])
		}
	})
	t.Run("DetachServer", func(t *testing.T) {
		svc, fc, net := limitedNetworkSvc(t)
		if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a", Private: true}); err != nil {
			t.Fatalf("owner AttachServer (fixture): %v", err)
		}
		_, err := svc.DetachServer(ctx, &pb.DetachServerRequest{NetworkId: net.ID, ServerId: "backend-a"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("limited DetachServer: %v, want PermissionDenied", err)
		}
		if fc.m["backend-a"].NetworkID != net.ID {
			t.Fatalf("backend-a was detached despite the gate: %+v", fc.m["backend-a"])
		}
	})
}

// The other direction: the new gate refuses "limited" and nobody else. A plain
// member keeps every one of the three, through a panel session (userCtx) — the
// shape that carries a real role — as it did before ADR-0077.
func TestNetworkWritesStillAllowMember(t *testing.T) {
	ctx := userCtx("acc-A", "mem-1")

	t.Run("AttachServer", func(t *testing.T) {
		svc, _, net := limitedNetworkSvc(t)
		attached, err := svc.AttachServer(ctx, &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a", Private: true})
		if err != nil {
			t.Fatalf("member AttachServer: %v", err)
		}
		if attached.NetworkId != net.ID {
			t.Fatalf("attached = %+v, want NetworkId=%q", attached, net.ID)
		}
	})
	t.Run("AttachProxy", func(t *testing.T) {
		svc, _, net := limitedNetworkSvc(t)
		if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "proxy-b"}); err != nil {
			t.Fatalf("member AttachProxy: %v", err)
		}
	})
	t.Run("DetachServer", func(t *testing.T) {
		svc, fc, net := limitedNetworkSvc(t)
		if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a", Private: true}); err != nil {
			t.Fatalf("owner AttachServer (fixture): %v", err)
		}
		if _, err := svc.DetachServer(ctx, &pb.DetachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); err != nil {
			t.Fatalf("member DetachServer: %v", err)
		}
		if fc.m["backend-a"].NetworkID != "" {
			t.Fatalf("backend-a still attached after a member's detach: %+v", fc.m["backend-a"])
		}
	})
}
