package diagnose

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestAutoSnapshotNodeCooldownProtectsASinkingNode: when a NODE sinks, every
// server on it dips at once. Profiling all of them would finish off the node
// precisely when it is already struggling — a diagnostic tool that worsens
// the thing it diagnoses is not a diagnostic tool (spec §5).
func TestAutoSnapshotNodeCooldownProtectsASinkingNode(t *testing.T) {
	var runs int
	nodeOf := func(string) (string, bool) { return "eu-3", true } // all four servers share one node
	a := NewAutoSnapshotter(
		func(context.Context, string) (Snapshot, error) { runs++; return Snapshot{}, nil },
		func(context.Context, Snapshot) error { return nil },
		func(context.Context, string) (time.Time, bool, error) { return time.Time{}, false, nil },
		nodeOf,
		AutoConfig{PerServer: time.Hour, PerNode: 10 * time.Minute},
		func() time.Time { return time.Unix(0, 0) },
	)
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		a.OnDip(context.Background(), id)
	}
	if runs != 1 {
		t.Fatalf("ran %d diagnoses on one sinking node, want 1", runs)
	}
}

// TestAutoSnapshotPerServerCooldown: an hour-long dip must not produce twenty
// diagnoses of the same server.
func TestAutoSnapshotPerServerCooldown(t *testing.T) {
	var runs int
	now := time.Unix(0, 0)
	nodeOf := func(string) (string, bool) { return "eu-3", true }
	a := NewAutoSnapshotter(
		func(context.Context, string) (Snapshot, error) { runs++; return Snapshot{}, nil },
		func(context.Context, Snapshot) error { return nil },
		func(context.Context, string) (time.Time, bool, error) { return now, true, nil },
		nodeOf,
		AutoConfig{PerServer: time.Hour, PerNode: 0},
		func() time.Time { return now },
	)
	a.OnDip(context.Background(), "s1")
	if runs != 0 {
		t.Fatalf("ran %d, want 0 — a diagnosis taken just now must suppress the next", runs)
	}
}

// TestAutoSnapshotManualSuppressesAuto: the per-server cooldown reads the last
// diagnosis of ANY kind, so a manual run the owner just triggered blocks the
// automatic one (spec §5, third cooldown).
func TestAutoSnapshotManualSuppressesAuto(t *testing.T) {
	// LastFunc is deliberately kind-agnostic; assert it is queried at all.
	var asked bool
	nodeOf := func(string) (string, bool) { return "eu-3", true }
	a := NewAutoSnapshotter(
		func(context.Context, string) (Snapshot, error) { return Snapshot{}, nil },
		func(context.Context, Snapshot) error { return nil },
		func(context.Context, string) (time.Time, bool, error) { asked = true; return time.Time{}, false, nil },
		nodeOf,
		AutoConfig{PerServer: time.Hour}, func() time.Time { return time.Unix(0, 0) },
	)
	a.OnDip(context.Background(), "s1")
	if !asked {
		t.Fatal("the per-server cooldown never consulted the last diagnosis — a manual run would not suppress an auto one")
	}
}

// TestAutoSnapshotUnknownNodeSkipsNodeCooldownButStillSnapshots is ruling R3:
// OnDip only ever receives a serverID (the collector's hot scrape path,
// collector.go ~284, carries no node id — see NodeForFunc's doc comment) and
// resolves the node itself, lazily, through the injected NodeForFunc. When
// that lookup answers ok=false (e.g. a race with the server being deleted,
// or a registry that has not caught up), the node-wide cooldown must be
// skipped rather than gated on some fabricated sentinel node id that could
// collide with a real one — and the snapshot must still be taken, gated
// only by the per-server/manual cooldown.
func TestAutoSnapshotUnknownNodeSkipsNodeCooldownButStillSnapshots(t *testing.T) {
	var runs int
	a := NewAutoSnapshotter(
		func(context.Context, string) (Snapshot, error) { runs++; return Snapshot{}, nil },
		func(context.Context, Snapshot) error { return nil },
		func(context.Context, string) (time.Time, bool, error) { return time.Time{}, false, nil },
		func(string) (string, bool) { return "", false },
		AutoConfig{PerServer: time.Hour, PerNode: time.Hour},
		func() time.Time { return time.Unix(0, 0) },
	)
	a.OnDip(context.Background(), "s1")
	a.OnDip(context.Background(), "s2")
	if runs != 2 {
		t.Fatalf("ran %d diagnoses with an unresolved node, want 2 — an unknown node must not silently gate other servers", runs)
	}
}

