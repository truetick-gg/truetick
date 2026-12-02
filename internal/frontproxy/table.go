// Package frontproxy is the per-region Minecraft front-proxy: a thin L4 router
// that splices a player to the node currently hosting their server, using a
// locally-cached region route map refreshed from control. It does not wake
// servers or run status logic — the node's own edge does that. The one reply
// it writes itself is for an address it cannot route anywhere, and that
// reply is the node edge's own (proxy.Refuse), byte for byte.
package frontproxy

import (
	"context"
	"sync/atomic"

	"mchost/internal/protocol"
)

// RouteTable is a concurrent-safe hostname → node-addr map, replaced atomically.
// Keys and lookups both go through protocol.RoutingHost, so a name routes here
// exactly as it does on the node edge (case, SRV trailing dot, FML tail).
type RouteTable struct {
	m atomic.Pointer[map[string]string]
	// loaded turns true on the first Set: before it, an empty table means
	// "routes not fetched yet", not "no such host".
	loaded atomic.Bool
}

// NewRouteTable returns an empty table.
func NewRouteTable() *RouteTable {
	t := &RouteTable{}
	empty := map[string]string{}
	t.m.Store(&empty)
	return t
}

// Set atomically replaces the full route map. The caller must not mutate routes
// after passing it in.
func (t *RouteTable) Set(routes map[string]string) {
	keyed := make(map[string]string, len(routes))
	for host, addr := range routes {
		keyed[protocol.RoutingHost(host)] = addr
	}
	t.m.Store(&keyed)
	t.loaded.Store(true)
}

// Loaded reports whether the table has been set at least once. A miss on a
// table that never loaded says nothing about whether the host exists.
func (t *RouteTable) Loaded() bool { return t.loaded.Load() }

// Lookup returns the node addr for a hostname. Pass the raw handshake
// address: RoutingHost is applied here, once, exactly as the node edge
// applies it to the same bytes.
func (t *RouteTable) Lookup(hostname string) (string, bool) {
	m := *t.m.Load()
	addr, ok := m[protocol.RoutingHost(hostname)]
	return addr, ok
}

// Refresh fetches a fresh map and replaces the table; on fetch error the table
// is left unchanged.
func (t *RouteTable) Refresh(ctx context.Context, fetch func(context.Context) (map[string]string, error)) error {
	routes, err := fetch(ctx)
	if err != nil {
		return err
	}
	t.Set(routes)
	return nil
}
