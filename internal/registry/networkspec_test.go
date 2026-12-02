package registry

import (
	"context"
	"testing"

	"mchost/internal/store"
)

// netFixture builds a one-node network: a VELOCITY proxy and two Paper
// backends, plus the server_networks facts (auth mode, per-node proxy) that
// live outside the servers table and that store.toServer therefore never
// puts on a store.Server.
func netFixture() *memStore {
	return &memStore{
		m: map[string]store.Server{
			"px-eu": {ID: "px-eu", Type: "VELOCITY", NodeID: "eu-1", Hostname: "px.example.gg", NetworkID: "net-1"},
			"b1":    {ID: "b1", Type: "PAPER", NodeID: "eu-1", Hostname: "b1.example.gg", NetworkID: "net-1", NetworkPort: 30001},
			"b2":    {ID: "b2", Type: "PAPER", NodeID: "eu-1", Hostname: "b2.example.gg", NetworkID: "net-1", NetworkPort: 30002},
			// A member of the same network on ANOTHER node: must not leak into
			// eu-1's proxy composition.
			"b3": {ID: "b3", Type: "PAPER", NodeID: "na-1", Hostname: "b3.example.gg", NetworkID: "net-1", NetworkPort: 30001},
			// Not in any network at all.
			"solo": {ID: "solo", Type: "PAPER", NodeID: "eu-1", Hostname: "solo.example.gg"},
		},
		networkAuthModes:   map[string]string{"net-1": "offline"},
		networkProxyByNode: map[string]map[string]string{"net-1": {"eu-1": "px-eu"}},
	}
}

// A proxy's spec must carry its network's auth mode and the composition of
// its OWN node. This is the read every local start path makes; before the
// shared enrichment it returned the bare servers row, where all four fields
// are permanently zero — and both renderers read a zero NetworkAuthMode as
// "leave the managed block alone", so the render was a silent no-op.
func TestGetServerForSpecFillsProxyComposition(t *testing.T) {
	c, err := New(context.Background(), netFixture())
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := c.GetServerForSpec(context.Background(), "px-eu")
	if !ok {
		t.Fatal("proxy not found")
	}
	if srv.NetworkAuthMode != "offline" {
		t.Fatalf("NetworkAuthMode = %q, want offline — an empty mode makes the proxy render a no-op", srv.NetworkAuthMode)
	}
	if !srv.NetworkMembersComplete {
		t.Fatal("NetworkMembersComplete = false — an incomplete list makes the proxy render a no-op")
	}
	want := []store.NetworkMember{{Name: "b1", Port: 30001}, {Name: "b2", Port: 30002}}
	if len(srv.NetworkMembers) != len(want) {
		t.Fatalf("NetworkMembers = %+v, want %+v", srv.NetworkMembers, want)
	}
	for i, m := range want {
		if srv.NetworkMembers[i] != m {
			t.Fatalf("NetworkMembers[%d] = %+v, want %+v", i, srv.NetworkMembers[i], m)
		}
	}
}

// A backend's spec must carry the auth mode and the proxy id on its OWN node
// — the id its render joins with dataRoot to read forwarding.secret.
func TestGetServerForSpecFillsBackendAuthModeAndProxyID(t *testing.T) {
	c, err := New(context.Background(), netFixture())
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := c.GetServerForSpec(context.Background(), "b1")
	if !ok {
		t.Fatal("backend not found")
	}
	if srv.NetworkAuthMode != "offline" {
		t.Fatalf("NetworkAuthMode = %q, want offline", srv.NetworkAuthMode)
	}
	if srv.ProxyServerID != "px-eu" {
		t.Fatalf("ProxyServerID = %q, want px-eu", srv.ProxyServerID)
	}
	// A backend never carries a member list — that is the proxy's half.
	if len(srv.NetworkMembers) != 0 || srv.NetworkMembersComplete {
		t.Fatalf("backend must not carry a member list: members=%+v complete=%v", srv.NetworkMembers, srv.NetworkMembersComplete)
	}
}

// An unnetworked server must come back exactly as stored: online-mode there
// is the owner's own single-server setting, and a stray auth mode would make
// the backend renderer touch a file it has no business touching.
func TestGetServerForSpecLeavesUnnetworkedServerAlone(t *testing.T) {
	c, err := New(context.Background(), netFixture())
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := c.GetServerForSpec(context.Background(), "solo")
	if !ok {
		t.Fatal("server not found")
	}
	if srv.NetworkAuthMode != "" || srv.ProxyServerID != "" || srv.NetworkMembersComplete {
		t.Fatalf("unnetworked server was enriched: %+v", srv)
	}
}

// A proxy's composition is scoped to its own node: a member of the same
// network on a different node belongs to that node's proxy, and routing it
// through this one would send players at a port nothing listens on locally.
func TestGetServerForSpecScopesMembersToOwnNode(t *testing.T) {
	c, err := New(context.Background(), netFixture())
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := c.GetServerForSpec(context.Background(), "px-eu")
	for _, m := range srv.NetworkMembers {
		if m.Name == "b3" {
			t.Fatalf("member from another node leaked into the composition: %+v", srv.NetworkMembers)
		}
	}
}
