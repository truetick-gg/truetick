package api

import (
	"fmt"
	"time"
)

// The sentences a customer reads on the region-change path (ADR-0079).
//
// One condition, ONE sentence — used by the read side (moveRegionVerdict, the
// reason under a control that will not enable) and the write side
// (ChangeServerRegion, the alert when a click loses the race) alike. Before
// this file the two sides worded the same four conditions differently, so an
// owner who pressed a button the moment it went stale got a refusal that did
// not match the line they had just read under it (whole-branch review, MINOR
// 1). Two hand-kept strings drift; one cannot.
//
// Regions are named by LABEL, never by code and never in %q quotes (MINOR 2):
// `region "eu" is not available` is a debug string, not prose. regionLabel
// falls back to the code for a region we have no label for, which is the
// honest answer — better a bare code than an invented name.
//
// Node ids appear NOWHERE here (IMPORTANT 4). internal/api/audit.go states the
// rule the owner-facing audit projection already enforces: the client does not
// know, and must not know, which machine their server runs on. A refusal is
// the same surface — so the owner is told about the REGION, and the node id
// stays in the log line beside it, where the operator debugging the same
// refusal reads it.

// regionLabel is the customer-facing name of a region.
func regionLabel(region string) string { return regionDefaultLabel(region) }

// regionMoveAlreadyThere: the target is the region the server is already in.
func regionMoveAlreadyThere(region string) string {
	return fmt.Sprintf("this server is already in %s", regionLabel(region))
}

// regionMoveUnavailable: we have no active machine in that region at all —
// including a region code that does not exist, which from the customer's side
// is the same fact and needs no separate sentence.
func regionMoveUnavailable(region string) string {
	return fmt.Sprintf("region %s is not available", regionLabel(region))
}

// regionMoveStopFirst: the server is awake. Deliberately NOT shown for a
// server that is mid-install — there is nothing to stop there, and the install
// blocker has its own true sentence (MINOR 4).
const regionMoveStopFirst = "stop the server first: a region change copies its world, and copying a live world would corrupt it"

// regionMoveAlreadyMoving: a move is in flight for this server.
const regionMoveAlreadyMoving = "this server is already moving. Wait for that move to finish before changing region"

// regionMoveCooldown: the 24h cooldown has not expired. The duration is
// rendered by moveCooldownMessage, which rounds UP so the sentence never
// promises the control unlocks sooner than the gate allows.
func regionMoveCooldown(left time.Duration) string {
	return fmt.Sprintf("this server changed region recently. You can change it again in %s", moveCooldownMessage(left))
}

// regionMoveNoRoom: no machine in the region can take this server right now.
// Covers both halves of the candidate predicate (capacity and capability) by
// construction, since a machine that cannot build the server is not a machine
// with room FOR THIS SERVER.
func regionMoveNoRoom(region string) string {
	return fmt.Sprintf("no machine in %s has room for this server right now. Try again shortly", regionLabel(region))
}

// regionMoveFreeFull: the region's free tier has no existence slot open.
func regionMoveFreeFull(region string) string {
	return fmt.Sprintf("the free tier in %s is full right now. A free server can only move to a region that has an open slot",
		regionLabel(region))
}

// regionMoveFreeUnknown: we could not read the free tier's availability.
const regionMoveFreeUnknown = "we could not check the free tier's availability in that region. Try again"

// --- capability, and the two outcomes that must not be confused ------------
//
// Failing closed is right on this path — a CurseForge server flipped onto a
// keyless node arrives with no container, because Provision runs after the
// flip. But the SENTENCE must say which of the two things happened, and the
// earlier draft wrapped one inside the other, producing: `no machine in region
// "eu" can host this server: we could not verify whether that region can host
// this server — try again` — an assertion retracted by its own tail (IMPORTANT
// 5). Either we measured every machine and none qualified, or we did not
// manage to measure, and the customer is owed whichever is true.

// capabilityCurseForge is the cause clause for the one per-node capability
// that exists today, written so it composes into both a region-level and a
// single-machine refusal. A second capability adds a second clause here, not a
// second sentence at every call site.
const capabilityCurseForge = "install CurseForge content, and this server uses it"

// regionCannotHost: MEASURED — every active machine in the region was read,
// and none of them can build this server's spec.
func regionCannotHost(region, cause string) string {
	return fmt.Sprintf("no machine in %s can %s", regionLabel(region), cause)
}

// regionHostUnknown: NOT measured — at least one machine could not be read, or
// the server's own spec could not be, so "no machine there can host it" is a
// claim we never established. Refuses all the same; says why honestly.
func regionHostUnknown(region string) string {
	return fmt.Sprintf("we could not check whether %s can host this server right now. Try again", regionLabel(region))
}

// nodeCannotHost / nodeHostUnknown are the same two outcomes for a caller who
// named ONE machine (MigrateServer's operator). "The target machine" loses
// nothing there — the caller chose it — and the id still reaches the log.
func nodeCannotHost(cause string) string {
	return fmt.Sprintf("the target machine cannot %s", cause)
}

const nodeHostUnknown = "we could not check whether the target machine can host this server right now. Try again"
