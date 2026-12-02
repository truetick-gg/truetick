package api

import (
	"context"
	"log"
	"strings"

	"mchost/internal/email"
	"mchost/internal/store"
)

// notifyNextWaitlisted emails the oldest un-notified free-tier waitlist entry
// that a slot just opened in region (free-tier public funnel spec, Task B4).
// Recipient selection is a single global FIFO across ALL free regions
// (scale-up spec §3.3), NOT scoped to region — a slot opening in any region
// notifies the oldest waiter regardless of the region they joined for.
// region is used ONLY as the email's content (which region actually opened,
// via email.FreeSlotOpenContent below); it plays no role in picking who gets
// notified.
//
// Re-offer model (deliberately simple + honest for the pilot): there is NO
// per-user claim window or exclusive reservation. This just tells the oldest
// un-notified account "a slot opened, first come" — MarkWaitlistNotified
// makes the entry ineligible for further emails (best-effort dedup:
// the read and the mark are two non-atomic queries, so two concurrent slot
// releases — now possible from different regions since selection went global —
// can both pick the same entry and double-email it; worst case is a duplicate
// courtesy email, accepted for the pilot and tracked as the notify-TOCTOU
// backlog item), but does NOT reserve the slot for them. If they never claim it (by
// creating a free server), the slot stays open and the periodic sweep
// (SweepFreeWaitlist) keeps offering it to the next un-notified account down
// the list — self-terminating once someone actually claims it (CreateServer's
// free-success path calls MarkWaitlistClaimed, which also makes an entry
// ineligible here). This intentionally simplifies an earlier "24h exclusive
// reservation" idea from the funnel spec: no fake hold, just an honest
// first-come notice (see email.FreeSlotOpenContent's doc).
//
// Fire-and-forget: called synchronously from the RPC path it hangs off
// (DeleteServer/SetServerPlan/CreateServer), matching this package's existing
// best-effort notification style (sendInvite, RequestEmailChange,
// RequestPasswordReset) — any store or mailer failure is only logged here,
// never returned, so it can never fail the caller's already-committed
// operation. No-op when region is empty, no waitlist store is wired, no
// un-notified entry exists globally, or no mailer is configured.
func (s *Service) notifyNextWaitlisted(ctx context.Context, region string) {
	if FreePlanEnded {
		return // the free plan has ended: no slot to offer anyone
	}
	if region == "" || s.waitlist == nil {
		return
	}
	entry, err := s.waitlist.OldestUnnotifiedWaitlist(ctx)
	if err != nil {
		log.Printf("notifyNextWaitlisted: oldest unnotified (opened region %q): %v", region, err)
		return
	}
	if entry == nil {
		return // nobody left waiting (and un-notified), globally
	}
	if s.mailer == nil {
		return
	}
	u, err := s.auth.GetUserByAccount(ctx, entry.AccountID)
	if err != nil {
		log.Printf("notifyNextWaitlisted: resolve email for account %q: %v", entry.AccountID, err)
		return
	}
	createURL := s.publicBaseURL + "/dashboard/servers/new"
	subject, text, html := email.FreeSlotOpenContent(regionDefaultLabel(region), createURL)
	if err := s.mailer.Send(u.Email, subject, text, html); err != nil {
		log.Printf("notifyNextWaitlisted: send to %q: %v", u.Email, err)
		return // not actually notified — leave un-notified so a later sweep retries
	}
	if err := s.waitlist.MarkWaitlistNotified(ctx, entry.ID); err != nil {
		log.Printf("notifyNextWaitlisted: mark notified id=%d: %v", entry.ID, err)
	}
}

// regionForNode resolves a server's NodeID to its region, mirroring toPB's
// Region resolution exactly (registry lookup via nodeByID, falling back to
// the "<region>-<n>" naming convention when the node isn't in the registry —
// the dev/legacy path). Extracted so the slot-release hooks (DeleteServer,
// SetServerPlan) can derive a region for notifyNextWaitlisted without
// duplicating toPB's lookup+fallback logic inline at each call site.
func (s *Service) regionForNode(nodeID string) string {
	s.nodeMu.RLock()
	n, ok := s.nodeByID[nodeID]
	s.nodeMu.RUnlock()
	if ok {
		return n.Region
	}
	if i := strings.LastIndex(nodeID, "-"); i > 0 {
		return nodeID[:i]
	}
	return ""
}

// nodeLabelFor mirrors toPB's NodeLabel resolution exactly (registry lookup,
// falling back to regionDefaultLabel(region) when the node's own label is
// empty) — extracted so ListAttachableProxies (final review #1) can label
// its slimmed-down AttachableProxy projection without building a full
// pb.Server through toPB just to read one field off it. Unknown node id →
// "" (honest empty, same as toPB's own unregistered-node path).
func (s *Service) nodeLabelFor(nodeID string) string {
	s.nodeMu.RLock()
	n, ok := s.nodeByID[nodeID]
	s.nodeMu.RUnlock()
	if !ok {
		return ""
	}
	if n.Label != "" {
		return n.Label
	}
	return regionDefaultLabel(n.Region)
}

// SweepFreeWaitlist re-offers every region's currently-open free-tier slots to
// the next waitlisted account (free-tier public funnel spec, Task B4's
// periodic sweep) — the self-terminating half of the re-offer model described
// on notifyNextWaitlisted. Intended to be driven by a control-node-only
// ticker (cmd/controlplane/main.go mirrors the cadence of its other
// control-only periodic loops); the free-tier admission gate and the
// waitlist DB both live on control, so nothing here needs remote-node data.
//
// For each region, "open" is computed by the EXACT same freeRegionStats
// helper GetFreeAvailability uses for the public free_slots_total number
// (honesty invariant, rule 5: the sweep's decision can never disagree with
// the displayed availability). A region with open<=0, or with nobody left
// un-notified, is silently skipped — notifyNextWaitlisted is already a no-op
// for the latter, and its own log lines cover any store failure inside it, so
// this loop needs no additional per-region logging beyond the stats-lookup
// failure below.
func (s *Service) SweepFreeWaitlist(ctx context.Context) {
	if FreePlanEnded {
		return
	}
	if s.waitlist == nil {
		return
	}
	s.nodeMu.RLock()
	byRegion := make(map[string][]store.Node, len(s.nodeRegistry))
	for region, nodes := range s.nodeRegistry {
		if len(nodes) == 0 {
			continue
		}
		byRegion[region] = append([]store.Node(nil), nodes...)
	}
	s.nodeMu.RUnlock()

	for region, nodes := range byRegion {
		_, open, _, err := s.freeRegionStats(ctx, nodes)
		if err != nil {
			log.Printf("SweepFreeWaitlist: region stats %q: %v", region, err)
			continue
		}
		if open <= 0 {
			continue
		}
		s.notifyNextWaitlisted(ctx, region)
	}
}
