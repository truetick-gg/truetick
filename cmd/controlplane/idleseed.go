package main

import (
	"time"

	"mchost/internal/idle"
	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
)

// seedIdleMonitor syncs the idle monitor to the store's view of reality, in
// both directions. RUNNING servers are seeded so starts outside the proxy path
// (panel start, restart survivor) are idle-tracked and plan/timeout changes
// propagate — a one-shot seed leaves post-startup panel starts unmonitored
// (they run and bill forever; 2026-07-12 EU incident). HIBERNATED servers'
// entries are forgotten: an entry that outlives an external stop (bake
// warm-up, manual stop, billing enforcement) keeps accruing idle time, fires
// phantom Hibernates while the server sleeps, and shortens the NEXT session's
// timeout because Seed leaves a mid-countdown entry untouched. Called at
// startup AND from the reconcile ticker on both the control node and agent
// nodes. nodeID, when non-empty, never seeds a server owned by another node
// (the owning agent idles it) and forgets any entry this monitor holds for one:
// the edge's cold-join Wake and its session counts can create an entry for any
// id whose hostname reaches this node's edge, and this node's hibernator can
// only reach its own Docker (wake-edge F1, final review 2026-09-23).
func seedIdleMonitor(mon *idle.Monitor, servers []lifecycle.ServerRecord, nodeID string) {
	for _, s := range servers {
		if nodeID != "" && s.NodeID != nodeID {
			mon.Forget(s.ID)
			continue
		}
		switch s.State {
		case lifecycle.StateRunning:
			mon.Seed(s.ID, s.Plan == "flat", time.Duration(s.IdleTimeoutMinutes)*time.Minute)
		case lifecycle.StateHibernated:
			mon.Forget(s.ID)
		}
	}
}

// playerSourceFor builds the idle monitor's real-player signal from a collector's
// Latest. Shared by the control node and the agent so the gate cannot be fixed in
// one and forgotten in the other — both run their own monitor over their own local
// collector.
//
// The contract is (count, known), and "known" is the load-bearing half: the monitor
// hibernates on a known zero and falls back to its connection count when the answer
// is unknown. So the count only counts when `list` actually answered this pass.
// Without that gate a tickless core (Vanilla/Fabric) reports a fabricated zero —
// its count used to be discarded while Docker stats kept the sample fresh — and the
// monitor hibernates a server with real players on it (ADR-0048).
func playerSourceFor(latest func(id string) (serverstats.Sample, bool)) func(string) (int, bool) {
	return func(id string) (int, bool) {
		s, ok := latest(id)
		if !ok || !s.PlayersLive {
			return 0, false
		}
		return s.Players, true
	}
}
