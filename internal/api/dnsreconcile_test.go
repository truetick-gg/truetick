package api

import (
	"context"
	"testing"

	"mchost/internal/clouddns"
	"mchost/internal/store"
)

// TestReconcileDNSBackfillsExisting verifies that a server still on its
// legacy per-node hostname (created before region-less hostnames existed) is
// rewritten to the region-less primary on the next reconcile pass: the old
// name is captured as an alias, the store row is updated via
// s.cache.UpdateHostname, and the primary A-record is created pointing at
// the server's node's public IP.
func TestReconcileDNSBackfillsExisting(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicHost: "eu.truetick.gg", PublicIP: "5.6.7.8"},
	})
	// A pre-existing server still on the legacy hostname, no aliases, no
	// record — seeded directly into the store (NOT via CreateServer, which
	// would already assign the region-less primary).
	fc.m["legacyone"] = store.Server{
		ID: "legacyone", Hostname: "legacyone.eu.truetick.gg", Container: "mc_legacyone",
		AccountID: "acc1", NodeID: "eu-1",
	}

	if err := svc.ReconcileDNS(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	srv, ok := fc.m["legacyone"]
	if !ok {
		t.Fatal("server disappeared from cache")
	}
	if srv.Hostname != "legacyone.truetick.gg" {
		t.Fatalf("primary not rewritten: %q", srv.Hostname)
	}
	if len(srv.HostnameAliases) != 1 || srv.HostnameAliases[0] != "legacyone.eu.truetick.gg" {
		t.Fatalf("legacy alias not captured: %+v", srv.HostnameAliases)
	}
	if dns.Records["legacyone.truetick.gg"] != "5.6.7.8" {
		t.Fatalf("record not created: %+v", dns.Records)
	}
}

// TestReconcileDNSSweepsOrphan verifies the sweep deletes ONLY records this
// client owns (tagged with its own domain-scoped marker) that no live server backs,
// and can never touch records it did not write. The wildcard "*.<domain>" and
// unmanaged ops subdomains ("www") carry no marker and MUST survive — a sweep
// that deleted them by a denylist heuristic would take down the whole platform.
func TestReconcileDNSSweepsOrphan(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	// A MANAGED orphan: we wrote it (carries the marker), but no live server
	// backs it → must be swept.
	dns.Records["ghost.truetick.gg"] = "9.9.9.9"
	dns.Comments["ghost.truetick.gg"] = clouddns.MarkerFor("truetick.gg")
	// The wildcard, UNMANAGED (no Comments entry) → must survive. This is the
	// record whose accidental deletion would break every server's DNS.
	dns.Records["*.truetick.gg"] = "1.2.3.4"
	// An unmanaged ops subdomain → must survive.
	dns.Records["www.truetick.gg"] = "1.1.1.1"
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg", PublicIP: "1.2.3.4"},
	})

	if err := svc.ReconcileDNS(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := dns.Records["ghost.truetick.gg"]; ok {
		t.Fatal("managed orphan record not swept")
	}
	if _, ok := dns.Records["*.truetick.gg"]; !ok {
		t.Fatal("unmanaged wildcard record must be preserved")
	}
	if _, ok := dns.Records["www.truetick.gg"]; !ok {
		t.Fatal("unmanaged ops subdomain must be preserved")
	}
}

