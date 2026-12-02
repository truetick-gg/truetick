package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/api"
	"mchost/internal/lifecycle"
	"mchost/internal/rebalance"
	"mchost/internal/store"
)

// toRebalanceServer translates a store.Server row into the minimal shape
// internal/rebalance needs. ownerLastLogin is resolved separately (a join
// through users, not a column on servers — see rebalanceOwnerLogin) and
// passed in so this mapping stays pure and easily testable.
//
// State MUST survive this translation unmodified: rebalance.isAwake treats
// an unrecognized/empty state as AWAKE (see demand.go's package doc), so a
// translation bug that drops State would make the whole fleet look "hot" and
// the demand model would collapse (review finding #2, task-12 brief) — see
// TestToRebalanceServerPreservesState.
func toRebalanceServer(srv store.Server, ownerLastLogin *time.Time) rebalance.Server {
	return rebalance.Server{
		ID:               srv.ID,
		NodeID:           srv.NodeID,
		RamMB:            srv.RamMB,
		State:            srv.State,
		LastActiveAt:     srv.LastActiveAt,
		CreatedAt:        srv.CreatedAt,
		OwnerLastLoginAt: ownerLastLogin,
		DiskUsageMB:      srv.DiskUsageMB,
		NodeMovedAt:      srv.NodeMovedAt,
		Plan:             srv.Plan,
	}
}

// toRebalanceNode translates a store.Node + its live capacity snapshot +
// already-computed demand into the minimal shape internal/rebalance needs.
// All three ceilings use the SAME formulas admit() uses
// (internal/lifecycle/controller.go), read off the same snapshot the node
// itself reports:
//
//   - UsableRAMMB — the one shared RAM pool, checked for every plan alike
//     (controller.go:646); snap.RAMUsableMB IS Cap.RAMMB.
//   - UsableCPUs — the PAID ceiling, Cores-HeadroomCores-FreePoolCores
//     (controller.go:655); snap.CoresUsable is already Cores-HeadroomCores,
//     so the free pool is subtracted here.
//   - UsableFreeCPUs — the free-plan pool, Cap.FreePoolCores alone
//     (controller.go:651), which snap.FreePoolCores mirrors verbatim.
//
// The two cpu budgets are disjoint, so each demand figure has to arrive on
// its own axis too: a free-plan candidate judged against the paid ceiling can
// be sent to a node whose pool is full, where its next wake is refused with
// ErrFreePoolBusy (fix 2026-07-30).
//
// Both ceilings are only meaningful on a snapshot that actually carries the
// paid/free split — rebalanceSnapshotUsable is what decides that, and the
// caller checks it BEFORE reaching this translation.
func toRebalanceNode(n store.Node, snap lifecycle.CapacitySnapshot, demandRAMMB int, demandCPUs, demandFreeCPUs float64) rebalance.Node {
	return rebalance.Node{
		ID:             n.ID,
		Region:         n.Region,
		State:          n.State,
		UsableRAMMB:    snap.RAMUsableMB,
		UsableCPUs:     snap.CoresUsable - snap.FreePoolCores,
		UsableFreeCPUs: snap.FreePoolCores,
		DemandRAMMB:    demandRAMMB,
		DemandCPUs:     demandCPUs,
		DemandFreeCPUs: demandFreeCPUs,
	}
}

