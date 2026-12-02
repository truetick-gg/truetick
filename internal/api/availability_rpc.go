package api

import (
	"context"
	"log"
	"sort"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// freeSlotCoresFallback is the free-tier server's guaranteed cpu share (the
// free plan is pinned to the 2GB tier by CreateServer's free-plan gate) used
// when s.cpuTiers has no entry for 2GB (unset/empty cpuTiers config) — the
// historical hardcoded value, now only a fallback (ADR-0022).
const freeSlotCoresFallback = 0.5

// freeSlotsForNode derives the number of free-tier slots a node's operator-set
// free_pool_cores budget (migration 0038) buys, from the cpu share the 2GB
// free-plan tier consumes (capacity.go's s.cpuTiers, the same config
// CreateServer's free-plan gate pins the plan to). Shared by GetFreeAvailability
// (the public "N slots" number) and CreateServer's create-time existence cap
// (errFreePoolFull) — extracted into one helper so the two can never disagree
// about what "full" means (honesty invariant, rule 5: the displayed number and
// the enforced number must be the same computation, not two hand-copied ones).
func (s *Service) freeSlotsForNode(freePoolCores float64) int {
	cores := s.cpuTiers.CPUsForRAM(2048, freeSlotCoresFallback)
	if cores <= 0 {
		cores = freeSlotCoresFallback
	}
	n := int(freePoolCores / cores)
	if n < 0 {
		n = 0
	}
	return n
}

// freeExistenceCapForNode is the create-time existence cap (scale-up spec
// §3.1): how many free servers may EXIST in a region, as opposed to
// freeSlotsForNode's wake concurrency. factor is the node's operator-set
// free_existence_factor; anything < 1 is floored to 1, so the cap is never
// accidentally wider than wake slots and never zero. Shared by
// GetFreeAvailability, CreateServer's pool gate and SweepFreeWaitlist — the
// displayed, enforced and swept numbers are one computation (rule 5).
func (s *Service) freeExistenceCapForNode(freePoolCores float64, factor int) int {
	if factor < 1 {
		factor = 1
	}
	return s.freeSlotsForNode(freePoolCores) * factor
}

// freeRegionStats sums the free-tier numbers of a region's nodes (spec §2.4):
// total = Σ per-node existence caps, open = Σ max(0, cap−used) — per-node
// remainders, NOT Σcap−Σused, so an over-cap node can never advertise slots
// the create gate would refuse — and wake = Σ per-node wake slots. The ONE
// place region free math lives: GetFreeAvailability displays it and
// SweepFreeWaitlist acts on it, so they cannot disagree (rule 5).
func (s *Service) freeRegionStats(ctx context.Context, nodes []store.Node) (total, open, wake int, err error) {
	for _, n := range nodes {
		cap := s.freeExistenceCapForNode(n.FreePoolCores, n.FreeExistenceFactor)
		total += cap
		wake += s.freeSlotsForNode(n.FreePoolCores)
		if cap == 0 {
			continue // no budget — nothing to count
		}
		used, cerr := s.billing.CountFreeServersByNode(ctx, n.ID)
		if cerr != nil {
			return 0, 0, 0, cerr
		}
		if rem := cap - int(used); rem > 0 {
			open += rem
		}
	}
	return total, open, wake, nil
}

// GetFreeAvailability returns, per configured region, the existence cap
// (free_slots_total: freeRegionStats' total — how many free servers may
// EXIST across the region's nodes, derived from each node's operator-set
// free_pool_cores budget × free_existence_factor, migrations 0038/0043) and
// how many are open right now (freeRegionStats' open — the sum of per-node
// remainders, not a naive region-wide subtraction), plus wake_slots — the
// separate, smaller wake-concurrency number the page must state plainly
// alongside the cap so nobody reads "N slots" as "N can be awake at once".
// Public — no account scoping; aggregate numbers only, never server names
// (mirrors GetFleetStats / GetPublicServerStatus, see scopes.go keyDenied).
// Consumed by the /free landing page and the create-time existence cap.
//
// A region with no free budget (FreePoolCores == 0 on every node — the
// operator hasn't opted any node into the free tier) honestly reports {0, 0},
// never a guessed number (honesty invariant, rule 5).
func (s *Service) GetFreeAvailability(ctx context.Context, _ *pb.GetFreeAvailabilityRequest) (*pb.FreeAvailability, error) {
	if FreePlanEnded {
		return &pb.FreeAvailability{}, nil // no free plan, no free slots anywhere
	}
	// Snapshot the registry under a short RLock so we don't hold it across the
	// freeRegionStats calls below (DB round-trips), mirroring ListRegions'
	// router-call pattern.
	s.nodeMu.RLock()
	byRegion := make(map[string][]store.Node, len(s.nodeRegistry))
	for region, nodes := range s.nodeRegistry {
		if len(nodes) == 0 {
			continue
		}
		byRegion[region] = append([]store.Node(nil), nodes...)
	}
	s.nodeMu.RUnlock()

	regions := make([]*pb.RegionFreeSlots, 0, len(byRegion))
	for region, nodes := range byRegion {
		total, open, wake, err := s.freeRegionStats(ctx, nodes)
		if err != nil {
			log.Printf("GetFreeAvailability: region stats %q: %v", region, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		regions = append(regions, &pb.RegionFreeSlots{
			Region:         region,
			FreeSlotsTotal: int32(total),
			FreeSlotsOpen:  int32(open),
			WakeSlots:      int32(wake),
		})
	}

	sort.Slice(regions, func(i, j int) bool { return regions[i].Region < regions[j].Region })
	return &pb.FreeAvailability{Regions: regions}, nil
}
