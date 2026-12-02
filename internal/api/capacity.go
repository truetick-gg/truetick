package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
)

// capacityToPB maps a CapacitySnapshot to a pb.CapacityResponse, filling the
// fields that come from the snapshot and the service's config (cpuTiers,
// maxServersPerAccount). Disk fields (DiskFreeMb / DiskTotalMb) are NOT set
// here because they require a local disk probe; the caller must set them when
// available (GetCapacity probes the local node; ListRegions passes 0 for remote
// nodes — an honest "unknown" that the panel renders as "—").
//
// MaxServersPerAccount here is always the global config default — callers that
// know WHICH account is asking (GetCapacity, GetServerCapacity) overwrite it
// with effectiveMaxServers below so the panel shows the cap that actually
// applies to that account, not a stranger's number.
func (s *Service) capacityToPB(c lifecycle.CapacitySnapshot) *pb.CapacityResponse {
	tiers := make([]*pb.CpuTier, 0, len(s.cpuTiers))
	for _, t := range s.cpuTiers {
		tiers = append(tiers, &pb.CpuTier{RamMb: int64(t.RamMB), Cpus: t.CPUs})
	}
	return &pb.CapacityResponse{
		CoresUsable:          c.CoresUsable,
		CoresUsed:            c.CoresUsed,
		RamUsableMb:          int64(c.RAMUsableMB),
		RamUsedMb:            int64(c.RAMUsedMB),
		ActiveServers:        int32(c.ActiveServers),
		CpusPerServer:        c.CpusPerServer,
		MaxServersPerAccount: int32(s.maxServersPerAccount),
		CpuTiers:             tiers,
		FreeWakeAttempts:     c.FreeWakeAttempts,
		FreeWakeBusy:         c.FreeWakeBusy,
		PaidWakeAttempts:     c.PaidWakeAttempts,
		PaidWakeBusy:         c.PaidWakeBusy,
	}
}

// effectiveMaxServers returns the server-count cap that actually applies to
// accountID: its per-account override (accounts.max_servers) when the store
// has one set (>0), otherwise the configured global default (ADR-0020). An
// empty accountID (no verified caller — e.g. an internal/unauthenticated
// GetCapacity probe) always gets the global default: there is no account to
// look an override up for. A lookup error fails open to the global default
// rather than failing the whole capacity read — same non-fatal discipline as
// probeDisk.
func (s *Service) effectiveMaxServers(ctx context.Context, accountID string) int32 {
	if accountID == "" {
		return int32(s.maxServersPerAccount)
	}
	override, err := s.billing.AccountMaxServers(ctx, accountID)
	if err != nil {
		log.Printf("effectiveMaxServers: account %q: %v", accountID, err)
		return int32(s.maxServersPerAccount)
	}
	if override > 0 {
		return override
	}
	return int32(s.maxServersPerAccount)
}

// GetCapacity returns a node-wide capacity snapshot (usable vs. used cores + RAM)
// so the panel can show capacity and gate create/start before admission fails.
// This is ALWAYS the local (control) node — to gate one specific server, use
// GetServerCapacity below, which answers for the node that server lives on.
func (s *Service) GetCapacity(ctx context.Context, _ *pb.GetCapacityRequest) (*pb.CapacityResponse, error) {
	snap := s.ctl.CapacitySnapshot()
	resp := s.capacityToPB(snap)
	// callerAccount, not a client-supplied argument: GetCapacityRequest carries
	// no account field, so the only account this can honestly answer for is the
	// one the trusted gateway asserted via x-account-id.
	resp.MaxServersPerAccount = s.effectiveMaxServers(ctx, callerAccount(ctx))
	s.probeDisk(resp)
	return resp, nil
}

// GetServerCapacity returns the capacity snapshot of the node THIS server lives
// on, so the panel can gate that server's Start against the machine that will
// actually admit it.
//
// GetCapacity above is always the LOCAL node, which is the right answer only
// for a server that happens to live on the control node. Gating a remote
// server with it produced the 2026-08-12 incident: a 16 GB server on eu-3 was
// refused in the panel ("At capacity — we don't oversell") because na-1 stood
// at 5.0/6.5 cores, while eu-3 — the node that would have taken it — sat at
// 4.0/6.5 with room. The refusal was a false claim about our own capacity, and
// no start attempt ever reached eu-3 to be answered honestly.
//
// Region-wide capacity (ListRegions) is not the fix either: a region is a SUM
// over its nodes, so a full node hides behind its emptier siblings and the
// gate would lie in the other direction (button enabled, real admission
// refusal on click). A server is pinned to one node; only that node's snapshot
// can answer for it.
func (s *Service) GetServerCapacity(ctx context.Context, r *pb.GetServerCapacityRequest) (*pb.CapacityResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	snap, ok := s.router.CapacityForNode(srv.NodeID)
	if !ok {
		// Honest unknown, not a zero snapshot: fits() reads an all-zero capacity
		// as "no cores usable" and would render exactly the false at-capacity
		// claim this RPC exists to remove. !ok covers a node that is not wired,
		// is down by heartbeat liveness, or did not answer within
		// cluster.CapacityTimeout; the panel treats this error as "no reading"
		// and leaves Start enabled (web/lib/capacity.ts startSlotFree).
		return nil, status.Error(codes.FailedPrecondition, "node capacity unavailable. Try again")
	}
	resp := s.capacityToPB(snap)
	// srv.AccountID, verified by ownServer above — not the caller's raw
	// x-account-id — so the override always matches the server actually being
	// gated (ownServer already rejects a foreign caller before we get here).
	resp.MaxServersPerAccount = s.effectiveMaxServers(ctx, srv.AccountID)
	// probeDisk reads THIS host's dataRoot, so it is meaningful only when the
	// server's node is the local one; for a remote node the disk fields stay at
	// their honest zero (same rule as ListRegions), which the panel renders "—".
	if srv.NodeID == s.localNodeID {
		s.probeDisk(resp)
	}
	return resp, nil
}

// probeDisk fills DiskFreeMb/DiskTotalMb on resp by reading THIS host's disk
// via s.freeDiskFn/s.totalDiskFn over s.dataRoot. It is only meaningful for
// capacity that represents the local node — GetCapacity is always local;
// ListRegions calls it only for the region whose node.ID == s.localNodeID
// (remote regions' lifecycle.CapacitySnapshot carries no disk fields at all,
// so there is nothing to probe for them — they stay at the honest zero
// value). A probe error is non-fatal: leave the field at 0 rather than fail
// the RPC or fabricate a number; the panel renders "—".
func (s *Service) probeDisk(resp *pb.CapacityResponse) {
	if s.freeDiskFn != nil {
		if v, err := s.freeDiskFn(s.dataRoot); err != nil {
			log.Printf("probeDisk: free disk %q: %v", s.dataRoot, err)
		} else {
			resp.DiskFreeMb = v
		}
	}
	if s.totalDiskFn != nil {
		if v, err := s.totalDiskFn(s.dataRoot); err != nil {
			log.Printf("probeDisk: total disk %q: %v", s.dataRoot, err)
		} else {
			resp.DiskTotalMb = v
		}
	}
}