// TestAutoSnapshotNodeCooldownIsPerNode: two different nodes must not block
// each other — only servers that actually SHARE a node share its cooldown.
func TestAutoSnapshotNodeCooldownIsPerNode(t *testing.T) {
	var runs int
	nodeOf := func(serverID string) (string, bool) {
		if serverID == "s1" {
			return "eu-3", true
		}
		return "eu-4", true
	}
	a := NewAutoSnapshotter(
		func(context.Context, string) (Snapshot, error) { runs++; return Snapshot{}, nil },
		func(context.Context, Snapshot) error { return nil },
		func(context.Context, string) (time.Time, bool, error) { return time.Time{}, false, nil },
		nodeOf,
		AutoConfig{PerServer: time.Hour, PerNode: 10 * time.Minute},
		func() time.Time { return time.Unix(0, 0) },
	)
	a.OnDip(context.Background(), "s1")
	a.OnDip(context.Background(), "s2")
	if runs != 2 {
		t.Fatalf("ran %d diagnoses across two different nodes, want 2 — a node cooldown must not bleed across nodes", runs)
	}
}

// TestAutoSnapshotStampsServerIDWhenRunFuncOmitsIt: Router.Diagnose does not
// reliably fill Snapshot.ServerID — the remote-node leg (mapDiagnostic,
// internal/cluster/remote.go) builds its Snapshot straight from the wire
// DiagnosticSnapshot, which carries no server-id field at all, so a server
// on an agent node comes back with ServerID=="". RunServerDiagnostic
// (internal/api/diagnostics.go) already works around this by overwriting
// the store row's ServerID with its own request id instead of trusting the
// snapshot; OnDip must do the same, since a snapshot saved under the wrong
// (empty) server id would never show up on that server's diagnostics list —
// effectively lost evidence for every agent-node dip.
func TestAutoSnapshotStampsServerIDWhenRunFuncOmitsIt(t *testing.T) {
	var saved Snapshot
	a := NewAutoSnapshotter(
		func(context.Context, string) (Snapshot, error) { return Snapshot{NodeID: "eu-3"}, nil }, // ServerID deliberately omitted, as the remote leg does
		func(_ context.Context, snap Snapshot) error { saved = snap; return nil },
		func(context.Context, string) (time.Time, bool, error) { return time.Time{}, false, nil },
		func(string) (string, bool) { return "eu-3", true },
		AutoConfig{PerServer: time.Hour, PerNode: time.Hour},
		func() time.Time { return time.Unix(0, 0) },
	)
	a.OnDip(context.Background(), "s1")
	if saved.ServerID != "s1" {
		t.Fatalf("saved.ServerID = %q, want %q — the snapshot would be unattributable", saved.ServerID, "s1")
	}
}

// TestAutoSnapshotRunErrorNeverSaves: RunFunc's error means "unknown" (same
// contract as Router.Diagnose) — recording an empty Snapshot would read back
// as "we measured everything and it was clean," a fabricated alibi (rule 5).
func TestAutoSnapshotRunErrorNeverSaves(t *testing.T) {
	var saved bool
	a := NewAutoSnapshotter(
		func(context.Context, string) (Snapshot, error) { return Snapshot{}, errors.New("router: unknown node") },
		func(context.Context, Snapshot) error { saved = true; return nil },
		func(context.Context, string) (time.Time, bool, error) { return time.Time{}, false, nil },
		func(string) (string, bool) { return "eu-3", true },
		AutoConfig{PerServer: time.Hour, PerNode: time.Hour},
		func() time.Time { return time.Unix(0, 0) },
	)
	a.OnDip(context.Background(), "s1")
	if saved {
		t.Fatal("a failed diagnosis got saved — an empty Snapshot reads back as \"measured and clean\"")
	}
}
