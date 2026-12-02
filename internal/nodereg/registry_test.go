package nodereg

import (
	"context"
	"errors"
	"testing"

	"mchost/internal/cluster"
	"mchost/internal/store"
)

// stubNode satisfies cluster.NodeClient by embedding a nil interface. These
// tests only wire/unwire it — they never call its methods — so the nil embed
// is safe (a call would panic, signalling a test that overreached).
type stubNode struct{ cluster.NodeClient }

// fakeRouter records AddNode/RemoveNode and exposes the current node map.
type fakeRouter struct{ nodes map[string]cluster.NodeClient }

func newFakeRouter() *fakeRouter                               { return &fakeRouter{nodes: map[string]cluster.NodeClient{}} }
func (f *fakeRouter) AddNode(id string, nc cluster.NodeClient) { f.nodes[id] = nc }
func (f *fakeRouter) RemoveNode(id string)                     { delete(f.nodes, id) }
func (f *fakeRouter) Nodes() map[string]cluster.NodeClient {
	out := make(map[string]cluster.NodeClient, len(f.nodes))
	for k, v := range f.nodes {
		out[k] = v
	}
	return out
}

// fakeStore is an in-memory NodeStore.
type fakeStore struct {
	nodes   map[string]store.Node
	upserts int
}

func (f *fakeStore) ListNodes(_ context.Context) ([]store.Node, error) {
	out := make([]store.Node, 0, len(f.nodes))
	for _, n := range f.nodes {
		out = append(out, n)
	}
	return out, nil
}
func (f *fakeStore) GetNode(_ context.Context, id string) (store.Node, error) {
	n, ok := f.nodes[id]
	if !ok {
		return store.Node{}, errors.New("not found")
	}
	return n, nil
}
func (f *fakeStore) UpsertNode(_ context.Context, n store.Node) error {
	f.nodes[n.ID] = n
	f.upserts++
	return nil
}

// fakeRefresher records SetNodeRegistry calls.
type fakeRefresher struct {
	last  []store.Node
	calls int
}

func (f *fakeRefresher) SetNodeRegistry(nodes []store.Node) { f.last = nodes; f.calls++ }

