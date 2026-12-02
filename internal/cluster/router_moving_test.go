package cluster

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// mutatingRouterOp is one Router entry point that WRITES into a server's data
// dir (or records a central-DB row about its bytes) while routing by serverID
// — i.e. through the registry cache, which still points at the SOURCE node
// for the whole span between servermove's transfer snapshot and the node_id
// flip. Those writes land in a directory the source cleanup then deletes:
// silent loss, no error surfaced (whole-branch review, IMPORTANT 3).
//
// The node-ADDRESSED methods (ImportServerDataToNode, ImportBackupToNode,
// DeprovisionOnNode) are deliberately absent: they name their node explicitly
// and are how the move itself writes to the target.
type mutatingRouterOp struct {
	name string
	call func(*Router) error
}

func mutatingRouterOps() []mutatingRouterOp {
	return []mutatingRouterOp{
		{"WriteFile", func(r *Router) error {
			return r.WriteFile(context.Background(), "s1", "server.properties", []byte("x"))
		}},
		{"CreateFile", func(r *Router) error {
			return r.CreateFile(context.Background(), "s1", "new.txt", []byte("x"))
		}},
		{"DeleteFile", func(r *Router) error { return r.DeleteFile(context.Background(), "s1", "world") }},
		{"ResetWorld", func(r *Router) error { return r.ResetWorld(context.Background(), "s1") }},
		{"RestoreBackup", func(r *Router) error { return r.RestoreBackup(context.Background(), "s1", "bk1") }},
		{"ImportWorld", func(r *Router) error { return r.ImportWorld(context.Background(), "s1", strings.NewReader("x")) }},
		// A world import in two phases (R-N4 B7b): both phases write — the
		// staging beside the data dir, then the swap. DiscardWorldImport is not
		// here: it only removes what an import staged (TestDiscardWorldImportGoesThroughAMove).
		{"StageWorldImport", func(r *Router) error {
			_, err := r.StageWorldImport(context.Background(), "s1", strings.NewReader("x"))
			return err
		}},
		{"CommitWorldImport", func(r *Router) error { return r.CommitWorldImport(context.Background(), "na-1", "s1") }},
		{"UploadMod", func(r *Router) error {
			return r.UploadMod(context.Background(), "s1", "mods/a.jar", strings.NewReader("x"), 1<<20, 1)
		}},
		{"RenamePath", func(r *Router) error { return r.RenamePath(context.Background(), "s1", "a", "b") }},
		{"Mkdir", func(r *Router) error { return r.Mkdir(context.Background(), "s1", "plugins") }},
		{"CopyPath", func(r *Router) error {
			_, err := r.CopyPath(context.Background(), "s1", "a", "b", 1<<20)
			return err
		}},
		{"ExtractArchive", func(r *Router) error {
			_, err := r.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 1<<20, 1000)
			return err
		}},
		// CreateBackup is the worst instance because it is AUTOMATED: the
		// nightly sweep inserts a CENTRAL row while the archive lands only on
		// the source — after servermove already enumerated the backup list —
		// producing exactly the "a row in the customer's backup list whose
		// bytes are gone" failure this codebase has already fixed once.
		// servermove uses CreateTransferSnapshot, a different method, so this
		// gate cannot deadlock the move that set it.
		{"CreateBackup", func(r *Router) error {
			_, err := r.CreateBackup(context.Background(), "s1", "")
			return err
		}},
		// Deprovision is the DESTRUCTIVE instance, and it was missing until
		// the final fix wave (IMPORTANT 5). The panel keeps Delete one click
		// away in the overflow menu throughout a move, and this branch turned
		// moves from an admin operation into a customer-triggered one whose
		// own copy ("it is offline until this finishes") is exactly the moment
		// a frustrated customer reaches for it. servermove.Move takes no
		// server lock, so a delete mid-move raced the pipeline: the container
		// and data dir on the SOURCE are removed from under a copy in flight.
		// The move's own source cleanup is unaffected — it goes through the
		// node-ADDRESSED DeprovisionOnNode, which does not resolve through
		// this gate.
		{"Deprovision", func(r *Router) error { return r.Deprovision(context.Background(), "s1") }},
	}
}

func movingTestRouter(t *testing.T, nc *captureNode) *Router {
	t.Helper()
	return NewRouter(
		func(string) (string, bool) { return "na-1", true },
		mapSpecOf(map[string]store.Server{"s1": {ID: "s1", RamMB: 2048}}),
		map[string]NodeClient{"na-1": nc},
	)
}