// rebalanceSnapshotUsable reports whether snap can be trusted to describe
// this node's two disjoint cpu budgets separately. It cannot when the node is
// on a build older than the 2026-07-24 paid/free wire split: PaidCoresUsed
// and FreeCoresUsed arrive as proto3 zeros while CoresUsed still reports real
// load, and BOTH axes then lie in the dangerous direction. The paid ceiling
// computes as CoresUsable-0, overstating capacity on exactly the node we
// understand least; and a free-plan server living there reads as demand
// against a zero pool — a permanent, unfixable breach (riskOf +Inf) that
// would have the loop evacuating real customers' servers on the strength of a
// wire artifact, and alerting on every cooldown when it finds nowhere to put
// them.
//
// So such a node is skipped for the tick — the same answer the loop already
// gives when a node's capacity is unavailable at all, and the honest one: we
// do not know this node's budgets, so we neither send servers to it nor take
// servers off it. The cost is that a genuinely at-risk node on an old build
// is not rebalanced; the log line at the skip says so, and the fix for that
// is to update the node.
//
// The detection itself is api.StaleCapacityShape — the SAME predicate
// migrateCapacityGate uses against the same wire defect. It degrades to the
// coarse combined budget rather than skipping, because it is answering one
// admin's one migrate request instead of choosing among nodes: one predicate,
// two policies. A second hand-written copy of that shape test is how the two
// would drift apart.
//
// What this does NOT catch, in either caller: the predicate needs
// CoresUsed > 0 to tell an old build apart from a genuinely empty node, and
// nothing on the wire distinguishes the two. So an IDLE node on an old build
// is modelled as if its snapshot were fine — with an overstated paid ceiling
// (CoresUsable-0), i.e. fail-OPEN as a target for paid candidates, while
// free-plan candidates see its pool as zero and stay out (fail-closed). The
// exposure is small in practice — an idle node really does have room — but it
// is real, and the honest answer is to keep node builds level rather than
// lean on that reasoning. Recorded in docs/ops/fleet.md beside the live-smoke
// precondition, where an operator meets the same defect.
func rebalanceSnapshotUsable(snap lifecycle.CapacitySnapshot) bool {
	return !api.StaleCapacityShape(snap)
}

// rebalanceBlockers derives rebalance.Blockers for a server from fields
// already on its store.Server row, plus one caller-supplied existence check
// for a per-server database (there is no boolean column for that — see
// GetServerDatabase).
//
// The derivation itself lives in api.MoveBlockers, not here: the admin
// MigrateServer handle and StartServer's reactive rescue must enforce exactly
// the same exclusions, and the whole-branch review of feat/node-rebalance
// found the rescue path enforcing none of them while this loop enforced all
// of them. One derivation, three callers — see MoveBlockers' doc comment.
// This wrapper stays because it is the loop's own named seam (and what
// TestRebalanceBlockersDerivesFromServerFields pins).
func rebalanceBlockers(srv store.Server, hasDatabase bool) rebalance.Blockers {
	return api.MoveBlockers(srv, hasDatabase)
}

// rebalanceOwnerLogin resolves a server's owner's last panel login
// (rebalance.Server.OwnerLastLoginAt — see demand.go's Hot doc), memoized
// per account within a single call so a node/tick with many servers under
// the same account does not repeat the same users lookup. A lookup error
// other than "no such user" is logged and treated as unknown (nil) — that is
// the SAFE direction here: it only makes a server look "cold" via this
// signal, and Hot has two other independent ways to still call it hot
// (currently awake, or recently active/never-started).
func rebalanceOwnerLogin(ctx context.Context, st *store.Store, cache map[string]*time.Time, accountID string) *time.Time {
	if v, ok := cache[accountID]; ok {
		return v
	}
	var login *time.Time
	if u, err := st.GetUserByAccount(ctx, accountID); err == nil {
		login = u.LastLoginAt
	} else if !errors.Is(err, pgx.ErrNoRows) {
		log.Printf("rebalance: owner lookup for account %q: %v", accountID, err)
	}
	cache[accountID] = login
	return login
}

// rebalanceServersForNode fetches every server assigned to nodeID —
// hibernated and install_failed included, not just running ones, since the
// whole point of Demand is to see load BEFORE it wakes (see demand.go's
// package doc) — and translates each into a rebalance.Server.
func rebalanceServersForNode(ctx context.Context, st *store.Store, nodeID string) ([]rebalance.Server, error) {
	rows, err := st.ListServersByNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	owners := make(map[string]*time.Time, len(rows))
	out := make([]rebalance.Server, 0, len(rows))
	for _, srv := range rows {
		out = append(out, toRebalanceServer(srv, rebalanceOwnerLogin(ctx, st, owners, srv.AccountID)))
	}
	return out, nil
}

