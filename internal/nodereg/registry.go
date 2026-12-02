// Package nodereg wires agent nodes into the control-plane Router at runtime,
// without a process restart. It owns the dial → wire → liveness-seed →
// api-registry-refresh sequence and the lifecycle of each node's gRPC
// connection (closed on unwire). It depends only on injected interfaces and
// closures so it imports neither grpc, genpb, nor internal/api.
package nodereg

import (
	"context"
	"sync"

	"mchost/internal/cluster"
	"mchost/internal/store"
)

// RouterAdmin is the subset of *cluster.Router that the registry mutates.
type RouterAdmin interface {
	AddNode(id string, nc cluster.NodeClient)
	RemoveNode(id string)
	Nodes() map[string]cluster.NodeClient
}

// NodeStore is the subset of *store.Store the registry reads/writes.
type NodeStore interface {
	ListNodes(ctx context.Context) ([]store.Node, error)
	GetNode(ctx context.Context, id string) (store.Node, error) // used by F3 bootstrap
	UpsertNode(ctx context.Context, n store.Node) error
}

// RegistryRefresher rebuilds the api region registry from the node list.
// *api.Service satisfies this via SetNodeRegistry.
type RegistryRefresher interface {
	SetNodeRegistry(nodes []store.Node)
}

// Dialer dials n.Endpoint and returns a NodeClient plus a closer for the
// underlying transport. Injected from main.go (which owns grpc + genpb).
type Dialer func(n store.Node) (cluster.NodeClient, func() error, error)

// Config carries the registry's injected dependencies.
type Config struct {
	Router      RouterAdmin
	Store       NodeStore
	Refresher   RegistryRefresher
	Dial        Dialer
	SeedLive    func(nodeID string)            // optional: seed liveness so the node-down ticker grants grace
	OnErr       func(nodeID string, err error) // optional: non-fatal wire-error sink (logging)
	LocalNodeID string                         // never unwired
}

// Registry wires/unwires nodes at runtime.
type Registry struct {
	cfg     Config
	mu      sync.Mutex
	closers map[string]func() error // nodeID → transport closer (only nodes this registry wired)
}

// New constructs a Registry.
func New(cfg Config) *Registry {
	return &Registry{cfg: cfg, closers: map[string]func() error{}}
}

// wire dials and registers n into the Router, tracks its closer, and seeds
// liveness. If n was already wired, the stale connection is closed first.
func (r *Registry) wire(n store.Node) error {
	nc, closer, err := r.cfg.Dial(n)
	if err != nil {
		return err
	}
	r.mu.Lock()
	old := r.closers[n.ID] // nil if not present
	r.closers[n.ID] = closer
	r.mu.Unlock()
	if old != nil {
		_ = old() // close stale transport outside the lock
	}

	r.cfg.Router.AddNode(n.ID, nc)
	if r.cfg.SeedLive != nil {
		r.cfg.SeedLive(n.ID)
	}
	return nil
}

// unwire removes a node from the Router and closes its transport. The local
// node is never unwired.
func (r *Registry) unwire(nodeID string) {
	if nodeID == r.cfg.LocalNodeID {
		return
	}
	r.cfg.Router.RemoveNode(nodeID)
	r.mu.Lock()
	closer := r.closers[nodeID] // nil if not present
	delete(r.closers, nodeID)
	r.mu.Unlock()
	if closer != nil {
		_ = closer() // close transport outside the lock
	}
}

// refresh rebuilds the api region registry from current DB state.
func (r *Registry) refresh(ctx context.Context) error {
	nodes, err := r.cfg.Store.ListNodes(ctx)
	if err != nil {
		return err
	}
	r.cfg.Refresher.SetNodeRegistry(nodes)
	return nil
}

// Add persists n, wires it into the Router, and refreshes the api registry.
// Used at runtime by fleet provisioning (F3) after a node has bootstrapped.
func (r *Registry) Add(ctx context.Context, n store.Node) error {
	if err := r.cfg.Store.UpsertNode(ctx, n); err != nil {
		return err
	}
	if err := r.wire(n); err != nil {
		return err
	}
	return r.refresh(ctx)
}

// Remove unwires nodeID from the Router (closing its transport) and refreshes
// the api registry. The caller sets the node's DB state (e.g. terminated)
// before calling. The local node is never unwired.
func (r *Registry) Remove(ctx context.Context, nodeID string) error {
	r.unwire(nodeID)
	return r.refresh(ctx)
}

// Reconcile brings the Router in line with the DB: it wires every desired
// node not yet wired and unwires every registry-managed node no longer
// desired, then refreshes the api registry. Desired nodes are remote, have an
// endpoint, and are not terminated (a "down" node stays wired to recover on
// its next heartbeat). Dial failures are non-fatal — reported via OnErr and
// retried on the next Reconcile. Used at startup and as the runtime re-sync
// primitive. Never unwires the local node.
func (r *Registry) Reconcile(ctx context.Context) error {
	nodes, err := r.cfg.Store.ListNodes(ctx)
	if err != nil {
		return err
	}
	desired := make(map[string]store.Node, len(nodes))
	for _, n := range nodes {
		if n.Kind == "remote" && n.Endpoint != "" && n.State != "terminated" {
			desired[n.ID] = n
		}
	}
	// Wire desired nodes not yet wired by this registry.
	for id, n := range desired {
		r.mu.Lock()
		_, wired := r.closers[id]
		r.mu.Unlock()
		if wired {
			continue
		}
		if werr := r.wire(n); werr != nil {
			if r.cfg.OnErr != nil {
				r.cfg.OnErr(id, werr)
			}
			continue
		}
	}
	// Unwire registry-managed nodes that are no longer desired.
	for _, id := range r.managedIDs() {
		if _, ok := desired[id]; !ok {
			r.unwire(id)
		}
	}
	return r.refresh(ctx)
}

// managedIDs returns the node ids this registry has wired.
func (r *Registry) managedIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.closers))
	for id := range r.closers {
		out = append(out, id)
	}
	return out
}
