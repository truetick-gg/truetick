package api

import (
	"context"
	"sort"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// regionDefaultLabel returns a human-friendly label for well-known region codes.
// Used as a fallback when a node's Label field is empty.
func regionDefaultLabel(region string) string {
	switch region {
	case "na":
		return "NA"
	case "eu":
		return "EU"
	default:
		return region
	}
}

// ListRegions returns one entry per configured region with availability and
// per-region capacity. Capacity for each region is fetched from the router
// (which delegates to the local NodeClient for the owning node, in-process or
// via gRPC). lifecycle.CapacitySnapshot — what the router returns for every
// node, local or remote — carries no disk fields at all, so capacityToPB never
// sets disk. The region whose node.ID matches s.localNodeID (set via
// SetLocalNodeID) IS this control-plane's own host, so its disk numbers are
// filled in separately via probeDisk (the same local probe GetCapacity uses).
// Every other region's disk stays at the honest zero value — the panel renders
// that as "—", never a fabricated number.
//
// Every node is read at once under one shared deadline (readCapacities). A node
// with no reading — down, failed, or silent past the deadline — is unreachable:
// it adds nothing to its region's capacity and does not make the region
// available (RegionInfo.available means "has a reachable active node"). The
// nodes used to be read one after another with no deadline, so one silent
// agent held the create page's region picker.
//
// Dev / legacy fallback: when nodeRegistry is nil or empty (no nodes wired),
// a single synthetic "na" region is returned using the local controller's
// CapacitySnapshot so the panel still works without a node database — that
// region is always the local host, so it gets disk numbers too.
func (s *Service) ListRegions(ctx context.Context, _ *pb.ListRegionsRequest) (*pb.ListRegionsResponse, error) {
	// Snapshot the registry under a short RLock so we don't hold the lock across
	// the capacity reads (which may be gRPC round-trips to remote nodes).
	s.nodeMu.RLock()
	registryEmpty := len(s.nodeRegistry) == 0
	byRegion := make(map[string][]store.Node, len(s.nodeRegistry))
	for region, nodes := range s.nodeRegistry {
		if len(nodes) == 0 {
			continue
		}
		byRegion[region] = append([]store.Node(nil), nodes...)
	}
	s.nodeMu.RUnlock()

	// Dev/legacy fallback: no nodes configured (len == 0 in both nil and empty cases).
	// No store.Node row exists in this path, so there is no free_pool_cores value
	// to read — FreeAvailable is left at its honest zero value (false), not guessed.
	if registryEmpty {
		snap := s.ctl.CapacitySnapshot()
		cap := s.capacityToPB(snap)
		s.probeDisk(cap) // this synthetic region IS the local host — always probe.
		return &pb.ListRegionsResponse{
			Regions: []*pb.RegionInfo{
				{
					Region:    "na",
					Label:     regionDefaultLabel("na"),
					Available: true,
					Capacity:  cap,
				},
			},
		}, nil
	}

	// Read outside nodeMu: a read may be a gRPC round-trip to a remote node.
	var ids []string
	for _, nodes := range byRegion {
		for _, n := range nodes {
			ids = append(ids, n.ID)
		}
	}
	caps := s.readCapacities(ctx, ids)

	regions := make([]*pb.RegionInfo, 0, len(byRegion))
	for region, nodes := range byRegion {
		// Region view: sum the ADDITIVE capacity-snapshot fields node by node
		// (including the FreeWake/PaidWake counters) — per-node telemetry
		// remains available via each node's own GetCapacity; this is only the
		// region-wide total the panel's region picker shows.
		//
		// Not every field is additive. CpusPerServer is a per-server constant
		// (see the inline note below), and BusyCores/MaxThrottlePct/
		// ContentionAt are per-node MEASUREMENTS: a summed worst-throttle or a
		// summed reading timestamp is a number nobody measured, and contention
		// is a property of one machine's cores anyway (capwatch evaluates it
		// per node). They are deliberately left out of this loop.
		var sum lifecycle.CapacitySnapshot
		available := false
		isLocal := false
		firstSnapshot := true
		for _, n := range nodes {
			snap, ok := caps[n.ID]
			if ok {
				sum.CoresUsable += snap.CoresUsable
				sum.CoresUsed += snap.CoresUsed
				sum.PaidCoresUsed += snap.PaidCoresUsed
				sum.FreeCoresUsed += snap.FreeCoresUsed
				sum.FreePoolCores += snap.FreePoolCores
				sum.RAMUsableMB += snap.RAMUsableMB
				sum.RAMUsedMB += snap.RAMUsedMB
				sum.ActiveServers += snap.ActiveServers
				// CpusPerServer is a per-server constant, not additive — take it from the first node (all fleet nodes share the tier config).
				if firstSnapshot {
					sum.CpusPerServer = snap.CpusPerServer
					firstSnapshot = false
				}
				sum.FreeWakeAttempts += snap.FreeWakeAttempts
				sum.FreeWakeBusy += snap.FreeWakeBusy
				sum.PaidWakeAttempts += snap.PaidWakeAttempts
				sum.PaidWakeBusy += snap.PaidWakeBusy
			}
			if n.State == "active" && ok {
				available = true
			}
			if n.ID == s.localNodeID {
				isLocal = true
			}
		}

		cap := s.capacityToPB(sum)
		if isLocal {
			s.probeDisk(cap) // only the region THIS host belongs to can be probed locally.
		}

		label := ""
		if len(nodes) > 0 {
			label = nodes[0].Label // nodes is ID-sorted (nodesForRegion) — first node is deterministic.
		}
		if label == "" {
			label = regionDefaultLabel(region)
		}

		freeAvailable := false
		for _, n := range nodes {
			if n.FreePoolCores > 0 {
				freeAvailable = true
				break
			}
		}

		if FreePlanEnded {
			freeAvailable = false // the free plan has ended (shutdown.go)
		}
		regions = append(regions, &pb.RegionInfo{
			Region:        region,
			Label:         label,
			Available:     available,
			Capacity:      cap,
			FreeAvailable: freeAvailable,
		})
	}

	// Sort deterministically by region code for stable output.
	sort.Slice(regions, func(i, j int) bool {
		return regions[i].Region < regions[j].Region
	})

	return &pb.ListRegionsResponse{Regions: regions}, nil
}
