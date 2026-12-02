package main

import (
	"context"
	"errors"
	"fmt"
	"log"

	"mchost/internal/registry"
	"mchost/internal/store"
)

// networkDetacher is the narrow slice of *registry.Cache detachNetworkMember
// needs — kept as an interface so the ambiguous-verify-read branch (task 14
// review fix-round 1) can be unit-tested without a live registry.Cache/
// Postgres. *registry.Cache satisfies this structurally; no changes to that
// type were needed.
type networkDetacher interface {
	SetServerNetwork(ctx context.Context, id, networkID string, publicJoinDisabled bool) (store.Server, error)
}

// auditInserter is the narrow slice of *store.Store detachNetworkMember
// needs — same reasoning as networkDetacher.
type auditInserter interface {
	InsertAudit(ctx context.Context, e store.AuditEntry) error
}

// detachNetworkMember is the ONE detach+audit implementation shared by both
// node-move evacuation paths (task 14): fleetStoreAdapter.DetachNetworkMember
// (autoscaler node-drain) and newMoverDeps's DetachNetworkMember closure
// (admin MigrateServer, the reactive rescue, and the rebalance loop — all
// three share one *servermove.Mover). Extracted here after task-14 review
// fix-round 1 found both call sites had independently written the exact same
// bug: treating ANY error from cache.SetServerNetwork as "nothing happened"
// and returning before InsertAudit — including
// registry.ErrNetworkFlipUnverified, whose entire point is that the write
// DID land and only the verifying re-read failed. This repo has hit "two
// copies of the same logic drift apart" four times before (see this task's
// own brief); one shared implementation instead of two hand-rolled ones is
// how this instance of that class does not become a fifth.
//
// registry.ErrNetworkFlipUnverified is treated as an AUDITED SUCCESS, not a
// failure. SetServerNetwork's two store calls are cleanly separated — the
// write's own error returns immediately, before the verify-read is even
// attempted (see Cache.SetServerNetwork) — so this sentinel by construction
// means the write landed, not "maybe." That is a DELIBERATE departure from
// how registry.Cache.SetServerNode's identical ErrNodeFlipUnverified is
// still treated by every one of its callers (a failure that stops the
// pipeline and asks an operator to check): a wrong guess about node_id risks
// DeprovisionOn destroying the wrong node's data, so staying conservative
// there is correct. Nothing downstream of a network detach carries that
// risk — the very next step either flips node_id unconditionally (Drain) or
// attempts SetServerNode next (Move), and neither depends on having a
// freshly-verified network row in hand; both re-read whatever they need
// fresh off the store on their own. Returning an error here anyway would
// only convert a confirmed-successful write into a false "detach failed"
// that stalls a drain or fails a move for nothing — task-14 review
// fix-round 1 named exactly that ("дрейн встал ложно-отрицательно") as part
// of the bug, not an acceptable conservative default.
func detachNetworkMember(ctx context.Context, cache networkDetacher, audit auditInserter, serverID, accountID, networkID, toNode string) error {
	_, err := cache.SetServerNetwork(ctx, serverID, "", false)
	switch {
	case err == nil:
		// Clean success — fall through to the audit write below.
	case errors.Is(err, registry.ErrNetworkFlipUnverified):
		// The write landed; only the verify-read didn't. Audit it — the
		// detach genuinely happened — and do NOT propagate this as a
		// failure (see the doc comment above for why that would be
		// dishonest about DB state, not merely conservative).
		log.Printf("detachNetworkMember: %s for %s: write landed but the verify-read failed (%v) — auditing the detach anyway", store.ActionNetworkDetachOnMove, serverID, err)
	default:
		// The write itself never landed — genuinely nothing happened.
		return err
	}
	if aerr := audit.InsertAudit(ctx, store.AuditEntry{
		ServerID:  serverID,
		AccountID: accountID,
		Action:    store.ActionNetworkDetachOnMove,
		Detail:    fmt.Sprintf("network %s: detached — moved to %s and network membership does not follow", networkID, toNode),
	}); aerr != nil {
		log.Printf("audit %s for %s: %v (detach itself succeeded)", store.ActionNetworkDetachOnMove, serverID, aerr)
	}
	return nil
}
