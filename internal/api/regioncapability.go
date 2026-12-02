package api

import (
	"context"
	"fmt"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/store"
)

// serverUsesCurseForge reports whether srv's spec contains ANY CurseForge
// reference — the modpack platform or a single mod row. Both hit the same
// refusal in provision.BuildEnv on a node with no CF_API_KEY
// (internal/provision/env.go:178 and :217), so both must be covered: a Paper
// server with one CF plugin is stranded on a keyless node exactly like a CF
// modpack is.
//
// Fails CLOSED, like serverHasDatabase in moveblockers.go: an unreadable mod
// list returns an error, never a bare false. "We could not check" must not
// read as "there is nothing there" on a path whose job is to refuse moves that
// break something.
func (s *Service) serverUsesCurseForge(ctx context.Context, srv store.Server) (bool, error) {
	if srv.ModpackPlatform == "CURSEFORGE" {
		return true, nil
	}
	if s.mods == nil {
		return false, fmt.Errorf("mod store not configured")
	}
	rows, err := s.mods.ListServerMods(ctx, srv.ID)
	if err != nil {
		return false, fmt.Errorf("list mods: %w", err)
	}
	for _, m := range rows {
		if m.Source == "curseforge" {
			return true, nil
		}
	}
	return false, nil
}

// serverHostNeeds is the per-SERVER half of "can this machine build this
// server's container": what the spec requires of whatever node ends up
// provisioning it, and whether we could find that out at all.
//
// It exists because the answer depends ONLY on the server, while the predicate
// it feeds is now evaluated once per candidate NODE inside
// pickMigrationTargetIn's loop (whole-branch review, CRITICAL 1).
// serverUsesCurseForge reaches the mod store, so re-deriving it per candidate
// would multiply a database read by the region's node count for an answer that
// cannot differ between them — on a path the panel polls. Resolved once per
// call, then carried by value.
type serverHostNeeds struct {
	// curseForge: the spec carries a CurseForge reference, so only a node
	// with CF_API_KEY can build it.
	curseForge bool
	// unknown: we could not determine the above at all. Every node is then
	// refused — fail CLOSED, the same rule serverUsesCurseForge itself
	// follows. "We could not check" must never resolve to permission on a
	// path whose job is to refuse moves that break something.
	unknown bool
}

// hostNeedsFor resolves srv's per-node requirements once. A read failure is
// logged here — the caller only ever sees "unknown" — and refuses every node.
func (s *Service) hostNeedsFor(ctx context.Context, srv store.Server) serverHostNeeds {
	needsCF, err := s.serverUsesCurseForge(ctx, srv)
	if err != nil {
		log.Printf("hostNeedsFor: %q: %v", srv.ID, err)
		return serverHostNeeds{unknown: true}
	}
	return serverHostNeeds{curseForge: needsCF}
}

// nodeHostAnswer is ONE machine's verdict. Three states, not two, because
// "we measured and it cannot" and "we could not measure" are different facts
// that owe the customer different sentences (whole-branch review, IMPORTANT 5)
// — even though both refuse.
type nodeHostAnswer struct {
	// ok: this machine can build the spec.
	ok bool
	// unknown: we could not find out. Refuses, but nothing may be asserted
	// about what the machine can or cannot do.
	unknown bool
	// cause, when the answer is a MEASURED refusal, is the clause naming what
	// the machine cannot do (capabilityCurseForge). Never the node's identity
	// — see regionmovecopy.go.
	cause string
}

// nodeHostCheck answers whether node can provision a spec with these needs.
//
// Today the only capability that varies per node is the CurseForge rail. The
// function is shaped as "what does this spec need / does this node have it"
// rather than as a bare CF check, so the next per-node capability is one clause
// here and not a second call site in every caller.
func (s *Service) nodeHostCheck(needs serverHostNeeds, node store.Node) nodeHostAnswer {
	if needs.unknown {
		// The server's OWN spec could not be read — nothing machine-specific
		// about this, and it refuses every candidate equally.
		return nodeHostAnswer{unknown: true}
	}
	if !needs.curseForge {
		return nodeHostAnswer{ok: true}
	}
	snap, ok := s.router.CapacityForNode(node.ID)
	if !ok {
		return nodeHostAnswer{unknown: true}
	}
	if !snap.CurseForgeEnabled {
		// Also the answer for an agent predating the field: proto3's zero is
		// "not confirmed", and on this path that must refuse. Failing closed
		// costs an honest "not available right now"; failing open costs a
		// server flipped onto a node that cannot build its container.
		//
		// Counted as MEASURED rather than unknown deliberately: the snapshot
		// arrived, and what it says — with the "zero means not confirmed"
		// contract every touch point of this field documents — is that this
		// machine will not install CurseForge content. "Not confirmed" is a
		// statement about the field, not about whether we heard back.
		return nodeHostAnswer{cause: capabilityCurseForge}
	}
	return nodeHostAnswer{ok: true}
}

