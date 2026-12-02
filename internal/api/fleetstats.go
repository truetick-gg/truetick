package api

import (
	"context"
	"log"
	"sort"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// GetFleetStats returns anonymous fleet-wide aggregates for the public status page.
// No per-server identifiers leave this handler.
func (s *Service) GetFleetStats(ctx context.Context, _ *pb.GetFleetStatsRequest) (*pb.FleetStatsResponse, error) {
	servers, err := s.cache.ListServers(ctx)
	if err != nil {
		log.Printf("GetFleetStats: list servers: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.FleetStatsResponse{}
	var sum float64
	minTps := 0.0
	for _, srv := range servers {
		if srv.State != "running" {
			continue
		}
		out.ActiveServers++
		// TickLive gates real TPS/MSPT, same as GetServerMetrics (metrics.go),
		// AdminListServers (admin.go) and AdminGetServer (admin_forensics.go): a
		// resource-only sample (e.g. a VELOCITY proxy, which has no RCON at all —
		// ADR-0050 §7) still satisfies Latest()'s ok, but its TPS/MSPT are
		// zero-value, not a measurement. Counting it would drag MinTps to 0 on the
		// public status page forever.
		smp, ok := s.metrics.Latest(srv.ID)
		if !ok || !smp.TickLive {
			continue
		}
		// One PUBLIC number (status page: "fleet TPS (avg · min N)") must never
		// count a sample with no TPS reading at all. TickLive alone does not
		// imply a TPS exists: the `tick` flavor sets TickLive as soon as
		// MSPT/status land, before a rate has been measured (first poll after
		// start/wake, or Observe's other ok=false branches — e.g. a
		// paused-empty world). Counting one of those would pin the published
		// MinTps to 0.0 and drag AvgTps down on an otherwise healthy fleet.
		//
		// This USED to also exclude every TPSSourceMeasured sample (ADR-0057
		// §3, "one public number must not mix two estimators"): a core-reported
		// rate and a rate this collector measures from the world tick counter
		// came from different code paths and could disagree on methodology, so
		// mixing them into one average was judged dishonest even though both
		// were real measurements. Task 3 removed the reason for that split for
		// SOME cores, not all: Forge/NeoForge/Pumpkin always report their own
		// TPS directly (flavorFor routes them straight to their own command,
		// res.HasTPS is true, scrapeRCON stamps TPSSourceCore) and were always
		// counted by the old gate — nothing changes for them. What changed is
		// Vanilla/Fabric (never had a TPS command of their own) and Paper/
		// Purpur at/after the 1.20.3 tick-command floor (which now answers via
		// the `tick` flavor instead of its old /tps): both now measure TPS
		// through the same rate tracker as every other core, so "measured" vs
		// "core-reported" no longer means "two estimators" for them either — it
		// means "which RCON command happened to answer, on this core version" —
		// and there is nothing left to exclude on that basis. HasTPSReading()
		// is the one remaining gate: it keeps every sample with an actual
		// measurement (core or measured) and drops only the honest absence
		// (TPSSourceUnspecified).
		//
		// Expect the published average to drop after this change, not just
		// change composition: it now includes Vanilla/Fabric and post-1.20.3
		// Paper/Purpur samples the old TPSSourceCore-only gate silently
		// excluded, some of which run under real load. A lower number here is
		// the fleet's actual average showing up for the first time, not a
		// regression to chase.
		if !smp.HasTPSReading() {
			continue
		}
		out.LiveSamples++
		sum += smp.TPS
		// out.LiveSamples == 1 marks the first live-with-a-reading sample of
		// THIS pass — not "minTps == 0", which used to double as an "unset"
		// sentinel. That collapsed a genuine measured 0.0 into "not set yet":
		// rateTracker.Observe deliberately reports TPS=0 (HasTPSReading true)
		// for a world that has stopped ticking with players still on it (see
		// rate.go: a stalled counter is only news if someone's there to
		// notice), and that sample is exactly the one this public number most
		// needs to surface. Under the old sentinel, if that 0.0 sample landed
		// anywhere but last in this loop, the next positive sample silently
		// overwrote it as if 0.0 had never been seen — inverting the whole
		// point of the branch: a frozen server would disappear from "min TPS"
		// instead of being the number everyone sees.
		if out.LiveSamples == 1 || smp.TPS < minTps {
			minTps = smp.TPS
		}
	}
	if out.LiveSamples > 0 {
		out.AvgTps = sum / float64(out.LiveSamples)
		out.MinTps = minTps
	}
	// Aggregate capacity across the nodes that answer (fleet-wide). Snapshot the
	// node list under a short RLock, then read OUTSIDE the lock (a read may be a
	// gRPC round-trip to a remote node), every node at once under one shared
	// deadline (readCapacities) — same discipline as ListRegions. A node with no
	// reading is left out of both totals: its cores are not usable right now,
	// and this public page must not wait on it.
	s.nodeMu.RLock()
	ids := make([]string, 0, len(s.nodeByID))
	for id := range s.nodeByID {
		ids = append(ids, id)
	}
	s.nodeMu.RUnlock()
	if len(ids) == 0 {
		// Dev/legacy: no nodes wired → local controller snapshot.
		snap := s.ctl.CapacitySnapshot()
		out.CoresUsable, out.CoresUsed, out.CpusPerServer = snap.CoresUsable, snap.CoresUsed, snap.CpusPerServer
	} else {
		sort.Strings(ids) // a deterministic cpus_per_server pick below
		caps := s.readCapacities(ctx, ids)
		first := true
		for _, id := range ids {
			snap, ok := caps[id]
			if !ok {
				continue
			}
			out.CoresUsable += snap.CoresUsable
			out.CoresUsed += snap.CoresUsed
			if first { // display value; uniform across nodes
				out.CpusPerServer = snap.CpusPerServer
				first = false
			}
		}
	}
	return out, nil
}
