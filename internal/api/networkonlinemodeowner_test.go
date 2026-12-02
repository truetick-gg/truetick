package api

import (
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// online-mode is the network's while the server is in one, and the owner's
// again the moment it leaves. Both halves have to be true at once, and the
// first shipped version bought the first by destroying the second: AttachServer
// WROTE false into servers.properties, so the value a detach restores was the
// one we had put there. A server that joined a network with online-mode=true
// came back out of it authenticating nobody (live QA on DEV, finding 2's
// coda) — and nothing in the product remembered what the owner had chosen.
//
// The stored row is now the owner's own choice, untouched by membership. What
// the API REPORTS is the effective value, which for a member is false — so the
// panel, the CLI and the MCP server still see exactly what the server does.
func TestAttachServerKeepsTheOwnersStoredOnlineModeAndReportsTheEffectiveOne(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{
		ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1",
		Properties: map[string]string{"online-mode": "true", "difficulty": "hard"}, IdleTimeoutMinutes: 25,
	}

	got, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a"})
	if err != nil {
		t.Fatalf("AttachServer: %v", err)
	}
	if got.Properties["online-mode"] != "false" {
		t.Fatalf("the attach response reported online-mode = %q, want false — the render writes false and the response must say what the server does", got.Properties["online-mode"])
	}
	if stored := fc.m["backend-a"].Properties["online-mode"]; stored != "true" {
		t.Fatalf("stored online-mode = %q, want the owner's own true kept intact — overwriting it is what makes a detach unable to restore it", stored)
	}
	if fc.m["backend-a"].Properties["difficulty"] != "hard" || fc.m["backend-a"].IdleTimeoutMinutes != 25 {
		t.Fatalf("the attach must not disturb the rest of the row: %+v", fc.m["backend-a"])
	}
}

// The read projection is what keeps the claim honest for every caller, not just
// for the attach response.
func TestGetServerReportsTheEffectiveOnlineModeForANetworkMember(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{
		ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID,
		Properties: map[string]string{"online-mode": "true"},
	}

	got, err := svc.GetServer(ownerCtx("acc-A"), &pb.GetServerRequest{Id: "backend-a"})
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.Properties["online-mode"] != "false" {
		t.Fatalf("GetServer reported online-mode = %q, want the false the server actually runs with", got.Properties["online-mode"])
	}
	if stored := fc.m["backend-a"].Properties["online-mode"]; stored != "true" {
		t.Fatalf("a READ changed the stored row (online-mode = %q): the projection must copy, never write through", stored)
	}
}

// A type whose backend render REFUSES to write a forwarding block gets no
// projection either: reporting false there would describe a server that runs
// online-mode=true (BuildEnv leaves the property to the owner for exactly these
// types, design §3.3a). Same predicate on both sides, so the report cannot
// drift from the render.
func TestGetServerLeavesOnlineModeAloneForAnIneligibleMemberType(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-fabric"] = store.Server{
		ID: "backend-fabric", AccountID: "acc-A", Type: "FABRIC", NodeID: "na-1", NetworkID: net.ID,
		Properties: map[string]string{"online-mode": "true"},
	}

	got, err := svc.GetServer(ownerCtx("acc-A"), &pb.GetServerRequest{Id: "backend-fabric"})
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.Properties["online-mode"] != "true" {
		t.Fatalf("reported online-mode = %q, want the owner's own true — nothing writes a forwarding block for this type", got.Properties["online-mode"])
	}
}

// The write side of the same rule. The panel greys the toggle out, but the
// panel is one caller — and a read-modify-write caller POSTs the whole property
// map back (the panel itself did until 2026-09), so an edit to an unrelated
// field would otherwise persist the projected false as if the owner had chosen
// it, quietly destroying the value a detach must restore.
func TestSetServerPropertiesCannotOverwriteANetworkMembersStoredOnlineMode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{
		ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID,
		Properties: map[string]string{"online-mode": "true"},
	}

	got, err := svc.SetServerProperties(ownerCtx("acc-A"), &pb.SetServerPropertiesRequest{
		Id:         "backend-a",
		Properties: map[string]string{"difficulty": "hard", "online-mode": "false"},
	})
	if err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}
	if stored := fc.m["backend-a"].Properties["online-mode"]; stored != "true" {
		t.Fatalf("stored online-mode = %q, want the owner's own true — the network owns this key while the server is a member, so a write to it is ignored, not applied", stored)
	}
	if fc.m["backend-a"].Properties["difficulty"] != "hard" {
		t.Fatal("the rest of the map must go through untouched — the network owns one key, not the call")
	}
	if got.Properties["online-mode"] != "false" {
		t.Fatalf("the response reported online-mode = %q, want the effective false", got.Properties["online-mode"])
	}
}

// A patch clears a key with "", and a clear is a write like any other: while
// the network owns online-mode, "" is ignored, not applied, and the owner's
// stored value stays — it is the one a detach hands back. keepStoredOnlineMode's
// comment said so ("a value or a \"\" clear"), and until the 2026-09-23 review
// (M6) no test sent the clear.
func TestSetServerPropertiesCannotClearANetworkMembersStoredOnlineMode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{
		ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID,
		Properties: map[string]string{"online-mode": "true"},
	}

	got, err := svc.SetServerProperties(ownerCtx("acc-A"), &pb.SetServerPropertiesRequest{
		Id:         "backend-a",
		Properties: map[string]string{"online-mode": "", "difficulty": "hard"},
	})
	if err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}
	if stored, ok := fc.m["backend-a"].Properties["online-mode"]; !ok || stored != "true" {
		t.Fatalf("stored online-mode = %q (present: %v), want the owner's own true kept — the network owns this key while the server is a member, so a clear is ignored like any other write to it", stored, ok)
	}
	if fc.m["backend-a"].Properties["difficulty"] != "hard" {
		t.Fatal("the rest of the patch must go through — the network owns one key, not the call")
	}
	if got.Properties["online-mode"] != "false" {
		t.Fatalf("the response reported online-mode = %q, want the effective false", got.Properties["online-mode"])
	}
}

// A member that never had an online-mode of its own must not acquire one from
// the network's ownership of the setting: "unset" is the state a detach has to
// give back, and the vanilla default is what the unwire then writes into
// server.properties (provision.ownerOnlineMode).
func TestSetServerPropertiesLeavesAMembersUnsetOnlineModeUnset(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{
		ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID,
	}

	if _, err := svc.SetServerProperties(ownerCtx("acc-A"), &pb.SetServerPropertiesRequest{
		Id:         "backend-a",
		Properties: map[string]string{"online-mode": "false", "pvp": "false"},
	}); err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}
	if v, ok := fc.m["backend-a"].Properties["online-mode"]; ok {
		t.Fatalf("stored online-mode = %q, want it to stay absent — the owner never set one, and a detach must hand back exactly that", v)
	}
}