// TestRouterMutationsRefusedWhileMoving: before this gate, movingCheck was
// consulted in exactly ONE place (BeginInstall). Every other write routed
// straight to the source mid-transfer.
func TestRouterMutationsRefusedWhileMoving(t *testing.T) {
	for _, op := range mutatingRouterOps() {
		t.Run(op.name, func(t *testing.T) {
			nc := &captureNode{}
			r := movingTestRouter(t, nc)
			r.SetMovingCheck(func(serverID string) bool { return serverID == "s1" })

			err := op.call(r)
			if !errors.Is(err, lifecycle.ErrServerMoving) {
				t.Fatalf("err = %v, want errors.Is(err, lifecycle.ErrServerMoving)", err)
			}
			if len(nc.calls) != 0 {
				t.Fatalf("the node must never be reached while the server is moving, got %v", nc.calls)
			}
		})
	}
}

// Control: an unset or false-returning check must not block ordinary traffic.
func TestRouterMutationsProceedWhenNotMoving(t *testing.T) {
	for _, op := range mutatingRouterOps() {
		t.Run(op.name, func(t *testing.T) {
			nc := &captureNode{}
			r := movingTestRouter(t, nc)
			r.SetMovingCheck(func(string) bool { return false })
			if err := op.call(r); err != nil {
				t.Fatalf("%s must proceed when the server is not moving: %v", op.name, err)
			}
			// The op name IS the node-method name (see mutatingRouterOps'
			// table and captureNode's own c.mark(...) calls below): asserting
			// it, not just the count, is what catches a Router method
			// silently routed to the WRONG NodeClient call — e.g. CreateFile
			// forwarding to WriteFile, which would still show len==1 and
			// still proceed without error (review finding, S2b-2c Task 2:
			// this exact mutation passed the whole suite before this check).
			if len(nc.calls) != 1 || nc.calls[0] != op.name {
				t.Fatalf("want exactly one node call [%s], got %v", op.name, nc.calls)
			}

			nilCheck := movingTestRouter(t, &captureNode{})
			if err := op.call(nilCheck); err != nil {
				t.Fatalf("%s must proceed with no moving check wired at all: %v", op.name, err)
			}
		})
	}
}

// Every path that can START a container on a node must refuse while that node
// is draining — otherwise the container comes back on a box whose data is being
// copied away and which is about to be destroyed.
//
// EnsureRunning, StartAsync and Restart carried refuseIfDraining; RestartAsync
// did not (audit 2026-08-27). That is the asymmetry that matters most, because
// RestartAsync is the PANEL's path — RestartServer routes through it, while the
// gated Restart is only reached by admin tooling. So the owner could restart a
// server straight onto a draining node from the UI, while the same operation
// from an admin path was correctly refused.
func TestRestartAsyncRefusesOnDrainingNode(t *testing.T) {
	nc := &captureNode{}
	// specOf MUST resolve here: with emptySpecOf the call returns ErrUnknownNode
	// before the gate is ever consulted, and the test passes for the wrong
	// reason — green while the gate is missing.
	r := NewRouter(
		func(id string) (string, bool) { return "eu-burst-1", true },
		func(id string) (store.Server, bool) { return store.Server{ID: id, NodeID: "eu-burst-1"}, true },
		map[string]NodeClient{"eu-burst-1": nc},
	)
	r.SetDrainingCheck(func(nodeID string) bool { return nodeID == "eu-burst-1" })

	if err := r.RestartAsync(context.Background(), "s1"); err == nil {
		t.Fatal("RestartAsync succeeded on a draining node")
	}
	if len(nc.calls) != 0 {
		t.Errorf("the node was contacted anyway: %v", nc.calls)
	}
}

// Same gate, same wording as its blocking sibling: a node that is NOT draining
// must still be restartable.
func TestRestartAsyncAllowedOnHealthyNode(t *testing.T) {
	nc := &captureNode{}
	r := NewRouter(
		func(id string) (string, bool) { return "eu-1", true },
		func(id string) (store.Server, bool) { return store.Server{ID: id, NodeID: "eu-1"}, true },
		map[string]NodeClient{"eu-1": nc},
	)
	r.SetDrainingCheck(func(string) bool { return false })

	if err := r.RestartAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("RestartAsync on a healthy node: %v", err)
	}
}