// nodeCanHostNeeds is nodeHostCheck as a status error, for a caller that named
// ONE machine and wants a reason.
func (s *Service) nodeCanHostNeeds(needs serverHostNeeds, node store.Node) error {
	a := s.nodeHostCheck(needs, node)
	switch {
	case a.ok:
		return nil
	case a.unknown:
		log.Printf("nodeCanHost: node %q: capability not confirmed for this spec", node.ID)
		return status.Error(codes.FailedPrecondition, nodeHostUnknown)
	default:
		log.Printf("nodeCanHost: node %q cannot %s", node.ID, a.cause)
		return status.Error(codes.FailedPrecondition, nodeCannotHost(a.cause))
	}
}

// nodeCanHost is nodeCanHostNeeds against ONE explicit node, resolving the
// server's needs itself. That is MigrateServer's shape: the operator named the
// target, so there is no candidate loop to hoist anything out of.
func (s *Service) nodeCanHost(ctx context.Context, srv store.Server, node store.Node) error {
	return s.nodeCanHostNeeds(s.hostNeedsFor(ctx, srv), node)
}

// regionMoveCandidate is the candidate predicate BOTH region-move call sites
// hand to pickMigrationTargetIn (whole-branch review, CRITICAL 1).
//
// Before this, the capability gate and the pick were two separate statements:
// regionCapabilityRefusal returned nil as soon as ONE active node in the region
// could host the server, and the very next line asked the picker for a node —
// whose only extra predicate was moveTargetEligible's public-IP check. Nothing
// ever asked about the machine actually chosen, and the picker takes the first
// node in ID order that has room. EU is a genuinely mixed-capability region
// (docs/ops/fleet.md records CF_API_KEY as mandatory on new EU nodes, and eu-1
// having none) and eu-1 sorts first — so a CurseForge server offered "eu"
// landed on eu-1, where Provision, which runs AFTER the node flip, could never
// build its container.
//
// Folding the capability answer INTO the predicate is what makes the read side
// and the write side agree by construction rather than by two matching call
// sequences. regionCapabilityRefusal stays the thing that produces the REASON
// the owner reads; it can no longer disagree with the pick.
//
// This is only what the admin path already did: MigrateServer runs nodeCanHost
// against its explicit target (admin_migrate.go). The owner path was strictly
// weaker than the operator path it was modelled on.
func (s *Service) regionMoveCandidate(srv store.Server, needs serverHostNeeds) func(store.Node) bool {
	eligible := s.moveTargetEligible(srv)
	return func(n store.Node) bool {
		return eligible(n) && s.nodeHostCheck(needs, n).ok
	}
}

// regionCapabilityRefusal reports why NO active node of region can host a
// server with these needs, or nil when at least one can. The region-level
// answer a caller needs before it offers the region at all (ADR-0079), and the
// sentence the owner reads under a control that will not enable.
//
// needs is passed in rather than resolved here so the refusal REASON and
// regionMoveCandidate's predicate are one measurement taken once (CRITICAL 1).
// Callers get it from hostNeedsFor.
//
// nodesForRegion returns a region's ACTIVE nodes only — SetNodeRegistry
// (service.go) indexes nodeRegistry by state == "active" — so this loop needs
// no state filter of its own, and a region with nothing in it is already
// answered by the len check above the loop. An earlier draft carried both a
// per-node `n.State != "active"` guard and a "no active machine right now"
// message for the case where every node was skipped by it. Neither could ever
// be reached, and a customer-facing sentence nobody can ever read is worse than
// none: the next reader takes it for a live code path and reasons from it.
//
// THE TWO REFUSALS ARE TOLD APART (IMPORTANT 5). An earlier draft wrapped
// whatever the last machine said inside "no machine in region %q can host this
// server: …", which for an unreadable machine produced an assertion retracted
// by its own tail. A single machine we could not read means we never
// established that no machine can host the server — so an unknown anywhere in
// the walk outranks the measured refusals, and the sentence says we could not
// check. Both still refuse; only one of them claims to know why.
func (s *Service) regionCapabilityRefusal(srv store.Server, region string, needs serverHostNeeds) error {
	nodes := s.nodesForRegion(region)
	if len(nodes) == 0 {
		return status.Error(codes.FailedPrecondition, regionMoveUnavailable(region))
	}
	var unknown bool
	cause := ""
	for _, n := range nodes {
		a := s.nodeHostCheck(needs, n)
		switch {
		case a.ok:
			return nil
		case a.unknown:
			unknown = true
			log.Printf("regionCapabilityRefusal: %q: node %q: capability not confirmed", srv.ID, n.ID)
		default:
			cause = a.cause
			log.Printf("regionCapabilityRefusal: %q: node %q cannot %s", srv.ID, n.ID, a.cause)
		}
	}
	if unknown || cause == "" {
		return status.Error(codes.FailedPrecondition, regionHostUnknown(region))
	}
	return status.Error(codes.FailedPrecondition, regionCannotHost(region, cause))
}
