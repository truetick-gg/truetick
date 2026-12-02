package registry

import (
	"context"
	"testing"
	"time"

	"mchost/internal/store"
)

// TestServerDomainWriteThroughEmitsPutAndTracksAliasLifecycle is the
// regression test for Correction 1 of the custom-domains task 5 dispatch:
// every domain mutation must go through Cache (not the store directly) so
// the affected server's spec is repushed to its owning (possibly DB-less)
// agent immediately, and the byHost index must be kept in sync with the
// alias list at every step — not just gain new entries, but also DROP ones
// that stop being aliases, the same class of bug UpdateHostname's manual
// cleanup exists to avoid.
//
// Sequence: add (pending, not yet an alias) -> verify (becomes an alias,
// resolvable) -> remove (alias gone, must stop resolving immediately, not
// on the owning agent's next reconnect).
func TestServerDomainWriteThroughEmitsPutAndTracksAliasLifecycle(t *testing.T) {
	ctx := context.Background()
	const nodeID = "eu-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "s1.truetick.gg", AccountID: "acc-1", NodeID: nodeID, State: "hibernated"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	drainPut := func(step string) {
		t.Helper()
		select {
		case ev := <-ch:
			if ev.Kind != "put" || ev.ID != "s1" {
				t.Fatalf("%s: emitted %+v, want put/s1", step, ev)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s: no cache event emitted", step)
		}
	}

	// 1. Add: store.DomainPending is not yet an alias (store.AliasesWithDomains
	// only folds in verified domains) - it must not resolve - but the write
	// still goes through the cache and still emits, per Correction 1's
	// "emitting more often than strictly needed is cheap" guidance.
	if _, err := c.AddServerDomain(ctx, store.ServerDomain{
		Domain: "oaksmp.example", ServerID: "s1", AccountID: "acc-1", State: store.DomainPending,
	}); err != nil {
		t.Fatalf("AddServerDomain: %v", err)
	}
	drainPut("AddServerDomain")
	if _, ok := c.Resolve("oaksmp.example"); ok {
		t.Fatal("pending domain must not resolve yet")
	}

	// 2. Verify: the state transition to "verified" makes it an alias -
	// MUST resolve immediately, and MUST have repushed the owning agent's spec
	// (a DB-less agent never sees a store-direct write until it reconnects).
	if err := c.SetServerDomainState(ctx, "s1", "oaksmp.example", store.DomainVerified, ""); err != nil {
		t.Fatalf("SetServerDomainState verify: %v", err)
	}
	drainPut("SetServerDomainState(verified)")
	if b, ok := c.Resolve("oaksmp.example"); !ok || b.ID != "s1" {
		t.Fatalf("Resolve(oaksmp.example) after verify = %q, %v; want s1, true", b.ID, ok)
	}

	// 3. Remove: the domain is released. If Cache's byHost cleanup were
	// missing (the bug this task's refreshDomainAliasesAndEmit fixes vs. the
	// simpler put()+repushSpec() pair extra-ports/external-backend use),
	// oaksmp.example would keep resolving to s1's stale *Backend forever.
	if err := c.RemoveServerDomain(ctx, "s1", "oaksmp.example"); err != nil {
		t.Fatalf("RemoveServerDomain: %v", err)
	}
	drainPut("RemoveServerDomain")
	if _, ok := c.Resolve("oaksmp.example"); ok {
		t.Fatal("removed domain must stop resolving immediately, not just on next reconnect")
	}
}

