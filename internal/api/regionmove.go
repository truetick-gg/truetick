package api

import (
	"context"
	"fmt"
	"log"
	"sort"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// RegionMoveStore is the central-DB side of ChangeServerRegion's cooldown
// stamp (ADR-0079). Direct-to-store, not routed through Cache: like
// FreeReaperStore's reap_warned_at (service.go), region_changed_at has no
// bearing on a node's spec or the proxy hot path (registry.Backend) — there
// is nothing for the write-through cache to project to an agent node, so
// this is a narrow, best-effort port, not a Cache method. Satisfied by
// *store.Store (store.Store.MarkServerRegionChanged, migration 0077).
type RegionMoveStore interface {
	MarkServerRegionChanged(ctx context.Context, serverID string) error
}

// SetRegionMoveStore wires the region-change cooldown store (optional
// dependency, same convention as SetFreeReaperStore/SetTickHistoryStore).
// nil means a completed region change never stamps region_changed_at, so
// regionCooldownLeft always reports the cooldown expired — fail-OPEN, not a
// refusal, matching the "best-effort, never fails the move" contract
// runRegionChange documents at its call site.
func (s *Service) SetRegionMoveStore(r RegionMoveStore) { s.regionMoveStore = r }

// regionChangeCooldown is the minimum time between two region changes of one
// server. Deliberately NOT ownerMoveCooldown (1h, ownermove.go): that one
// rations an escape from a node that filled up — someone else's problem
// landing on this customer — while a region change is a deliberate choice
// about where the server lives. A day is long enough that a multi-GB copy
// across an ocean cannot be spammed, and short enough that a wrong choice is
// not a week-long mistake.
const regionChangeCooldown = 24 * time.Hour

// ListServerMoveRegions answers which regions srv could move to right now
// (ADR-0079). Each verdict is memoised for moveSizeTTL by moveRegionVerdicts
// below (moveRegionsCache, keyed by server id) rather than measured on every
// call — but the memo is dropped the instant the facts under it change: while
// a move is in flight (moveRegionVerdicts' Moving check bypasses and drops the
// entry) and the moment one is accepted or finishes (forgetMoveRegions,
// called from ChangeServerRegion and runRegionChange). A verdict stale for up
// to the TTL is safe because ChangeServerRegion re-derives every gate from
// scratch when the button is actually pressed: the worst a stale "eligible"
// can produce is one honest refusal on a click, self-correcting on the next
// poll — never a customer stranded believing a dead control still works. A
// region that fills up retracts itself within that same TTL, the same choice
// ADR-0073's move offer makes.
//
// Deliberately NOT called from toPB: that function backs ListServers and
// AdminListServers over the whole fleet, and every verdict here reaches
// router.CapacityForNode — a live remote RPC per candidate node. The final fix
// wave of ADR-0073 removed exactly that shape from the list path.
func (s *Service) ListServerMoveRegions(ctx context.Context, r *pb.ListServerMoveRegionsRequest) (*pb.ListServerMoveRegionsResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	// currentRegion is read separately from the nodeRegistry walk below and
	// BEFORE it, never nested inside its RLock (recursive RLock is only safe
	// today; a writer queued between the two acquisitions can deadlock it —
	// not worth risking for a read this cheap).
	//
	// SetNodeRegistry indexes nodeRegistry by ACTIVE nodes only, but
	// regionForNode resolves from nodeByID, which is not so filtered (fix
	// round 1, finding 3). A region whose last active node just dropped out
	// (cordoned, deleted) is a real gap in nodeRegistry, and srv's own region
	// can be exactly that region — the server sits on a now-inactive node.
	// Without this, that region would silently vanish from the response
	// instead of appearing, ineligible, with "this server is already in this
	// region": the panel would show no current-region row at all, which is a
	// worse lie than a disabled one — it looks like the server isn't
	// anywhere.
	currentRegion := s.regionForNode(srv.NodeID)

	s.nodeMu.RLock()
	regions := make([]string, 0, len(s.nodeRegistry)+1)
	seen := make(map[string]bool, len(s.nodeRegistry)+1)
	for region := range s.nodeRegistry {
		regions = append(regions, region)
		seen[region] = true
	}
	s.nodeMu.RUnlock()
	if currentRegion != "" && !seen[currentRegion] {
		regions = append(regions, currentRegion)
	}
	sort.Strings(regions)

	out := &pb.ListServerMoveRegionsResponse{}
	// Measured once per call, memoised for a minute (moveSizeTTL). Only for a
	// hibernated server: a running one is not a move candidate at all, and its
	// data dir is changing under the walk.
	if srv.State == "hibernated" {
		out.MoveSizeMb = s.moveSizeMB(ctx, srv.ID)
	}
	for _, row := range s.moveRegionVerdicts(ctx, srv, regions) {
		out.Regions = append(out.Regions, &pb.ServerMoveRegion{
			Region:   row.region,
			Label:    regionDefaultLabel(row.region),
			Eligible: row.eligible,
			Reason:   row.reason,
		})
	}
	return out, nil
}

// moveRegionRow is one region's memoised verdict. A plain value, not the
// *pb.ServerMoveRegion the response carries: a cached pointer handed to two
// concurrent callers is one mutation away from a shared-state bug, and the
// proto message is cheap to rebuild per call.
type moveRegionRow struct {
	region   string
	eligible bool
	reason   string
}

// moveRegionsEntry is one server's full verdict set and the moment it was
// computed — moveSizeEntry's shape (ownermove.go), one field over.
type moveRegionsEntry struct {
	rows []moveRegionRow
	at   time.Time
}

// moveRegionsCacheMax bounds moveRegionsCache exactly as moveSizeCacheMax
// bounds moveSizeCache: entries are only ever created for a server whose
// detail page is open, but nothing else would remove one, so expired entries
// are purged when the map grows past this.
const moveRegionsCacheMax = 512

// moveRegionVerdicts answers every region for ONE server, memoised for
// moveSizeTTL (whole-branch review, IMPORTANT 8).
//
// Why a cache at all. Every verdict runs regionCapabilityRefusal and
// pickMigrationTargetIn, and both reach router.CapacityForNode — an uncached
// live cluster GetCapacity RPC per candidate node — while moveSizeMB above
// adds a remote directory walk. This RPC is fetched inside the server detail
// page's Promise.all, and that page is re-rendered by LivePoller every 4 s per
// open tab. When the other region is full (EU's normal state) the picker walks
// EVERY node there before answering "", so an open tab was several
// transatlantic round-trips fifteen times a minute.
//
// Why a stale verdict is acceptable, when the rest of this RPC insists on
// being measured live. The verdict is only ever a rendering decision — whether
// the control draws enabled and what sentence sits under it. ChangeServerRegion
// re-derives every gate from scratch when the button is actually pressed and
// picks the machine THERE, so the worst case a stale verdict can produce is a
// single honest refusal on a click, self-correcting on the next poll. The
// un-memoised alternative is not "more truthful", it is a transatlantic RPC
// storm that makes the page slower for the owner and the node busier for every
// other customer on it — the same trade moveSizeTTL already documents, for the
// same TTL.
//
// Keyed by server id alone: every input a verdict reads is a property of the
// server or of the fleet, never of the caller, so two owners of one server see
// the same rows — as they must.
func (s *Service) moveRegionVerdicts(ctx context.Context, srv store.Server, regions []string) []moveRegionRow {
	// One exception to the TTL: a move already in flight must retract every
	// offer on the very NEXT render, not up to a minute later. Fix round 1's
	// CRITICAL 1 is precisely that a region change holds State ==
	// "hibernated" for the whole copy, so a list that keeps offering regions
	// during it looks perfectly idle while the click refuses — re-introducing
	// that window through a cache would undo the fix it already paid for.
	// Costs nothing: the latch is in-memory and every verdict short-circuits
	// on it before reaching a node or the database, so the uncached path here
	// is cheaper than a cached one. The pre-move entry is dropped rather than
	// left to expire, so the render after the move finishes is recomputed too.
	if s.moves != nil && s.moves.Moving(srv.ID) {
		s.forgetMoveRegions(srv.ID)
		return s.computeMoveRegionVerdicts(ctx, srv, regions)
	}
	s.moveRegionsMu.Lock()
	e, ok := s.moveRegionsCache[srv.ID]
	s.moveRegionsMu.Unlock()
	if ok && time.Since(e.at) < moveSizeTTL && sameRegionSet(e.rows, regions) {
		return e.rows
	}
	rows := s.computeMoveRegionVerdicts(ctx, srv, regions)
	now := time.Now()
	s.moveRegionsMu.Lock()
	if s.moveRegionsCache == nil {
		s.moveRegionsCache = map[string]moveRegionsEntry{}
	}
	if len(s.moveRegionsCache) >= moveRegionsCacheMax {
		for id, old := range s.moveRegionsCache {
			if now.Sub(old.at) >= moveSizeTTL {
				delete(s.moveRegionsCache, id)
			}
		}
	}
	s.moveRegionsCache[srv.ID] = moveRegionsEntry{rows: rows, at: now}
	s.moveRegionsMu.Unlock()
	return rows
}

// computeMoveRegionVerdicts is the uncached walk — one verdict per region, in
// the order the caller asked for them.
func (s *Service) computeMoveRegionVerdicts(ctx context.Context, srv store.Server, regions []string) []moveRegionRow {
	rows := make([]moveRegionRow, 0, len(regions))
	for _, region := range regions {
		eligible, reason := s.moveRegionVerdict(ctx, srv, region)
		rows = append(rows, moveRegionRow{region: region, eligible: eligible, reason: reason})
	}
	return rows
}

// forgetMoveRegions drops one server's memoised verdict set, so the next read
// is measured again. Called where the facts underneath a verdict change in a
// way the TTL alone would hide: a move accepted, and a move finished (the
// server is then in a different region, under a fresh cooldown).
func (s *Service) forgetMoveRegions(serverID string) {
	s.moveRegionsMu.Lock()
	delete(s.moveRegionsCache, serverID)
	s.moveRegionsMu.Unlock()
}

// sameRegionSet reports whether a cached verdict set still answers exactly the
// regions being asked about. The caller's region list is derived from the node
// registry plus the server's own region, both of which can change inside the
// TTL (a node onboarded, the server's own node cordoned) — and a cached set
// that is missing a region would drop it from the response entirely, which
// ListServerMoveRegionsKeepsCurrentRegionWhenItsLastNodeIsInactive already
// establishes is a worse answer than an ineligible row. Both slices are sorted
// by construction (ListServerMoveRegions sorts, and rows are built in that
// order), so this is a straight walk.
func sameRegionSet(rows []moveRegionRow, regions []string) bool {
	if len(rows) != len(regions) {
		return false
	}
	for i := range rows {
		if rows[i].region != regions[i] {
			return false
		}
	}
	return true
}

// moveRegionVerdict is ONE region's answer for ONE server: the same gates
// ChangeServerRegion enforces, in the same order. The only gate genuinely
// missing here is the caller's ROLE — this is a read, not a mutation, and
// ownServer (the caller) already ran the ownership/account-scoping check
// before this function is ever reached, so there is nothing left to
// re-verify about who is asking.
//
// The in-flight-move latch (s.moves.Moving) is deliberately NOT among the
// omissions, despite an earlier draft of this function defending its
// absence as "not about the region" — that defence was wrong (fix round 1,
// CRITICAL 1). A region change holds srv.State == "hibernated" for the
// ENTIRE duration of the copy, so without this check every gate below it —
// including the hibernated check right above it — reads a server that looks
// perfectly idle, and this list would keep offering every other region as
// eligible for as long as the move already under way takes to finish. The
// click then refuses: exactly the failure this function's own doc comment
// says it exists to prevent, just delayed until the copy is already
// running. ownermove.go hit the identical shape first — its Moving check
// (ownermove.go, ownerMoveTarget) and the regression test for it
// (TestOwnerMoveTargetSilentWhileMoving, ownermove_test.go) are the
// precedent this follows.
//
// The latch is checked AFTER the hibernated check rather than before it
// (contrast ownerMoveResolve, which checks Moving first): a server that is
// not hibernated at all is refused for that more specific, cheaper-to-state
// reason ("stop the server first…") regardless of any move latch, and only
// once a server IS hibernated does "is it idle, or hibernated because a
// move is running" become a real question this function has to answer. Both
// checks are in-memory and cheap; moveBlockerRefusal below is the first one
// that reaches the database (see its own doc comment on ordering for cost).
func (s *Service) moveRegionVerdict(ctx context.Context, srv store.Server, region string) (bool, string) {
	if region == s.regionForNode(srv.NodeID) {
		return false, regionMoveAlreadyThere(region)
	}
	// "Stop the server first" is false for a server that is mid-install:
	// there is nothing to stop, and moveBlockerRefusal below owns that state
	// with a sentence that is true ("no consistent state on disk to copy
	// yet"). MINOR 4. The two install states are read from MoveBlockers, the
	// one derivation of that list, rather than re-spelled here.
	if srv.State != "hibernated" && !MoveBlockers(srv, false).Installing {
		return false, regionMoveStopFirst
	}
	if s.moves != nil && s.moves.Moving(srv.ID) {
		return false, regionMoveAlreadyMoving
	}
	if err := s.moveBlockerRefusal(ctx, srv); err != nil {
		return false, status.Convert(err).Message()
	}
	// ONE measurement of what this server needs from a machine, feeding both
	// the reason below and the candidate predicate further down (whole-branch
	// review, CRITICAL 1). The write side does exactly the same, in the same
	// order — which is what keeps the two sides in lockstep BY CONSTRUCTION
	// rather than by two hand-kept call sequences.
	needs := s.hostNeedsFor(ctx, srv)
	if err := s.regionCapabilityRefusal(srv, region, needs); err != nil {
		return false, status.Convert(err).Message()
	}
	if left, ok := s.regionCooldownLeft(srv); !ok {
		return false, regionMoveCooldown(left)
	}
	if err := s.freeExistenceRefusal(ctx, srv, region); err != nil {
		return false, status.Convert(err).Message()
	}
	if s.pickMigrationTargetIn(srv, region, s.regionMoveCandidate(srv, needs)) == "" {
		return false, regionMoveNoRoom(region)
	}
	return true, ""
}

// freeExistenceRefusal reports why region's FREE TIER cannot take srv, or nil
// when it can. The arrival half of the free-tier existence cap (whole-branch
// review, IMPORTANT 3).
//
// capacityGateFits (admin_migrate.go) answers RAM and the free-pool CORES
// budget, and nothing on the move path ever consulted the EXISTENCE cap — the
// separate, larger per-region budget that CreateServer enforces
// (pickNodeForCreate's errFreePoolFull), GetFreeAvailability publishes to
// /free, and SweepFreeWaitlist acts on. The cap is deliberately a multiple of
// the core budget (free_existence_factor, migration 0043) precisely because
// sleeping servers cost no cores, so "cores free, existence slots full" is the
// NORMAL state of a healthy free region, not an edge case.
//
// Without this, a free-tier owner could move into a region whose free slots
// were full and whose queue was waiting — jumping that queue, while /free kept
// reporting 0 open and the person at its head kept waiting for a slot that had
// just been taken by someone who never queued for it. The branch got the
// DEPARTURE side right (notifyRegionDeparture wakes the old region's waitlist)
// and left the arrival side open.
//
// Enforced, not exempted: the product decision was that a free server MAY
// change region, not that it may bypass the cap every other path upholds.
//
// One derivation, not a second one: freeRegionStats is the same function
// GetFreeAvailability calls, so the number refused here and the number shown on
// /free are the same computation (honesty invariant, rule 5) — never two
// hand-copied readings that can disagree about what "full" means.
//
// Fails CLOSED on an unreadable count, like every other gate on this path: "we
// could not check" must not resolve to permission when the cost of being wrong
// is a queue jumped.
func (s *Service) freeExistenceRefusal(ctx context.Context, srv store.Server, region string) error {
	if srv.Plan != "free" {
		return nil
	}
	nodes := s.nodesForRegion(region)
	if len(nodes) == 0 {
		return status.Error(codes.FailedPrecondition, regionMoveUnavailable(region))
	}
	_, open, _, err := s.freeRegionStats(ctx, nodes)
	if err != nil {
		log.Printf("freeExistenceRefusal: region %q: %v", region, err)
		return status.Error(codes.FailedPrecondition, regionMoveFreeUnknown)
	}
	if open <= 0 {
		return status.Error(codes.ResourceExhausted, regionMoveFreeFull(region))
	}
	return nil
}

// regionCooldownLeft reports the RAW time remaining on the 24h region
// cooldown — not rounded, not formatted; that is moveCooldownMessage's job,
// kept separate so the measurement stays honest and the presentation stays
// swappable. ok=true means the cooldown has expired (or was never started).
func (s *Service) regionCooldownLeft(srv store.Server) (time.Duration, bool) {
	if srv.RegionChangedAt == nil {
		return 0, true
	}
	if left := regionChangeCooldown - time.Since(*srv.RegionChangedAt); left > 0 {
		return left, false
	}
	return 0, true
}

// moveCooldownMessage renders a remaining cooldown duration for a customer
// (fix round 1, finding 4). Go's default Duration format ("23h45m0s") reads
// as an internal debug string, not a sentence a person wrote — this project
// treats an over-precise or robotic user-facing string as a defect. Hours
// and minutes only; the smaller unit is dropped entirely when it is zero
// rather than printed as a false-precision "…0m"/"…0s".
//
// Rounds UP to the next whole minute, never down or to nearest: `left` is a
// live measurement taken mid-request, and rounding down (or Go's own
// nearest-value Duration.Round) can render a message that is already stale
// by the time the customer reads it, claiming the control unlocks a moment
// before it actually will. Rounding up costs at most one minute of
// overstatement, which self-corrects the next time this row is recomputed —
// on the next render once moveRegionVerdicts' TTL memo of it (moveSizeTTL,
// see that function's doc comment above) has expired, sooner if a move
// landing or finishing drops the cached entry first. Rounding down would be
// a message that promises sooner than the
// gate itself allows: the same class of bug — an enabled-looking control
// that refuses — this RPC exists to prevent, just spelled in English instead
// of in Eligible.
func moveCooldownMessage(left time.Duration) string {
	if left > 0 {
		left = ((left + time.Minute - 1) / time.Minute) * time.Minute
	}
	h := left / time.Hour
	m := (left % time.Hour) / time.Minute
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// ChangeServerRegion moves a hibernated server to another region (ADR-0079).
//
// The owner names the REGION; the machine inside it is ours to pick, so this
// can never become a node picker — the same invariant MoveServerToNodeWithRoom
// holds. Unlike that RPC there is no start afterwards: the owner did not press
// Start, the server was asleep, and it arrives asleep (wake-on-join takes it
// from there).
//
// Gates, in order — the same order moveRegionVerdict (the read-side twin)
// walks, with two additions that only exist because this is the WRITE path
// taking raw caller input rather than enumerating known regions: the owner
// rank (a read needs no role check — ownServer's caller already IS the
// reader) up front, and an "unknown region" check right after the own-region
// check, since moveRegionVerdict only ever iterates regions that already
// exist in nodeRegistry and so never has to answer for one that doesn't.
// From there on the two functions walk identically: hibernated; no move
// already in flight; no hard move blocker (moveBlockerRefusal, the one
// derivation); the target region can host this server's spec
// (regionCapabilityRefusal — Provision runs AFTER the node flip, so this must
// be answered before it); the 24h cooldown; and a machine with room.
func (s *Service) ChangeServerRegion(ctx context.Context, r *pb.ChangeServerRegionRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
		return nil, err
	}
	// refuse records every outcome reached from here on, the way MigrateServer
	// does: the owner's timeline is the only place anyone learns what happened
	// on a path nobody is watching live.
	refuse := func(detail string, err error) (*pb.Server, error) {
		s.recordAuditFor(ctx, srv.ID, srv.AccountID, auditActionRegionChangeRefused, detail)
		return nil, err
	}
	current := s.regionForNode(srv.NodeID)
	if r.Region == current {
		return refuse("target region is the server's own region",
			status.Error(codes.InvalidArgument, regionMoveAlreadyThere(r.Region)))
	}
	if len(s.nodesForRegion(r.Region)) == 0 {
		return refuse(fmt.Sprintf("unknown region %q", r.Region),
			status.Error(codes.FailedPrecondition, regionMoveUnavailable(r.Region)))
	}
	// Mid-install is moveBlockerRefusal's state to speak for, not this one's:
	// there is nothing to stop (MINOR 4). MoveBlockers is the one derivation
	// of which states those are.
	if srv.State != "hibernated" && !MoveBlockers(srv, false).Installing {
		return refuse("server not hibernated (state="+srv.State+")",
			status.Error(codes.FailedPrecondition, regionMoveStopFirst))
	}
	if s.moves != nil && s.moves.Moving(srv.ID) {
		return refuse("a move is already in flight",
			status.Error(codes.FailedPrecondition, regionMoveAlreadyMoving))
	}
	if err := s.moveBlockerRefusal(ctx, srv); err != nil {
		return refuse("move blocked: "+err.Error(), err)
	}
	// ONE measurement, feeding both the refusal reason and the candidate
	// predicate below — the same two uses moveRegionVerdict makes of it, in
	// the same order (whole-branch review, CRITICAL 1).
	needs := s.hostNeedsFor(ctx, srv)
	if err := s.regionCapabilityRefusal(srv, r.Region, needs); err != nil {
		return refuse("target region cannot host this server: "+err.Error(), err)
	}
	if left, ok := s.regionCooldownLeft(srv); !ok {
		return refuse(fmt.Sprintf("within the %s region cooldown", regionChangeCooldown),
			status.Error(codes.FailedPrecondition, regionMoveCooldown(left)))
	}
	if err := s.freeExistenceRefusal(ctx, srv, r.Region); err != nil {
		return refuse("target region has no free-tier existence slot: "+err.Error(), err)
	}
	if s.mover == nil {
		log.Printf("ChangeServerRegion: mover not configured")
		return refuse("mover not configured", status.Error(codes.Internal, "region change is not configured"))
	}
	target := s.pickMigrationTargetIn(srv, r.Region, s.regionMoveCandidate(srv, needs))
	if target == "" {
		return refuse(fmt.Sprintf("no node with room in %s", r.Region),
			status.Error(codes.ResourceExhausted, regionMoveNoRoom(r.Region)))
	}
	// The memoised read-side verdict is about to be wrong in both directions
	// (a move is now in flight, and the server is on its way out of `current`),
	// so drop it here rather than let the panel serve it for up to another
	// TTL — see moveRegionVerdicts.
	s.forgetMoveRegions(srv.ID)
	go s.runRegionChange(context.WithoutCancel(ctx), srv, srv.NodeID, target, current, r.Region)
	return s.GetServer(ctx, &pb.GetServerRequest{Id: r.Id})
}

// runRegionChange executes the accepted move. Every outcome lands in the
// per-server audit log, and the failure modes (not landed, landed, unknown)
// are told apart by DATA (the server's current node), never by matching the
// pipeline's error text — see moveFlipLanded.
//
// Runs on a context detached from the request (context.WithoutCancel, set up
// by the caller): a customer closing the tab must not abort a copy mid-flight,
// the same ADR-0063 contract runOwnerMove follows.
func (s *Service) runRegionChange(ctx context.Context, srv store.Server, fromNode, toNode, fromRegion, toRegion string) {
	// However this ends, the memoised verdict set taken before it is no
	// longer a description of this server: on success the region and the
	// cooldown both changed, and on an *_incomplete the node did too.
	defer s.forgetMoveRegions(srv.ID)
	if err := s.mover.Move(ctx, srv.ID, fromNode, toNode); err != nil {
		log.Printf("ChangeServerRegion: %q %s -> %s: %v", srv.ID, fromNode, toNode, err)
		action := auditActionRegionChangeFailed
		switch s.moveFlipLanded(ctx, srv.ID, fromNode, toNode) {
		case flipLanded:
			action = auditActionRegionChangeIncomplete
			log.Printf("ChangeServerRegion: %q flip LANDED but the move did not finish — the server is on %s, the source on %s was not cleaned, and its public address may be stale", srv.ID, toNode, fromNode)
		case flipUnknown:
			action = auditActionMoveUnknown
			log.Printf("ChangeServerRegion: %q: its node could not be confirmed after the failed move (unreadable, or routing and node_id disagree) — whether the flip to %s landed is UNKNOWN; check node_id and where its data is before touching %s or %s", srv.ID, toNode, fromNode, toNode)
		}
		s.recordAuditFor(ctx, srv.ID, srv.AccountID, action, fmt.Sprintf("%s -> %s: %v", fromRegion, toRegion, err))
		return
	}
	if s.regionMoveStore != nil {
		// Best-effort, exactly like runOwnerMove/servermove's MarkMoved: a
		// missed stamp risks an early second change, not data loss. Never fails
		// the move — the server is already in the new region and the audit row
		// below is the true statement regardless of whether this write lands.
		if err := s.regionMoveStore.MarkServerRegionChanged(ctx, srv.ID); err != nil {
			log.Printf("ChangeServerRegion: %q: stamp region_changed_at: %v (cooldown not recorded)", srv.ID, err)
		}
	} else {
		log.Printf("ChangeServerRegion: %q: no region-move store wired — cooldown not recorded", srv.ID)
	}
	s.recordAuditFor(ctx, srv.ID, srv.AccountID, auditActionRegionChange, fmt.Sprintf("%s -> %s", fromRegion, toRegion))
	s.notifyRegionDeparture(ctx, srv, fromRegion)
}

// notifyRegionDeparture wakes fromRegion's free-tier waitlist once srv has
// left it, freeing up a slot (ADR-0079). The free-tier existence cap is
// per-region (free_existence_factor, migration 0043), so a departure opens a
// slot there exactly the way a delete does — and DeleteServer already does
// this (service.go, its own notifyNextWaitlisted call). A paid server
// leaving frees cores, not an existence slot, so this must be a no-op for
// anything but plan "free".
//
// Called from runRegionChange on the context.WithoutCancel(ctx) that
// function already runs on (set up by its caller, ChangeServerRegion) — not
// re-detached here. Fire-and-forget like every other notifyNextWaitlisted
// call site: any store/mailer failure is only logged inside it, never
// returned, so a notification that doesn't go out can never turn an already
// completed move into a reported failure.
func (s *Service) notifyRegionDeparture(ctx context.Context, srv store.Server, fromRegion string) {
	if srv.Plan != "free" {
		return
	}
	s.notifyNextWaitlisted(ctx, fromRegion)
}
