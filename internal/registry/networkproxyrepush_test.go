package registry

import (
	"context"
	"sort"
	"testing"

	"mchost/internal/store"
)

// The whole-branch review's C4: NetworkMembers lives ONLY in the proxy's
// spec, so every mutation that changes a network's composition has to repush
// the PROXY, not just the row it wrote. Before this, only SetNetworkAuthMode
// did. Everything else moved server_networks.config_changed_at — which is
// what makes the panel say "network configuration changed after this proxy
// last started" — and then left the proxy's spec carrying the OLD
// composition. The owner restarts on the panel's advice, the agent re-renders
// from a member list older than the change, and the panel then reports the
// two as reconciled.
//
// Each test below drives one such mutation through the write-through wrapper
// and asserts the proxy id appears among the repushed specs.

func repushFixture() *memStore {
	return &memStore{
		m: map[string]store.Server{
			"px-eu": {ID: "px-eu", Hostname: "px.example.gg", Container: "mc_px-eu", State: "hibernated", Type: "VELOCITY", NodeID: "eu-1", NetworkID: "net-1"},
			"b1":    {ID: "b1", Hostname: "b1.example.gg", Container: "mc_b1", State: "hibernated", Type: "PAPER", NodeID: "eu-1", NetworkID: "net-1", NetworkPort: 30001},
			"fresh": {ID: "fresh", Hostname: "fresh.example.gg", Container: "mc_fresh", State: "hibernated", Type: "PAPER", NodeID: "eu-1"},
		},
		networkAuthModes:   map[string]string{"net-1": "offline"},
		networkProxyByNode: map[string]map[string]string{"net-1": {"eu-1": "px-eu"}},
	}
}

// putIDs drains ch and returns the ids of every "put" event, sorted.
func putIDs(ch <-chan CacheEvent) []string {
	var ids []string
	for {
		select {
		case ev := <-ch:
			if ev.Kind == "put" {
				ids = append(ids, ev.ID)
			}
		default:
			sort.Strings(ids)
			return ids
		}
	}
}

func hasID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// Attaching a backend adds an entry to the proxy's [servers] block.
func TestAttachServerToNetworkRepushesProxy(t *testing.T) {
	ctx := context.Background()
	c, err := New(ctx, repushFixture())
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := c.Subscribe("")
	defer cancel()

	if _, err := c.AttachServerToNetwork(ctx, "fresh", "net-1", true, 30000, 30099); err != nil {
		t.Fatalf("AttachServerToNetwork: %v", err)
	}

	ids := putIDs(ch)
	if !hasID(ids, "px-eu") {
		t.Fatalf("repushed = %v, want the network's proxy px-eu among them: its [servers] block just gained a member", ids)
	}
}

// Detaching removes one — the more dangerous direction: a route left pointing
// at a backend that no longer answers.
func TestDetachFromNetworkRepushesProxy(t *testing.T) {
	ctx := context.Background()
	c, err := New(ctx, repushFixture())
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := c.Subscribe("")
	defer cancel()

	if _, err := c.SetServerNetwork(ctx, "b1", "", false); err != nil {
		t.Fatalf("SetServerNetwork detach: %v", err)
	}

	ids := putIDs(ch)
	if !hasID(ids, "px-eu") {
		t.Fatalf("repushed = %v, want px-eu: the proxy still routes to a backend that just left the network", ids)
	}
}

// Deleting a member's server row is a detach the owner never called — the
// store bumps config_changed_at for exactly that reason.
func TestDeleteServerRepushesNetworkProxy(t *testing.T) {
	ctx := context.Background()
	c, err := New(ctx, repushFixture())
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := c.Subscribe("")
	defer cancel()

	if err := c.DeleteServer(ctx, "b1"); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}

	ids := putIDs(ch)
	if !hasID(ids, "px-eu") {
		t.Fatalf("repushed = %v, want px-eu: the proxy still routes to a server that no longer exists", ids)
	}
}

// A member's [servers] key is its hostname's first label, so a rename changes
// what the proxy renders even though network_id never moves (the reason
// store.UpdateServerHostname touches config_changed_at at all).
func TestUpdateHostnameRepushesNetworkProxy(t *testing.T) {
	ctx := context.Background()
	c, err := New(ctx, repushFixture())
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := c.Subscribe("")
	defer cancel()

	if _, err := c.UpdateHostname(ctx, "b1", "renamed.example.gg", nil); err != nil {
		t.Fatalf("UpdateHostname: %v", err)
	}

	ids := putIDs(ch)
	if !hasID(ids, "px-eu") {
		t.Fatalf("repushed = %v, want px-eu: the member's [servers] key just changed", ids)
	}
}

// A rename on a server that is in no network must not fan out to anything —
// the repush is scoped to the network, not a blanket re-emit.
func TestUpdateHostnameOnUnnetworkedServerRepushesOnlyItself(t *testing.T) {
	ctx := context.Background()
	c, err := New(ctx, repushFixture())
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := c.Subscribe("")
	defer cancel()

	if _, err := c.UpdateHostname(ctx, "fresh", "other.example.gg", nil); err != nil {
		t.Fatalf("UpdateHostname: %v", err)
	}

	ids := putIDs(ch)
	if hasID(ids, "px-eu") {
		t.Fatalf("repushed = %v, must not touch a network this server is not in", ids)
	}
}
