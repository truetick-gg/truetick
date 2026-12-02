package api

import (
	"context"
	"errors"
	"fmt"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/billing"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// Shared resize core (self-service resize spec, 2026-07-13): validation and
// the honest no-oversell admission used by BOTH the admin and the owner
// resize paths — one logic, no drift. Read-only; callers do the writes.

// effectiveDiscountBps is the account's partner discount as it applies now
// (ADR-0076) — one read, one definition (store.EffectiveDiscountBps), so the
// quote and the apply path cannot disagree.
func (s *Service) effectiveDiscountBps(ctx context.Context, accountID string) (int32, error) {
	d, err := s.billing.AccountDiscount(ctx, accountID)
	if err != nil {
		return 0, err
	}
	return store.EffectiveDiscountBps(d.Bps, d.Until, s.now()), nil
}

// maxServerRamMB is the hard ceiling on one server's RAM: a whole RISE-S
// node (59488 MB schedulable, ADR-0011 capacity) rounded down to a 2048 step.
// It is NOT a sellable tier — the public ladder stops at 32 GB and the
// per-account ceiling (accounts.max_ram_mb, default <= 32768) is what bounds a
// customer. Only an admin can raise an account past 32 GB (founder,
// 2026-11-09: a whole EU node for one partner server until shutdown).
const maxServerRamMB = 57344

// accountFunded is the start gate (ADR-0020) as the API applies it: a
// positive wallet, or an active comp (store.CompBps). Same rule as the
// control gate (controlGates.BalanceOK → store.AccountFunded).
func (s *Service) accountFunded(ctx context.Context, accountID string) (bool, error) {
	pos, err := s.billing.WalletPositive(ctx, accountID)
	if err != nil || pos {
		return pos, err
	}
	bps, err := s.effectiveDiscountBps(ctx, accountID)
	if err != nil {
		return false, err
	}
	return store.IsComp(bps), nil
}

// validResizeRam bounds the target size: a 2048 step up to the hard ceiling.
// The account ceiling is checked separately (ownerResizeChecks).
func validResizeRam(ramMb int) error {
	if ramMb < 2048 || ramMb > maxServerRamMB || ramMb%2048 != 0 {
		return status.Errorf(codes.InvalidArgument, "ram_mb must be 2048..%d and a multiple of 2048", maxServerRamMB)
	}
	return nil
}

// resizeStateGate refuses servers whose plan or in-flight state can't take a
// resize: free servers are fixed, and a starting/stopping server would end up
// with DB/UI showing a size nothing running matches (see AdminResizeServerRam
// history for the full rationale).
func resizeStateGate(srv store.Server) error {
	if srv.Plan == "free" {
		return status.Error(codes.FailedPrecondition, "free servers are fixed at 2048 MB")
	}
	if srv.State == "starting" || srv.State == "stopping" {
		return status.Error(codes.FailedPrecondition, "server is mid-transition. Try again shortly")
	}
	return nil
}

// resizeAdmission re-checks the target node's capacity before a resize is
// written, subtracting the server's OWN current reservation first for every
// state the node accounting (registry.RunningAllocationForNode) counts as
// active — i.e. every state except hibernated/install_failed/start_failed —
// otherwise the server would be charged twice against itself. A hibernated
// (or install/start-failed) server holds no reservation right now, so its
// check is a plain "does the new size fit in what's free".
func (s *Service) resizeAdmission(srv store.Server, ramMb int) error {
	snap, ok := s.router.CapacityForNode(srv.NodeID)
	return s.resizeAdmissionWith(srv, ramMb, snap, ok)
}

// resizeAdmissionWith is resizeAdmission over a capacity reading the caller
// already took (snap, ok from CapacityForNode), so GetResizeQuote reads the
// node once: each read of an unreachable agent waits up to
// cluster.CapacityTimeout. ok=false — no reading at all — is refused as
// unavailable, never as "does not fit".
func (s *Service) resizeAdmissionWith(srv store.Server, ramMb int, snap lifecycle.CapacitySnapshot, ok bool) error {
	if !ok {
		return status.Error(codes.FailedPrecondition, "node capacity unavailable. Try again")
	}
	oldRam, oldCPU := 0, 0.0
	reserved := srv.State != "hibernated" && srv.State != "install_failed" && srv.State != "start_failed"
	if reserved {
		oldRam = srv.RamMB
		oldCPU = s.cpuTiers.CPUsForRAM(srv.RamMB, snap.CpusPerServer)
	}
	newCPU := s.cpuTiers.CPUsForRAM(ramMb, snap.CpusPerServer)
	freeRAM := snap.RAMUsableMB - snap.RAMUsedMB + oldRam
	freeCPU := snap.CoresUsable - snap.CoresUsed + oldCPU
	if ramMb > freeRAM || newCPU > freeCPU+1e-9 {
		return status.Errorf(codes.FailedPrecondition,
			"does not fit on node %s: %d MB / %.1f cores free (need %d MB / %.1f cores)",
			srv.NodeID, freeRAM, freeCPU, ramMb, newCPU)
	}
	return nil
}

// ownerResizeChecks runs the owner-only resize gates in their canonical
// order — frozen account, per-account RAM ceiling, modded 4 GiB floor,
// downsize disk fit —
// shared by ResizeServerRam and GetResizeQuote so the apply path and the
// quote the panel renders can never drift apart (one gate chain, one order,
// one set of honest texts). The order is pinned by ResizeServerRam's tests
// and must not change.
func (s *Service) ownerResizeChecks(ctx context.Context, srv store.Server, ramMb int) error {
	if err := s.frozenPrecheck(ctx, srv.AccountID); err != nil {
		return err
	}
	ceiling, err := s.admin.AccountMaxRam(ctx, srv.AccountID)
	if err != nil {
		log.Printf("resize: account max ram %q: %v", srv.AccountID, err)
		return status.Error(codes.Internal, "internal error")
	}
	if int32(ramMb) > ceiling {
		return status.Errorf(codes.FailedPrecondition,
			"RAM limit for your account is %d MB. Contact support to raise it", ceiling)
	}
	if (moddedServerType(srv.Type) || srv.ModpackPlatform != "") && ramMb < 4096 {
		return status.Error(codes.InvalidArgument, errModdedRAM)
	}
	return s.downsizeDiskCheck(srv, ramMb)
}

// downsizeDiskCheck refuses a downsize whose tier disk cap is below what the
// server already stores. Without it the resize applied and the quota sweep
// stopped the server minutes later (maple 2026-10-07: 16→8 GB with a
// 42 GB pregenerated world against the 8 GB tier's 25 GB cap). Same
// comparison as the sweep (internal/quota: usage > cap). An admin override
// pins the cap regardless of tier, and an unmeasured server has nothing to
// compare — both pass.
func (s *Service) downsizeDiskCheck(srv store.Server, ramMb int) error {
	if ramMb >= srv.RamMB || srv.DiskQuotaMB > 0 || srv.DiskUsageMB == nil {
		return nil
	}
	newCap := s.diskTiers.DiskForRAM(ramMb, s.globalDiskMB)
	if newCap <= 0 || *srv.DiskUsageMB <= newCap {
		return nil
	}
	return status.Errorf(codes.FailedPrecondition,
		"this server stores %.1f GB, but the %d GB plan includes %.0f GB of disk. Free up space first or pick a larger size",
		float64(*srv.DiskUsageMB)/1024, ramMb/1024, float64(newCap)/1024)
}

// ResizeServerRam changes the caller's OWN server's RAM tier (self-service
// resize, spec 2026-07-13). Same shared core as the admin path (one
// admission logic, no drift) plus the owner-only gates: per-account RAM
// ceiling, modded 4 GiB floor, frozen check, and — for a flat server whose
// day is already charged — an immediate prorated top-up for the rest of the
// UTC day (ADR-0045), atomic with the ram write. Applies with one restart
// when running; a hibernated server picks the new size up on wake
// (EnsureCurrent sees the MEMORY env drift and recreates the container).
func (s *Service) ResizeServerRam(ctx context.Context, r *pb.ResizeServerRamRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	ramMb := int(r.RamMb)
	if err := validResizeRam(ramMb); err != nil {
		return nil, err
	}
	if err := resizeStateGate(srv); err != nil {
		return nil, err
	}
	if ramMb == srv.RamMB {
		return s.toPB(ctx, srv), nil // no-op
	}
	if err := s.ownerResizeChecks(ctx, srv, ramMb); err != nil {
		return nil, err
	}
	if err := s.resizeAdmission(srv, ramMb); err != nil {
		return nil, err
	}
	// ADR-0045: flat upsize on an already-charged day tops up the difference
	// for the rest of the UTC day, atomically with the ram write. No charge
	// when today's flat-day event doesn't exist yet — the next hourly tick
	// takes the full day at the new size.
	var prorate, listProrate int64
	eventID, note := "", ""
	if srv.Plan == "flat" && ramMb > srv.RamMB {
		now := s.now().UTC()
		dayEv := fmt.Sprintf("flat-day:%s:%s", srv.ID, now.Format("2006-01-02"))
		chargedToday, err := s.billing.WebhookEventExists(ctx, dayEv)
		if err != nil {
			log.Printf("ResizeServerRam: flat-day lookup %q: %v", srv.ID, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if chargedToday {
			bps, err := s.effectiveDiscountBps(ctx, srv.AccountID)
			if err != nil {
				log.Printf("ResizeServerRam: discount lookup %q: %v", srv.AccountID, err)
				return nil, status.Error(codes.Internal, "internal error")
			}
			listProrate = billing.ProrateRemainderOfDay(srv.RamMB, ramMb, s.flatRateMicrosPerGBMonth, now)
			prorate = billing.Discounted(listProrate, bps)
			// The transition (old→new) is part of the eventID, not just the
			// second: two DIFFERENT upsizes landing in the same UTC second
			// (e.g. 2→4 then 4→32 back-to-back via API/CLI) must NOT collide
			// into one dedup key — that would silently skip the second
			// charge while still applying the resize (finding: repeatable
			// same-second proration-skip abuse, the exact ADR-0045 class).
			// An identical double-submit (same old→new in the same second)
			// still dedups, which is the intended idempotency.
			eventID = fmt.Sprintf("flat-resize:%s:%d:%d-%d", srv.ID, now.Unix(), srv.RamMB, ramMb)
			note = fmt.Sprintf("%s resize %d→%d MB", eventID, srv.RamMB, ramMb)
		}
	}
	// Server-authoritative price check (finding: a quote fetched before
	// today's flat-day charge lands shows proration 0; applying after it
	// charges up to the full daily diff, silently — "число на экране = число
	// в чардже" (honesty invariant)). expected_proration_micros, when the
	// panel sends it, must cover what we're about to charge; drift in the
	// caller's FAVOR (computed <= expected) is fine and proceeds — only a
	// price INCREASE since the quote is refused, before any write. Absent
	// field (API/CLI callers without a quote) accepts the computed price
	// unconditionally, unchanged from before this field existed.
	if r.ExpectedProrationMicros != nil && prorate > *r.ExpectedProrationMicros {
		return nil, status.Errorf(codes.FailedPrecondition,
			"price changed: this resize now charges $%.2f for the rest of today. Review and confirm again",
			float64(prorate)/1e6)
	}
	updated, err := s.cache.ResizeServerWithCharge(ctx, eventID, note, srv.AccountID, srv.ID, prorate, listProrate, ramMb)
	if errors.Is(err, store.ErrInsufficientBalance) {
		return nil, status.Errorf(codes.FailedPrecondition,
			"insufficient balance: this resize charges $%.2f for the rest of today. Top up first",
			float64(prorate)/1e6)
	}
	if err != nil {
		log.Printf("ResizeServerRam: %q %d: %v", srv.ID, ramMb, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	detail := fmt.Sprintf("%d→%d MB", srv.RamMB, ramMb)
	s.recordAudit(ctx, srv.ID, "settings.resize", detail)
	s.recordOpsEvent(ctx, srv.ID, srv.AccountID, "owner.resize", detail)
	if srv.State == "running" {
		// Immediate apply (spec decision): one restart; PreStart's EnsureCurrent
		// sees the env drift and recreates the container with the new limits.
		if err := s.router.Restart(ctx, srv.ID); err != nil {
			log.Printf("ResizeServerRam restart %s: %v", srv.ID, err)
			return nil, status.Errorf(codes.Internal, "ram updated but restart failed: %v. Start or restart it to apply the new RAM", err)
		}
	}
	return s.toPB(ctx, updated), nil
}

// GetResizeQuote prices a prospective resize for the owner UI without any
// side effects. Honesty contract (hard rule 5): the panel renders ONLY these
// numbers — hourly/daily from the wired billing rates, cpu from cpuTiers,
// proration from the same ADR-0045 formula the apply path charges.
// hourly/daily/proration are after the account's partner discount
// (ADR-0076); list_* carry the same numbers at list price. When an owner
// gate refuses the size, or the node gives no capacity reading, allowed=false
// carries the same honest text ResizeServerRam would return; fits=false with
// allowed=true means the node answered and the size does not fit on it.
// Prices (hourly/daily/cpu) are computed even
// when allowed=false — consumers must gate rendering decisions on allowed,
// not assume a zero/absent price means "free" or "unpriced".
func (s *Service) GetResizeQuote(ctx context.Context, r *pb.GetResizeQuoteRequest) (*pb.ResizeQuote, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	ramMb := int(r.RamMb)
	q := &pb.ResizeQuote{RamMb: r.RamMb, Allowed: true}
	deny := func(e error) {
		if q.Allowed {
			q.Allowed = false
			q.Reason = status.Convert(e).Message()
		}
	}
	if err := validResizeRam(ramMb); err != nil {
		deny(err)
	} else if err := resizeStateGate(srv); err != nil {
		deny(err)
	} else if ramMb == srv.RamMB {
		deny(status.Error(codes.FailedPrecondition, "already this size"))
	} else if err := s.ownerResizeChecks(ctx, srv, ramMb); err != nil {
		if status.Code(err) == codes.Internal {
			return nil, err
		}
		deny(err)
	}
	// One capacity reading serves the whole quote: the CPU figure below and
	// the admission check at the end. ok=false is no reading at all — the node
	// is down by liveness, not wired, or did not answer within
	// cluster.CapacityTimeout (B21) — and the quote says so with the refusal
	// ResizeServerRam gives there. Kept as allowed=true with Fits=false, it
	// read in the panel as "This node can't fit that size right now": a false
	// at-capacity claim about a node nobody could ask (api-02).
	snap, ok := s.router.CapacityForNode(srv.NodeID)
	if !ok {
		deny(s.resizeAdmissionWith(srv, ramMb, snap, ok))
	}
	cpusFallback := 0.0
	if ok {
		cpusFallback = snap.CpusPerServer
	}
	q.CpuCores = s.cpuTiers.CPUsForRAM(ramMb, cpusFallback)
	// The discount read stays unconditional even after a deny above — a
	// denied quote still renders the account's real (discounted) prices, so
	// every number on screen is honest. But a store error only fails the
	// whole RPC (Internal) when the quote is still actionable (q.Allowed):
	// nothing can be charged off a quote that's already denied, so a denied
	// quote must survive the error and come back priced at list (bps=0)
	// rather than masking its own Reason with an unrelated Internal.
	bps, err := s.effectiveDiscountBps(ctx, srv.AccountID)
	if err != nil {
		if q.Allowed {
			log.Printf("GetResizeQuote: discount lookup %q: %v", srv.AccountID, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		log.Printf("GetResizeQuote: discount lookup %q: %v (quote already denied — priced at list)", srv.AccountID, err)
		bps = 0
	}
	q.DiscountBps = bps
	q.ListHourlyMicros = int64(ramMb) * s.meterRateMicrosPerGBHour / 1024
	q.HourlyMicros = billing.Discounted(q.ListHourlyMicros, bps)
	q.ListDailyMicros = billing.DailyMicros(ramMb, s.flatRateMicrosPerGBMonth)
	q.DailyMicros = billing.Discounted(q.ListDailyMicros, bps)
	if q.Allowed {
		q.Fits = s.resizeAdmissionWith(srv, ramMb, snap, ok) == nil
	}
	if q.Allowed && srv.Plan == "flat" && ramMb > srv.RamMB {
		now := s.now().UTC()
		dayEv := fmt.Sprintf("flat-day:%s:%s", srv.ID, now.Format("2006-01-02"))
		chargedToday, err := s.billing.WebhookEventExists(ctx, dayEv)
		if err != nil {
			log.Printf("GetResizeQuote: flat-day lookup %q: %v", srv.ID, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if chargedToday {
			q.ListProrationMicros = billing.ProrateRemainderOfDay(srv.RamMB, ramMb, s.flatRateMicrosPerGBMonth, now)
			q.ProrationMicros = billing.Discounted(q.ListProrationMicros, bps)
		}
	}
	return q, nil
}