func TestRemoveUnwiresClosesConnAndRefreshes(t *testing.T) {
	fr := newFakeRouter()
	fs := &fakeStore{nodes: map[string]store.Node{}}
	ref := &fakeRefresher{}
	closed := map[string]bool{}
	reg := New(Config{
		Router:    fr,
		Store:     fs,
		Refresher: ref,
		Dial: func(n store.Node) (cluster.NodeClient, func() error, error) {
			return stubNode{}, func() error { closed[n.ID] = true; return nil }, nil
		},
		LocalNodeID: "na-1",
	})

	n := store.Node{ID: "eu-7", Kind: "remote", Endpoint: "eu:9091", State: "active"}
	if err := reg.Add(context.Background(), n); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := reg.Remove(context.Background(), "eu-7"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, ok := fr.nodes["eu-7"]; ok {
		t.Fatal("node still wired after Remove")
	}
	if !closed["eu-7"] {
		t.Fatal("conn not closed on Remove")
	}
	if ref.calls != 2 { // one for Add, one for Remove
		t.Fatalf("SetNodeRegistry calls = %d, want 2", ref.calls)
	}
}

func TestRemoveNeverUnwiresLocalNode(t *testing.T) {
	fr := newFakeRouter()
	fr.AddNode("na-1", stubNode{}) // local node, seeded into Router at construction
	ref := &fakeRefresher{}
	reg := New(Config{
		Router:    fr,
		Store:     &fakeStore{nodes: map[string]store.Node{}},
		Refresher: ref,
		Dial: func(n store.Node) (cluster.NodeClient, func() error, error) {
			return stubNode{}, func() error { return nil }, nil
		},
		LocalNodeID: "na-1",
	})
	if err := reg.Remove(context.Background(), "na-1"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, ok := fr.nodes["na-1"]; !ok {
		t.Fatal("local node was unwired — must never happen")
	}
	if ref.calls != 1 {
		t.Fatalf("SetNodeRegistry calls = %d, want 1 (refresh must run even for the guarded local node)", ref.calls)
	}
}

func TestAddWiresPersistsSeedsAndRefreshes(t *testing.T) {
	fr := newFakeRouter()
	fs := &fakeStore{nodes: map[string]store.Node{}}
	ref := &fakeRefresher{}
	seeded := map[string]bool{}
	reg := New(Config{
		Router:    fr,
		Store:     fs,
		Refresher: ref,
		Dial: func(n store.Node) (cluster.NodeClient, func() error, error) {
			return stubNode{}, func() error { return nil }, nil
		},
		SeedLive:    func(id string) { seeded[id] = true },
		LocalNodeID: "na-1",
	})

	n := store.Node{ID: "eu-7", Region: "eu", Kind: "remote", Endpoint: "eu:9091", State: "active"}
	if err := reg.Add(context.Background(), n); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, ok := fr.nodes["eu-7"]; !ok {
		t.Fatal("node not wired into router")
	}
	if fs.upserts != 1 {
		t.Fatalf("UpsertNode calls = %d, want 1", fs.upserts)
	}
	if !seeded["eu-7"] {
		t.Fatal("liveness not seeded")
	}
	if ref.calls != 1 {
		t.Fatalf("SetNodeRegistry calls = %d, want 1", ref.calls)
	}
	if len(ref.last) != 1 || ref.last[0].ID != "eu-7" {
		t.Fatalf("refresh got %d node(s), want 1 with ID eu-7", len(ref.last))
	}
}

func TestReconcileWiresDesiredSkipsLocalKeepsDown(t *testing.T) {
	fr := newFakeRouter()
	fr.AddNode("na-1", stubNode{}) // local node
	fs := &fakeStore{nodes: map[string]store.Node{
		"na-1": {ID: "na-1", Kind: "local", State: "active"},
		"eu-1": {ID: "eu-1", Kind: "remote", Endpoint: "eu1:9091", State: "active"},
		"eu-2": {ID: "eu-2", Kind: "remote", Endpoint: "eu2:9091", State: "down"},
		"eu-3": {ID: "eu-3", Kind: "remote", Endpoint: "eu3:9091", State: "terminated"},
	}}
	reg := New(Config{
		Router:    fr,
		Store:     fs,
		Refresher: &fakeRefresher{},
		Dial: func(n store.Node) (cluster.NodeClient, func() error, error) {
			return stubNode{}, func() error { return nil }, nil
		},
		LocalNodeID: "na-1",
	})
	if err := reg.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	// active + down remote nodes wired; local untouched.
	for _, id := range []string{"na-1", "eu-1", "eu-2"} {
		if _, ok := fr.nodes[id]; !ok {
			t.Fatalf("node %s should be wired", id)
		}
	}
	// terminated remote node not wired.
	if _, ok := fr.nodes["eu-3"]; ok {
		t.Fatal("terminated node eu-3 must not be wired")
	}
}

func TestReconcileUnwiresTerminated(t *testing.T) {
	fr := newFakeRouter()
	fs := &fakeStore{nodes: map[string]store.Node{
		"eu-1": {ID: "eu-1", Kind: "remote", Endpoint: "eu1:9091", State: "active"},
	}}
	closed := map[string]bool{}
	reg := New(Config{
		Router:    fr,
		Store:     fs,
		Refresher: &fakeRefresher{},
		Dial: func(n store.Node) (cluster.NodeClient, func() error, error) {
			return stubNode{}, func() error { closed[n.ID] = true; return nil }, nil
		},
		LocalNodeID: "na-1",
	})
	if err := reg.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile 1: %v", err)
	}
	if _, ok := fr.nodes["eu-1"]; !ok {
		t.Fatal("eu-1 should be wired after first reconcile")
	}
	// eu-1 becomes terminated → second reconcile unwires + closes conn.
	fs.nodes["eu-1"] = store.Node{ID: "eu-1", Kind: "remote", Endpoint: "eu1:9091", State: "terminated"}
	if err := reg.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile 2: %v", err)
	}
	if _, ok := fr.nodes["eu-1"]; ok {
		t.Fatal("eu-1 should be unwired after termination")
	}
	if !closed["eu-1"] {
		t.Fatal("eu-1 conn not closed on unwire")
	}
}

func TestReconcileDialFailureNonFatal(t *testing.T) {
	fr := newFakeRouter()
	fs := &fakeStore{nodes: map[string]store.Node{
		"eu-1": {ID: "eu-1", Kind: "remote", Endpoint: "bad:9091", State: "active"},
	}}
	var gotErrID string
	reg := New(Config{
		Router:    fr,
		Store:     fs,
		Refresher: &fakeRefresher{},
		Dial: func(n store.Node) (cluster.NodeClient, func() error, error) {
			return nil, nil, errors.New("dial failed")
		},
		OnErr:       func(id string, _ error) { gotErrID = id },
		LocalNodeID: "na-1",
	})
	if err := reg.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile must not be fatal on dial failure: %v", err)
	}
	if gotErrID != "eu-1" {
		t.Fatalf("OnErr nodeID = %q, want eu-1", gotErrID)
	}
	if _, ok := fr.nodes["eu-1"]; ok {
		t.Fatal("eu-1 must NOT be wired after dial failure")
	}
}