// TestUpdateHostnameKeepsVerifiedCustomDomainResolvable is the regression
// test for I2 (whole-branch review): UpdateServerHostname's own
// RETURNING/toServer row never carries CustomDomains (a computed join over
// server_domains, not a real column — only GetServer/ListServers attach it),
// so indexing that row directly (as UpdateHostname used to) drops a verified
// custom domain's byHost entry on every hostname rewrite and never rebuilds
// it: putLocked only ever ADDS keys from the fresh Aliases list, and without
// CustomDomains that list is aliases-only. ReconcileDNS is the only
// production caller (dnsreconcile.go), triggered when a server is still on
// its legacy hostname — a narrow trigger, but exactly the class
// refreshDomainAliasesAndEmit exists to prevent, appearing in its own mirror.
func TestUpdateHostnameKeepsVerifiedCustomDomainResolvable(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "s1.eu.truetick.gg", NodeID: "eu-1", CustomDomains: []string{"oaksmp.example"}},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Resolve("oaksmp.example"); !ok {
		t.Fatal("setup: oaksmp.example must resolve before the rename")
	}

	if _, err := c.UpdateHostname(ctx, "s1", "s1.truetick.gg", []string{"s1.eu.truetick.gg"}); err != nil {
		t.Fatalf("UpdateHostname: %v", err)
	}

	if _, ok := c.Resolve("oaksmp.example"); !ok {
		t.Fatal("verified custom domain stopped resolving after UpdateHostname (I2)")
	}
	if _, ok := c.Resolve("s1.truetick.gg"); !ok {
		t.Fatal("new primary hostname must also resolve")
	}
	if _, ok := c.Resolve("s1.eu.truetick.gg"); !ok {
		t.Fatal("legacy hostname (now an alias) must also resolve")
	}
}

// TestAddServerDomainTakenDomainSurfacesErrDomainTaken proves the cache's
// AddServerDomain forwards store.ErrDomainTaken verbatim (rather than
// wrapping or swallowing it) - internal/api's AddServerDomain RPC depends on
// errors.Is(err, store.ErrDomainTaken) to answer AlreadyExists instead of
// Internal.
func TestAddServerDomainTakenDomainSurfacesErrDomainTaken(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "s1.truetick.gg", AccountID: "acc-1"},
		"s2": {ID: "s2", Hostname: "s2.truetick.gg", AccountID: "acc-2"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.AddServerDomain(ctx, store.ServerDomain{
		Domain: "shared.example", ServerID: "s1", AccountID: "acc-1", State: store.DomainPending,
	}); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	_, err = c.AddServerDomain(ctx, store.ServerDomain{
		Domain: "shared.example", ServerID: "s2", AccountID: "acc-2", State: store.DomainPending,
	})
	if err != store.ErrDomainTaken {
		t.Fatalf("second claim = %v, want store.ErrDomainTaken", err)
	}
}

// TestListAllServerDomainsDelegatesFleetWide proves ListAllServerDomains (the
// Task 6 re-verification sweep's own read — internal/api's ReconcileDomains
// has no per-server id to scope a plain ListServerDomains call to) returns
// every claimed domain across every server, not just one.
func TestListAllServerDomainsDelegatesFleetWide(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "s1.truetick.gg", AccountID: "acc-1"},
		"s2": {ID: "s2", Hostname: "s2.truetick.gg", AccountID: "acc-2"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.AddServerDomain(ctx, store.ServerDomain{
		Domain: "one.example", ServerID: "s1", AccountID: "acc-1", State: store.DomainPending,
	}); err != nil {
		t.Fatalf("add s1 domain: %v", err)
	}
	if _, err := c.AddServerDomain(ctx, store.ServerDomain{
		Domain: "two.example", ServerID: "s2", AccountID: "acc-2", State: store.DomainVerified,
	}); err != nil {
		t.Fatalf("add s2 domain: %v", err)
	}

	rows, err := c.ListAllServerDomains(ctx)
	if err != nil {
		t.Fatalf("ListAllServerDomains: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2 (one per server)", rows)
	}
	seen := map[string]string{}
	for _, r := range rows {
		seen[r.Domain] = r.ServerID
	}
	if seen["one.example"] != "s1" || seen["two.example"] != "s2" {
		t.Fatalf("rows = %+v, want one.example/s1 and two.example/s2", rows)
	}
}