// TestReconcileDNSInertWhenDisabled verifies the Task 11 hardening: even with
// a domain and a (fake, non-Noop) DNS client wired, ReconcileDNS must be a
// complete no-op when SetRegionlessHostnames(false) (the default) — it must
// neither rewrite a legacy hostname to the region-less primary nor touch the
// DNS zone. Without this gate a reconcile tick could rewrite servers.hostname
// on a box where no real DNS record backs the new form.
func TestReconcileDNSInertWhenDisabled(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	// SetRegionlessHostnames NOT called — stays false (default).
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", PublicHost: "eu.truetick.gg", PublicIP: "5.6.7.8"},
	})
	fc.m["legacyone"] = store.Server{
		ID: "legacyone", Hostname: "legacyone.eu.truetick.gg", Container: "mc_legacyone",
		AccountID: "acc1", NodeID: "eu-1",
	}

	if err := svc.ReconcileDNS(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	srv, ok := fc.m["legacyone"]
	if !ok {
		t.Fatal("server disappeared from cache")
	}
	if srv.Hostname != "legacyone.eu.truetick.gg" {
		t.Fatalf("hostname rewritten while disabled: %q", srv.Hostname)
	}
	if len(srv.HostnameAliases) != 0 {
		t.Fatalf("aliases added while disabled: %+v", srv.HostnameAliases)
	}
	if len(dns.Records) != 0 || len(dns.Upserts) != 0 || len(dns.Deletes) != 0 {
		t.Fatalf("DNS zone touched while disabled: records=%+v upserts=%+v deletes=%+v", dns.Records, dns.Upserts, dns.Deletes)
	}
}

// TestReconcileDNSSweepSparesForeignControlPlane: one Cloudflare zone can be
// shared (truetick.gg covers dev.truetick.gg). A record stamped by ANOTHER
// control-plane must survive our sweep — before the marker was domain-scoped
// each side treated the other's records as orphans (its own server list does
// not contain the other's servers) and deleted them.
func TestReconcileDNSSweepSparesForeignControlPlane(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	// Ours, orphaned → swept.
	dns.Records["ghost.truetick.gg"] = "9.9.9.9"
	dns.Comments["ghost.truetick.gg"] = clouddns.MarkerFor("truetick.gg")
	// Written by the DEV control-plane on the SAME zone → must survive.
	dns.Records["other.dev.truetick.gg"] = "5.5.5.5"
	dns.Comments["other.dev.truetick.gg"] = clouddns.MarkerFor("dev.truetick.gg")
	// Unmanaged infra → must survive.
	dns.Records["www.truetick.gg"] = "1.1.1.1"
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na.truetick.gg", PublicIP: "1.2.3.4"},
	})

	if err := svc.ReconcileDNS(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := dns.Records["ghost.truetick.gg"]; ok {
		t.Fatal("our own orphan was not swept")
	}
	if _, ok := dns.Records["other.dev.truetick.gg"]; !ok {
		t.Fatal("foreign control-plane record was swept — zone-sharing is unsafe")
	}
	if _, ok := dns.Records["www.truetick.gg"]; !ok {
		t.Fatal("unmanaged infra record was swept")
	}
}

// A renamed server's former primary is a HOLD (ADR-0083): it must keep an A
// record for the hold's lifetime, pinned with the alias-pin comment so this
// same reconcile's orphan sweep — which deletes only its own marker — can never
// take it. Without this the old address dies 15 minutes after the rename.
func TestReconcileDNSKeepsHeldNamePinned(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{{ID: "eu-5", Region: "eu", State: "active", PublicHost: "eu5.truetick.gg", PublicIP: "203.0.113.50"}})
	fc.m["quince"] = store.Server{
		ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", AccountID: "acc1", NodeID: "eu-5",
		HostnameAliases: []string{"maple.truetick.gg"},
	}
	// The record as it stood before the rename: ours, carrying the sweep marker.
	dns.Records["maple.truetick.gg"] = "203.0.113.50"
	dns.Comments["maple.truetick.gg"] = clouddns.MarkerFor("truetick.gg")

	if err := svc.ReconcileDNS(context.Background()); err != nil {
		t.Fatal(err)
	}
	if dns.Records["maple.truetick.gg"] != "203.0.113.50" {
		t.Fatalf("held name lost its record: %+v", dns.Records)
	}
	if dns.Comments["maple.truetick.gg"] != clouddns.AliasPinComment {
		t.Fatalf("held name comment = %q, want the alias pin", dns.Comments["maple.truetick.gg"])
	}
	if dns.Records["quince.truetick.gg"] != "203.0.113.50" {
		t.Fatalf("primary missing: %+v", dns.Records)
	}
}