// newRebalanceDeps wires internal/rebalance.Deps from the real store/router/
// mover/cpuTiers this process already built. Control-node only (called once
// from main, right after capwatch — see main.go): the loop needs the store
// directly, which agent/edge/frontproxy processes never construct.
//
// cpusPerServerFallback is the SAME fallback ListNodes' own Demand
// computation uses per node (snap.CpusPerServer) — here it is a single,
// deployment-wide value (cfg.DataPlane.CpusPerServer) because Deps.CPUsForRAM
// is one function shared across every hypothetical target PickTarget
// considers, not scoped to any one node's snapshot (review of task 12,
// Important 4: an earlier revision used a flat 1-core stand-in here instead
// of the real tiers, which could disagree with them by 2-4x and let
// PickTarget accept a target that would actually tip into CPU risk once it
// really received the server).
func newRebalanceDeps(st *store.Store, router capacityRouter, mover rebalanceMover, cpuTiers lifecycle.CPUTiers, cpusPerServerFallback float64, windows rebalance.Windows, notify func(subject, body string), logf func(format string, args ...any)) rebalance.Deps {
	return rebalance.Deps{
		ListNodes: func(ctx context.Context) ([]rebalance.Node, error) {
			storeNodes, err := st.ListNodes(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]rebalance.Node, 0, len(storeNodes))
			now := time.Now()
			for _, n := range storeNodes {
				snap, ok := router.CapacityForNode(n.ID)
				if !ok {
					continue // node unreachable/not yet connected this tick — skip, don't guess its capacity
				}
				if !rebalanceSnapshotUsable(snap) {
					// Same answer as !ok above, for the same reason: we cannot
					// read this node's two cpu budgets, so we neither send
					// servers to it nor take servers off it. See
					// rebalanceSnapshotUsable for what the wire reports here.
					logf("rebalance: node %s reports no paid/free core split (cores_used=%.1f) — skipping it this tick; it is on a pre-2026-07-24 build and its budgets cannot be modelled", n.ID, snap.CoresUsed)
					continue
				}
				servers, err := rebalanceServersForNode(ctx, st, n.ID)
				if err != nil {
					logf("rebalance: list servers on %s: %v", n.ID, err)
					continue
				}
				ramMB, paidCPUs, freeCPUs := rebalance.Demand(servers, windows, now, func(ramMB int) float64 {
					return cpuTiers.CPUsForRAM(ramMB, snap.CpusPerServer)
				})
				out = append(out, toRebalanceNode(n, snap, ramMB, paidCPUs, freeCPUs))
			}
			return out, nil
		},
		ListServers: func(ctx context.Context, nodeID string) ([]rebalance.Server, error) {
			return rebalanceServersForNode(ctx, st, nodeID)
		},
		Blockers: func(ctx context.Context, serverID string) (rebalance.Blockers, error) {
			srv, err := st.GetServer(ctx, serverID)
			if err != nil {
				return rebalance.Blockers{}, fmt.Errorf("rebalance: blockers: get server %q: %w", serverID, err)
			}
			hasDB := false
			if _, err := st.GetServerDatabase(ctx, serverID); err == nil {
				hasDB = true
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return rebalance.Blockers{}, fmt.Errorf("rebalance: blockers: check database for %q: %w", serverID, err)
			}
			return rebalanceBlockers(srv, hasDB), nil
		},
		MeasureMB: router.DirSizeMB,
		Move:      mover.Move,
		Notify:    notify,
		Logf:      logf,
		CPUsForRAM: func(ramMB int) float64 {
			return cpuTiers.CPUsForRAM(ramMB, cpusPerServerFallback)
		},
	}
}

// capacityRouter is the narrow slice of *cluster.Router the rebalance wiring
// needs — keeps this file's signatures testable/readable without importing
// the full Router type.
type capacityRouter interface {
	CapacityForNode(nodeID string) (lifecycle.CapacitySnapshot, bool)
	DirSizeMB(ctx context.Context, serverID string) (int64, bool, error)
}

// rebalanceMover is the narrow slice of *servermove.Mover the rebalance
// wiring needs.
type rebalanceMover interface {
	Move(ctx context.Context, serverID, fromNode, toNode string) error
}
