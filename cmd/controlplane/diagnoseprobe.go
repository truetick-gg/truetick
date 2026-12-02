package main

import (
	"context"
	"fmt"
	"time"

	"mchost/internal/diagnose"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

// diagnoseProbeWindow is PlatformProbe's own delta window for a production
// Diagnose call: how long the probe waits between its two container-stats/GC
// readings. No config field exists for this (Task 8b is the first task to
// wire a real value at all — see remote.go's diagnoseTimeout doc comment,
// "No production window value is wired yet (that is a later task's job...)").
//
// 5s sits comfortably inside the "single-to-low-double-digit seconds"
// regime that comment commits to, and leaves wide margin under
// diagnoseTimeout's 2-minute RPC ceiling even after adding the bounded
// per-leg reads production wiring already uses elsewhere: two ~1s GC/heap
// exporter reads (HTTPGCSource/HTTPHeapSource(1*time.Second)) around the
// window, plus — when content is requested — up to two ~3s RCON census
// calls (matching the RCON dial's own production timeout) after it. Total wall
// time for one Diagnose call is expected to land around 10-15s, not
// anywhere near the ceiling.
const diagnoseProbeWindow = 5 * time.Second

// diagnoseGCTimeout/diagnoseHeapTimeout bound each GC/heap exporter read a
// production PlatformProbe performs — matching HTTPHeapSource(1*time.Second)
// production wiring elsewhere (main.go's stats collector, provisioncfg.go).
const diagnoseGCTimeout = 1 * time.Second
const diagnoseHeapTimeout = 1 * time.Second

// diagnoseRCONTimeout bounds the RCON dial + each census command a
// production ContentProbe performs — matching the RCON dial's own production
// timeout elsewhere (main.go's console/stats collector dials).
const diagnoseRCONTimeout = 3 * time.Second

// diagnoseProbeDeps bundles everything newDiagnoseProbe needs to compose a
// production diagnose.PlatformProbe + diagnose.ContentProbe pair for one
// node. Both cmd/controlplane/main.go (the control node's own co-located
// server, wired via cluster.localNode.SetDiagnoseProbe) and
// cmd/controlplane/agent.go (a DB-less agent node, wired via
// clustersvc.WithDiagnoseProbe) assemble one of these from their own
// eng/cfg/RCON dialer and pass it to newDiagnoseProbe — kept in one struct
// so the composition logic (this file) is exercised by a single set of
// fakes (diagnoseprobe_test.go) instead of being duplicated, untested, at
// each call site.
type diagnoseProbeDeps struct {
	// nodeID identifies THIS node in the returned Snapshot (cfg.NodeID at
	// both call sites).
	nodeID string

	// specOf resolves a server's CURRENT spec on this box: cache.GetServer
	// for the control node (which has a DB), agentStore.Spec for a DB-less
	// agent node. false means this node holds no spec for id at all.
	specOf func(id string) (store.Server, bool)

	stats diagnose.StatsFunc
	gc    diagnose.GCFunc
	heap  diagnose.HeapFunc
	// window is PlatformProbe's own delta window — see diagnoseProbeWindow.
	window time.Duration
	// now is the clock PlatformProbe/ContentProbe stamp their MeasuredAt
	// with. Defaults to time.Now when nil (production); tests inject a
	// fixed clock.
	now func() time.Time

	// heapURLFor derives a server's JVM exporter URL from its type/addr
	// (wraps heapURLFor(cfg, ...), provisioncfg.go, at each call site).
	heapURLFor func(serverType, addr string) string
	// quotaCoresFor derives the guaranteed CPU quota from a server's RAM
	// tier (wraps cpuTiers.CPUsForRAM(ramMB, cfg.DataPlane.CpusPerServer)).
	quotaCoresFor func(ramMB int) float64

	// rconAddrFor derives the RCON host:port from a server's game addr
	// (wraps provision.RconAddr with the node's rconPortOffset baked in).
	rconAddrFor func(gameAddr string) (string, error)
	// rconDial opens an RCON connection to an address already resolved by
	// rconAddrFor (wraps rcon.DialServer with the node's RCON credentials and
	// diagnoseRCONTimeout baked in).
	rconDial func(addr string) (serverstats.RCONConn, error)

	// levelNameFor reads level-name FRESH OFF THIS BOX'S DISK for id (wraps
	// provision.ReadLevelName over <dataRoot>/<id>) — see
	// cluster.localNode.SetDiagnoseProbe's doc comment: never a spec copy,
	// and an empty result must be passed through unchanged, never guessed.
	levelNameFor func(id string) (string, error)
}

// newDiagnoseProbe composes deps into the closure cluster.localNode.
// SetDiagnoseProbe / clustersvc.WithDiagnoseProbe expect: measure Platform
// unconditionally, then (only if includeContent) resolve level-name, dial
// RCON, and measure Content — with a level-name/RCON failure only ever
// closing the Content block, never the Platform one already measured.
func newDiagnoseProbe(d diagnoseProbeDeps) func(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error) {
	now := d.now
	if now == nil {
		now = time.Now
	}
	platformProbe := diagnose.NewPlatformProbe(d.stats, d.gc, d.heap, d.window, now)
	contentProbe := diagnose.NewContentProbe(now)

	return func(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error) {
		srv, ok := d.specOf(id)
		if !ok {
			return diagnose.Snapshot{}, fmt.Errorf("diagnose %s: no spec on this node", id)
		}

		snap := diagnose.Snapshot{
			ServerID:  id,
			NodeID:    d.nodeID,
			CoreType:  srv.Type,
			MCVersion: srv.Version,
		}

		heapURL := d.heapURLFor(srv.Type, srv.Addr)
		quota := d.quotaCoresFor(srv.RamMB)
		snap.Platform = platformProbe.Measure(ctx, srv.Container, heapURL, quota)

		if !includeContent {
			snap.Content = diagnose.Content{Block: diagnose.Block{Absent: "content census not requested"}}
			return snap, nil
		}

		// levelNameFor's contract: "" (nil error) means "unknown" and MUST
		// be passed straight through — ContentProbe.Measure refuses on its
		// own for an empty levelName, which is the honest outcome here.
		// Never substitute a guessed default (see the doc comment on
		// cluster.localNode.SetDiagnoseProbe and provision.ReadLevelName).
		levelName, err := d.levelNameFor(id)
		if err != nil {
			snap.Content = diagnose.Content{Block: diagnose.Block{Absent: fmt.Sprintf("could not read level-name: %v", err)}}
			return snap, nil
		}
		if levelName == "" {
			// Short-circuit here rather than calling contentProbe.Measure
			// with a nil conn: ContentProbe's own empty-levelName refusal
			// happens to precede any conn use today, but this probe must
			// not depend on that ordering surviving future edits to
			// content.go — an RCON conn is simply never dialed when there
			// is no level-name to aim it at.
			snap.Content = diagnose.Content{Block: diagnose.Block{Absent: "no level-name known for this server — refusing to guess a world"}}
			return snap, nil
		}

		ra, err := d.rconAddrFor(srv.Addr)
		if err != nil {
			snap.Content = diagnose.Content{Block: diagnose.Block{Absent: fmt.Sprintf("could not resolve rcon address: %v", err)}}
			return snap, nil
		}
		conn, err := d.rconDial(ra)
		if err != nil {
			snap.Content = diagnose.Content{Block: diagnose.Block{Absent: fmt.Sprintf("rcon dial: %v", err)}}
			return snap, nil
		}
		defer conn.Close()

		snap.Content = contentProbe.Measure(conn, srv.Type, srv.Version, levelName)
		return snap, nil
	}
}
