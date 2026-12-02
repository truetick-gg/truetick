package main

import (
	"context"
	"strings"

	"mchost/internal/edgesvc"
	"mchost/internal/lifecycle"
	"mchost/internal/mcver"
	"mchost/internal/servericon"
	"mchost/internal/store"
)

// proxyHeaderWanted is the single gate deciding whether to speak PROXY protocol v2
// to a server's backend. It is driven ONLY by the node's toBackend flag and the
// backend being a non-modpack Paper-family core (Paper/Purpur/vanilla). Both the
// readiness probe (WantsProxyHeader) and the edge's per-server emit flag
// (Resolved.ProxyProtoCapable, delivered over EdgeService) route through this, so
// the decision lives solely in the NODE config — the edge cannot diverge from it.
// This closes the "toBackend duplicated across node+edge configs" outage hazard:
// the edge always offers the header (ProxyProtocolOut=true) and defers the per-
// server choice to this node-computed flag. Matches provision.paperFamilyProxyProto
// (the patch-write gate) so patch, probe, and emit never disagree — including its
// version half: an empty srv.Version resolves to the node's dataPlane.defaultVersion
// here exactly as provision.serverVersion resolves it there.
func proxyHeaderWanted(toBackend bool, srv store.Server, defaultVersion string) bool {
	if srv.Version == "" {
		srv.Version = defaultVersion
	}
	return toBackend && paperFamilyProxyCapable(srv)
}

// wakeJoinBlocked decides whether a player join must NOT wake this server:
// wake_on_join is off AND the server is not already up or coming up. Joins to
// a running server are always allowed (it's not a wake), and joins during an
// owner-initiated boot ("starting") must not be kicked. Reviving a stopping
// server IS a wake → blocked. SINGLE decision point for both the control
// (main.go) and agent (agent.go) edge adapters — do not fork this logic.
func wakeJoinBlocked(wakeOnJoin bool, st lifecycle.State) bool {
	return !wakeOnJoin && st != lifecycle.StateRunning && st != lifecycle.StateStarting
}

// limboCapable reports whether the backend can host a limbo wait: the server
// must accept the post-wake Transfer packet, which needs a paper-family or
// vanilla build on MC >= 1.20.5 (provision enforces accepts-transfers=true
// each boot for exactly this set). Fail-closed on unknown types/versions.
func limboCapable(typ, version string) bool {
	switch strings.ToUpper(typ) {
	case "PAPER", "PURPUR", "VANILLA":
	default:
		return false
	}
	return mcver.AtLeast(version, 1, 20, 5)
}

// edgeResolverFuncs adapts three funcs to edgesvc.Resolver. Replaces the
// single-method edgeResolverFunc now that the interface carries the
// port-routed lookup path (ResolveID) and the port enumeration
// (NetworkPortBindings) alongside ResolveHost (server-networks phase 1b).
type edgeResolverFuncs struct {
	resolveHost         func(host string) (edgesvc.Resolved, bool)
	resolveID           func(id string) (edgesvc.Resolved, bool)
	networkPortBindings func() []edgesvc.PortBinding
}

func (f edgeResolverFuncs) ResolveHost(h string) (edgesvc.Resolved, bool) { return f.resolveHost(h) }
func (f edgeResolverFuncs) ResolveID(id string) (edgesvc.Resolved, bool)  { return f.resolveID(id) }
func (f edgeResolverFuncs) NetworkPortBindings() []edgesvc.PortBinding {
	return f.networkPortBindings()
}

// networkPortBindingsForNode filters servers to this node's own (nodeID == ""
// means no filter, matching the "" convention used by serversOnNode/running
// elsewhere in main.go) and returns a PortBinding for every one with an
// allocated network_port (server-networks phase 1b, ADR-0050) AND every one
// with an allocated external_backend_port (external-backend-port work, phase
// 2) — only THIS node's edge process can bind these ports; a remote node's
// servers report their own port bindings via their own EdgeService. The
// external_backend_port binding is marked Public:true so the edge binds it on
// 0.0.0.0 instead of the usual loopback+docker0 set (this is the control-node
// half of the two-path invariant — the agent-node half is
// clustersvc.AgentStore.NetworkPortBindings, Task 2).
func networkPortBindingsForNode(servers []store.Server, nodeID string) []edgesvc.PortBinding {
	out := []edgesvc.PortBinding{}
	for _, s := range servers {
		if nodeID != "" && s.NodeID != nodeID {
			continue
		}
		if s.NetworkPort > 0 {
			out = append(out, edgesvc.PortBinding{Port: s.NetworkPort, ServerID: s.ID})
		}
		if s.ExternalBackendPort > 0 {
			out = append(out, edgesvc.PortBinding{Port: s.ExternalBackendPort, ServerID: s.ID, Public: true})
		}
	}
	return out
}

// edgeWakerFuncs adapts a pair of funcs to edgesvc.Waker.
type edgeWakerFuncs struct {
	ensure func(context.Context, string) (string, error)
	wake   func(string)
}

func (w edgeWakerFuncs) EnsureRunning(ctx context.Context, id string) (string, error) {
	return w.ensure(ctx, id)
}
func (w edgeWakerFuncs) Wake(id string) { w.wake(id) }

// networkMemberForwardingSecret reads proxyID's forwarding secret from local
// disk (server-networks phase 1c) — the SINGLE decision point shared by
// BOTH the control (main.go) and agent (agent.go) EdgeService adapters, so
// the read itself (path + trim, via readProxyForwardingSecret) can never
// silently diverge between the two (the class of bug that bit region-less
// hostnames: two copies of "read local state" drifting apart). The two
// adapters differ only in how they find proxyID in the first place — main.go
// looks it up in Postgres via the cache, agent.go reads it off the
// already-synced ServerSpec, since the agent is DB-less.
//
// wireSecret gates the port-routed ResolveID path only: callers on the
// Resolve (hostname) path must pass false, since a private network member
// never resolves a forwarded session by hostname (1b) — there is nothing to
// verify there. Every failure (wireSecret false, empty proxyID, missing/
// unreadable file) is a silent nil, never an error: resolving a backend must
// not fail just because its network's forwarding secret happens to be
// momentarily unavailable (network just created, proxy container hasn't
// booted yet).
func networkMemberForwardingSecret(wireSecret bool, dataRoot, proxyID string) []byte {
	if !wireSecret || proxyID == "" {
		return nil
	}
	b, err := readProxyForwardingSecret(dataRoot, proxyID)
	if err != nil {
		return nil
	}
	return b
}

// sleepFavicon is the icon a node hands its edge for the synthetic sleep ping
// (ADR-0080): the server's own server-icon.png off THIS node's disk — the
// file Paper will load on its next start, whoever wrote it (panel, file
// manager, SFTP, a move). Nothing for a running server (its ping is forwarded
// to Paper, which sends its own), nothing for a server whose data lives on
// another node (a directory left behind by a move must not speak for it),
// nothing when the loader finds no usable icon.
func sleepFavicon(icons *servericon.Loader, dataRoot, localNode, serverNode, id string, running bool) []byte {
	if running || icons == nil || serverNode != localNode {
		return nil
	}
	b, _ := icons.Load(dataRoot, id)
	return b
}
