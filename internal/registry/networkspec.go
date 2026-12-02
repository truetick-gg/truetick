package registry

import (
	"context"
	"log"
	"strings"

	"mchost/internal/store"
)

// NetworkSource supplies the four network facts a ServerSpec must carry but
// the servers table itself does not hold. *Cache implements it; so does
// clustersvc's own ServerSource (a superset), which is why EnrichNetworkSpec
// can be the single implementation for BOTH spec-delivery paths.
type NetworkSource interface {
	GetServer(ctx context.Context, id string) (store.Server, bool)
	NetworkProxyForNode(ctx context.Context, networkID, nodeID string) (string, error)
	BackendsOnNode(ctx context.Context, networkID, nodeID string) ([]string, error)
	NetworkAuthMode(ctx context.Context, networkID string) (string, error)
}

// NetworkMemberName is the [servers] key a proxy renders into velocity.toml
// for a member: the backend hostname's first label, matching the panel's own
// slug (web/components/dashboard/NetworkManager.tsx).
func NetworkMemberName(hostname string) string {
	return strings.Split(hostname, ".")[0]
}

// EnrichNetworkSpec returns full with the network fields store.toServer never
// populates filled in from src: ProxyServerID, NetworkAuthMode, and (for a
// VELOCITY proxy) NetworkMembers + NetworkMembersComplete.
//
// It exists because there is more than one way a ServerSpec reaches an agent,
// and until the whole-branch review only ONE of them enriched (C2/C3):
//
//   - the WatchServers push (clustersvc.specForWatch) did this inline;
//   - every spec-carrying RPC (cluster/remote.go's StartAsync / Restart /
//     RestartAsync / Provision, i.e. the panel's own start and restart
//     buttons) built its spec straight from the store row, and the agent then
//     OVERWROTE its own enriched copy with it (clustersvc.AgentStore.Put
//     replaces the spec wholesale);
//   - the control node's own PreStart / reprovision / move paths read
//     store.GetServer directly, so on na-1 — a full data-plane node — the
//     renders were a no-op for every network member, always.
//
// Both renderers treat an empty NetworkAuthMode as "not sourced yet, leave
// the managed block alone" — a deliberate no-op, not an error. That makes a
// missed enrichment SILENT: the file is never touched, last_active_at moves
// anyway, and the panel then reports the configuration as applied. Hence: one
// function, called wherever a spec is built.
//
// Fail-open on every lookup, matching what specForWatch already did and what
// both renderers are built to survive: a store hiccup leaves the field at its
// zero value, which the renderers read as "leave it alone", never as "render
// something guessed". The one exception is the member list, where a PARTIAL
// answer is worse than none: any single miss taints the whole batch via
// NetworkMembersComplete=false, which makes the proxy render a no-op instead
// of silently dropping one region's route.
func EnrichNetworkSpec(ctx context.Context, src NetworkSource, full store.Server) store.Server {
	if full.NetworkID == "" {
		return full
	}
	// The proxy id a backend reads forwarding.secret from MUST be scoped to
	// the backend's OWN node (multi-region networks Task 5): stamping another
	// node's proxy makes the login die on HMAC verification with a clean log.
	// "" with a nil error is the honest "no proxy on this node yet" answer and
	// leaves the field empty.
	if proxyID, err := src.NetworkProxyForNode(ctx, full.NetworkID, full.NodeID); err != nil {
		log.Printf("networkspec: NetworkProxyForNode(%q, %q) for %q: %v", full.NetworkID, full.NodeID, full.ID, err)
	} else if proxyID != "" {
		full.ProxyServerID = proxyID
	}
	// Auth mode rides to BOTH sides (proxy AND backend), sourced fresh on
	// every build — never from full.NetworkAuthMode, which store.toServer
	// never populates. A lookup error must NOT guess "premium": it leaves ""
	// behind, the same "" both renderers treat as a safe no-op.
	if mode, err := src.NetworkAuthMode(ctx, full.NetworkID); err != nil {
		log.Printf("networkspec: NetworkAuthMode(%q) for %q: %v", full.NetworkID, full.ID, err)
	} else {
		full.NetworkAuthMode = mode
	}
	if full.Type != "VELOCITY" {
		return full
	}
	// Members are the backends on THIS proxy's OWN node (BackendsOnNode
	// already scopes to nodeID) — the same same-node invariant the proxy-id
	// lookup above relies on.
	ids, err := src.BackendsOnNode(ctx, full.NetworkID, full.NodeID)
	if err != nil {
		log.Printf("networkspec: BackendsOnNode(%q, %q) for proxy %q: %v", full.NetworkID, full.NodeID, full.ID, err)
		return full
	}
	members := make([]store.NetworkMember, 0, len(ids))
	complete := true
	for _, id := range ids {
		b, ok := src.GetServer(ctx, id)
		if !ok {
			log.Printf("networkspec: GetServer(%q) miss building network composition for proxy %q (network %q, node %q)", id, full.ID, full.NetworkID, full.NodeID)
			complete = false
			continue
		}
		members = append(members, store.NetworkMember{Name: NetworkMemberName(b.Hostname), Port: b.NetworkPort})
	}
	if complete {
		full.NetworkMembers = members
	}
	full.NetworkMembersComplete = complete
	return full
}

// GetServerForSpec is GetServer plus EnrichNetworkSpec: the read every path
// that is about to hand a store.Server to a provisioner — locally or as a
// ServerSpec over the wire — must use instead of GetServer.
//
// One carve-out, and only this one: the CPU-reconcile ticker in main()'s
// reconcile goroutine hands the row to Provisioner.ReconcileCPU alone, which
// reads RamMB/Type/Container to compute a cpu cap and renders no config at all.
// There the plain store row is both correct and cheaper — the enrichment would
// otherwise run for every networked server on every tick and be thrown away.
// Any path that can reach Spec or EnsureCurrent still MUST use
// GetServerForSpec; what a plain read costs those paths is two paragraphs down,
// and it is silent.
//
// Its callers on the control node are the four places a spec can start its
// journey (cmd/controlplane/main.go): the lifecycle PreStart hook that runs
// EnsureCurrent, the reconciler's reprovision (how a proxy whose container
// vanished comes back), the move pipeline's re-provision on the destination
// node, and the Router's specOf — which is what cluster/remote.go serialises
// onto the wire for StartAsync / Restart / RestartAsync / Provision, and what
// clustersvc.AgentStore.Put then makes the agent's WHOLE copy of the spec.
//
// All four used a plain GetServer until the whole-branch review (C2/C3), and
// that is what made the arc dead on the control node and dead across every
// panel-driven restart: NetworkAuthMode came back "" every time, and both
// renderers read "" as the legitimate "not sourced yet, leave the managed
// block alone" no-op. Nothing errored, last_active_at still moved, and the
// panel then reported the wiring as applied. By docs/ops/fleet.md the control
// node is na-1 — a full data-plane node with tenants.
//
// Kept separate from GetServer rather than folded into it: GetServer is on
// the hot path (ownServer calls it on every server-scoped RPC), and the
// enrichment costs up to three extra queries plus one per member. Only the
// spec paths need it, and only for a network member — an unnetworked server
// costs nothing extra here.
func (c *Cache) GetServerForSpec(ctx context.Context, id string) (store.Server, bool) {
	srv, ok := c.GetServer(ctx, id)
	if !ok {
		return store.Server{}, false
	}
	return EnrichNetworkSpec(ctx, c, srv), true
}
