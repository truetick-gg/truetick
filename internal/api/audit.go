package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// AuditStore is the subset of *store.Store the audit RPCs need.
// Satisfied by *store.Store.
type AuditStore interface {
	InsertAudit(ctx context.Context, e store.AuditEntry) error
	// ListAudit lists every row under the id — admin forensics, which wants
	// the history of whatever held the name.
	ListAudit(ctx context.Context, serverID string, limit int) ([]store.AuditEntry, error)
	// ListAuditSince lists the rows written for accountID at or after since —
	// the owner's view, bounded to the server that now holds the id.
	ListAuditSince(ctx context.Context, serverID, accountID string, since time.Time, limit int) ([]store.AuditEntry, error)
}

// SetAuditStore wires the audit log data store (called from main.go after
// construction, mirroring SetScheduleStore / SetDatabaseStore).
func (s *Service) SetAuditStore(a AuditStore) { s.auditStore = a }

// Audit actions whose Detail carries FLEET TOPOLOGY — node ids, and on a
// refusal the free RAM / free cores of a node the customer does not own.
// Named constants because two places must agree on the exact string: the
// record sites (admin_migrate.go, service.go) and ownerAuditDetail below.
const (
	auditActionMigrate        = "admin.migrate"
	auditActionMigrateRefused = "admin.migrate_refused"
	auditActionMigrateFailed  = "admin.migrate_failed"
	// auditActionMigrateIncomplete is a failed move that got PAST the node
	// flip: the server now lives on the target and is reachable there, but a
	// later step did not finish — most consequentially the DNS repoint, which
	// leaves the customer's public address pointing at the node they just left.
	// Split out from auditActionMigrateFailed because that action's
	// owner-facing text promises the server stayed available, and after the
	// flip that promise can be exactly false. See Service.moveFlipLanded.
	auditActionMigrateIncomplete = "admin.migrate_incomplete"
	auditActionReactiveMigrate   = "server.reactive_migrate"
	// auditActionReactiveMigrateIncomplete is the same post-flip outcome on the
	// reactive rescue path (tryReactiveMigrateOnCapacityRefusal), where the
	// client only ever sees the original capacity refusal — so without this row
	// nobody would learn the server had in fact been moved and left with a
	// stale address.
	auditActionReactiveMigrateIncomplete = "server.reactive_migrate_incomplete"
	// auditActionOwnerMove is MoveServerToNodeWithRoom's success outcome
	// (ownermove.go, ADR-0073): the owner's own hibernated server was moved,
	// at their request, because their node refused to admit it and another
	// node in the same region could.
	auditActionOwnerMove = "server.owner_move"
	// auditActionOwnerMoveFailed is a failure that never got past the node
	// flip — the server stayed exactly where it was, mirroring
	// auditActionMigrateFailed's "true by construction" guarantee (see
	// moveFlipLanded and the const block comment above it).
	auditActionOwnerMoveFailed = "server.owner_move_failed"
	// auditActionOwnerMoveIncomplete is the post-flip failure: the server
	// already lives on the target node, the source was not cleaned up, and its
	// public address may still point at the node it left. Split out from
	// auditActionOwnerMoveFailed for the same reason auditActionMigrateFailed
	// is split from auditActionMigrateIncomplete — that action's owner-facing
	// text promises the server stayed put, and after the flip that promise is
	// false.
	auditActionOwnerMoveIncomplete = "server.owner_move_incomplete"
	// auditActionOwnerMoveStartFailed is the move's OWN success (the copy and
	// the node flip both completed — auditActionOwnerMove is also recorded)
	// followed by a failed post-move start (fix round 1, Minor 2). Distinct
	// from auditActionOwnerMoveIncomplete: the flip landed cleanly and
	// nothing about the SERVER's location is in question here, only that the
	// start the customer's press implied ("moved and started") did not
	// happen — auditActionOwnerMove's "at your request" success sentence
	// would otherwise read as the whole story while the server sits
	// hibernated on the target with no error visible anywhere else.
	auditActionOwnerMoveStartFailed = "server.owner_move_start_failed"

	// The four ChangeServerRegion outcomes (ADR-0079, task 8). Same three-way
	// split as the node-move actions above and for the same reason: the
	// "stayed where it was" promise on auditActionRegionChangeFailed is true
	// only before the node flip — see moveFlipLanded.
	auditActionRegionChange           = "server.region_change"
	auditActionRegionChangeRefused    = "server.region_change_refused"
	auditActionRegionChangeFailed     = "server.region_change_failed"
	auditActionRegionChangeIncomplete = "server.region_change_incomplete"

	// auditActionMoveUnknown is a failed move whose outcome could not be
	// confirmed: the server's node_id or its routing entry was unreadable
	// afterwards, or the two named different nodes (moveFlipLanded's
	// flipUnknown). Neither "it stayed where it was" (every *_failed action)
	// nor "it moved" (every *_incomplete) is known to be true then, so it gets
	// its own action with an owner text that claims neither (orphan-guard
	// review, M-7 and I-1). One action for all four move paths: the stored
	// detail and the actor tell them apart on the admin timeline.
	auditActionMoveUnknown = "server.move_outcome_unknown"
)

// ownerAuditDetails is the owner-facing rewrite of those details. The stored
// row keeps the full text — the admin timeline (AdminServerTimeline) reads it
// unchanged, because an operator debugging a failed live smoke needs the node
// ids. Only the OWNER projection is rewritten, and it is a REPLACEMENT rather
// than a filter: a filter has to anticipate every shape the detail can take
// (a wrapped pipeline error naming both nodes, a capacity refusal quoting
// another node's free cores), a replacement cannot leak by omission.
//
// Spec §9 says the client does not know and must not know which node their
// server runs on. The FACT is not hidden — the customer's own server did move,
// and that belongs in their log — only the topology is. A "same region" claim
// is not decoration, it must trace to code that actually guarantees it:
// pickReactiveMigrationTarget's region filter still does (reactive rescue,
// below), but MigrateServer's admin path no longer does (ADR-0079 removed
// that check deliberately — the owner-facing ChangeServerRegion does
// cross-region moves on purpose), so auditActionMigrate/Incomplete below make
// no region claim at all.
// "the server stayed available" on auditActionMigrateFailed is a claim, and it
// is true by construction rather than by hope: that action is recorded ONLY
// when the node flip did not land (Service.moveFlipLanded), which is exactly
// the case where the pipeline left the source untouched and the server still
// wakes where it always did. A move that failed AFTER the flip is a different
// action with a different sentence — it must not promise availability, because
// the very failure this branch exists for (a DNS record still pointing at the
// old node) is players being told the server is currently unavailable.
var ownerAuditDetails = map[string]string{
	auditActionMigrate:                   "moved to another machine",
	auditActionReactiveMigrate:           "moved to another node in the same region to start it",
	auditActionMigrateRefused:            "a move to another node was not started",
	auditActionMigrateFailed:             "a move to another node did not complete; the server stayed available",
	auditActionMigrateIncomplete:         "moved to another machine, but the move did not finish. The server's address may still point at the old machine; contact support if players cannot connect",
	auditActionReactiveMigrateIncomplete: "moved to another node in the same region, but the move did not finish. The server's address may still point at the old node; contact support if players cannot connect",
	// The four MoveServerToNodeWithRoom outcomes (ownermove.go, ADR-0073):
	// the three below plus auditActionOwnerMoveStartFailed further down.
	// Same three-way split as the admin/reactive migrate actions above, for
	// the same reason: auditActionOwnerMoveFailed's "stayed where it was" is
	// true only pre-flip, so a post-flip failure needs its own sentence that
	// does not promise that.
	auditActionOwnerMove:           "moved to another machine with room, at your request",
	auditActionOwnerMoveFailed:     "could not be moved to another machine. It stayed where it was and nothing was lost",
	auditActionOwnerMoveIncomplete: "moved to another machine, but the move did not finish. The server's address may still point at the old machine; contact support if players cannot connect",
	// fix round 1, Minor 2: the move itself succeeded (auditActionOwnerMove is
	// also on the timeline) but the automatic start after it did not — the
	// server is sitting hibernated on the NEW machine, not the old one, so
	// this must not repeat auditActionOwnerMoveFailed's "stayed where it
	// was" (true of the wrong machine) or imply anything about the address
	// (nothing moved after the flip landed cleanly).
	auditActionOwnerMoveStartFailed: "moved to another machine with room, but did not start automatically afterward. Start it from the panel",
	// The four ChangeServerRegion outcomes (ADR-0079, task 8): same reasoning
	// as the MoveServerToNodeWithRoom block above — auditActionRegionChangeFailed's
	// "stayed in its region" is true only pre-flip, so the post-flip failure
	// gets its own sentence that does not promise that.
	auditActionRegionChange:           "moved to another region, at your request",
	auditActionRegionChangeRefused:    "a region change was not started",
	auditActionRegionChangeFailed:     "a region change did not complete. The server stayed in its region and nothing was lost",
	auditActionRegionChangeIncomplete: "moved to another region, but the move did not finish. The server's address may still point at the old machine; contact support if players cannot connect",
	// The unreadable outcome of any of the moves above (moveFlipLanded's
	// flipUnknown): it did not complete, and nothing else is known — so the
	// sentence says exactly that and claims neither side.
	auditActionMoveUnknown: "a move to another machine did not complete, and whether the server changed machines could not be confirmed. Contact support if players cannot connect",
	// store.ActionNetworkDetachOnMove (task 14): the raw Detail cmd/
	// controlplane writes for this action names both the source and target
	// node (useful on the admin timeline when tracing a drain or a
	// migration), which is exactly the fleet-topology shape this map exists
	// to redact — see the const block comment above.
	store.ActionNetworkDetachOnMove: "detached from its network because this server moved to another node. Network membership does not move with it, and the network's proxy stays where it was",
	// RenameServer (ADR-0083, rename.go): refused and incomplete rows carry the
	// raw node error for the operator — node id, host paths. The success row
	// ("maple -> quince") names only the owner's own server names and
	// stays verbatim. A refused row is written only for a server with NO held
	// rename, when the node is at the old name and the database untouched —
	// the refusals a held server gets (another name, a concurrent retry, a
	// gate on the retry) are logged instead, because "kept its name" may be
	// false then (Task 16 fix M2). An incomplete row is written only while
	// both ids stay latched, which is what refuses starts until the rename is
	// finished or undone — and "automatically" is true because the latch
	// survives a restart (server_rename_intents) and SettleHeldRenames settles
	// every held pair on its own (Task 16b). It promises no time: a pair whose
	// node cannot be reached stays held until it can. A rolled-back row is the
	// settler's: the commit never landed and the node is back at the old name.
	auditActionRenameRefused:    "a rename was not carried out. The server kept its name and nothing was changed",
	auditActionRenameIncomplete: "a rename did not finish. The server can't start until it is finished or undone, which happens automatically; contact support if it stays that way",
	auditActionRenameRolledBack: "a rename that did not finish was undone automatically. The server kept its name and can start again",
}

// ownerAuditDetail returns what the server's OWNER may see for this action.
func ownerAuditDetail(action, detail string) string {
	if safe, ok := ownerAuditDetails[action]; ok {
		return safe
	}
	return detail
}

// newAuditID returns a 32-hex-char cryptographically-random ID.
func newAuditID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// recordAudit persists an audit log entry in a best-effort, fire-and-forget
// manner. It never returns or propagates an error: if the store is nil or the
// insert fails the call is a no-op (logged on failure). The actor is resolved
// from ctx via callerAccount/callerUser. This is only correct in owner-context
// handlers, where the caller's own account IS the server's account by
// construction — for admin-context operations on someone else's server, use
// recordAuditFor instead.
func (s *Service) recordAudit(ctx context.Context, serverID, action, detail string) {
	s.recordAuditFor(ctx, serverID, callerAccount(ctx), action, detail)
}

// recordAuditDetached records an audit row for an operation that has ALREADY
// happened, so the caller's cancellation must not take the row with it: the
// file was deleted / the world was reset regardless of whether the browser
// waited for the answer. It builds the context fresh at the point of use and
// gives it its own bound — see the long comment in backups.go for why both
// halves matter.
//
// Use this whenever the operation being recorded can outlive the request: a
// handler whose work is a bare DB update can keep plain recordAudit, since a
// dead ctx there means the work did not happen either. The helper exists
// because the inline form is invisible in review — a call that reads
// `recordAudit(ctx, ...)` under an irreversible RemoveAll looks exactly right
// and silently drops the row.
func (s *Service) recordAuditDetached(ctx context.Context, serverID, action, detail string) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
	defer cancel()
	s.recordAudit(auditCtx, serverID, action, detail)
}

// reservedSystemUserID marks an audit row the platform wrote on its own, with
// no acting user — currently the plugin-verdict revalidator (internal/modcheck).
// Mirrors the admin timeline's existing "system" Source convention
// (admin_forensics.go), so this is not a new vocabulary.
//
// Review round 1, I4: a prior version of this doc claimed the Audit tab
// (web/components/server/AuditLog.tsx) renders an actor-less row specially,
// as "system" — checked, and that is false: the component always renders
// `accountId.slice(0,8)` and appends `:userId.slice(0,8)` only when UserID is
// non-empty. A blank UserID does not read as "system" in the UI; it reads as
// a row with no visible actor at all, indistinguishable from a real person's
// action whose UserID happened not to be captured. Stamping this reserved
// value here is what actually makes a system row identifiable — in the raw
// API/DB, if not yet rendered specially in the panel.
const reservedSystemUserID = "system"

// RecordSystemAudit writes an audit row for something the platform did on its
// own — currently the plugin-verdict revalidator (internal/modcheck), running
// on a background loop rather than in response to a request. There is no
// caller account or user to derive the actor from (unlike recordAudit, which
// reads both from ctx metadata), so the account comes from the server row
// itself and UserID is stamped as reservedSystemUserID rather than left to
// callerUser(ctx) find nothing on a context with no request metadata (see
// that constant's doc, I4). A server that no longer exists (deleted between
// the sweep reading it and this call) is a silent no-op rather than a row
// attributed to nobody.
//
// Builds its own bounded, cancellation-detached context FIRST and uses it for
// BOTH the server lookup and the write (review round 1, I5 — a prior version
// called GetServer on the raw, unbounded loop context before building this
// bound), exactly like recordAuditDetached: ctx here is the sweep loop's
// process-lifetime context, which must not be blocked by — or lose the write
// to — a slow cache read or insert.
func (s *Service) RecordSystemAudit(ctx context.Context, serverID, action, detail string) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
	defer cancel()
	srv, ok := s.cache.GetServer(auditCtx, serverID)
	if !ok {
		return
	}
	s.recordAuditWithUser(auditCtx, serverID, srv.AccountID, reservedSystemUserID, action, detail)
}

// RecordSystemAuditForAccount is RecordSystemAudit's cheaper twin for a
// caller that already knows the account id from its own data — internal/
// modcheck's Change carries AccountID from the same server snapshot the
// compatibility check used (review round 2, Min-2), so a caller writing one
// audit row per changed plugin on a server (up to dozens, invalidated by one
// version bump) does not pay for one cache.GetServer per plugin just to
// resolve the SAME account every time. Same reserved actor id, same
// bounded/detached context contract as RecordSystemAudit; the only
// difference is where the account id comes from.
func (s *Service) RecordSystemAuditForAccount(ctx context.Context, serverID, accountID, action, detail string) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
	defer cancel()
	s.recordAuditWithUser(auditCtx, serverID, accountID, reservedSystemUserID, action, detail)
}

// recordAuditFor writes an audit row attributed to an EXPLICIT account (the
// server owner's) while keeping the acting user from the request context —
// for admin-context operations on someone else's server. The plain
// recordAudit derives the account from the caller, which is only correct in
// owner-context handlers.
func (s *Service) recordAuditFor(ctx context.Context, serverID, accountID, action, detail string) {
	s.recordAuditWithUser(ctx, serverID, accountID, callerUser(ctx), action, detail)
}

// recordAuditWithUser is the one place that actually builds and inserts an
// AuditEntry, taking the user id explicitly so callers with no request
// context (RecordSystemAudit) can supply reservedSystemUserID instead of
// whatever callerUser(ctx) would find (nothing, on a context with no request
// metadata) — see RecordSystemAudit's doc.
func (s *Service) recordAuditWithUser(ctx context.Context, serverID, accountID, userID, action, detail string) {
	if s.auditStore == nil {
		return
	}
	e := store.AuditEntry{
		ID:        newAuditID(),
		ServerID:  serverID,
		AccountID: accountID,
		UserID:    userID,
		Action:    action,
		Detail:    detail,
		ActorKind: auditActorKind(ctx),
	}
	if err := s.auditStore.InsertAudit(ctx, e); err != nil {
		log.Printf("audit %s/%s: %v", serverID, action, err)
	}
}

// auditActorKind: "assistant" when the AI assistant made this call for the
// chatting person (x-actor-kind, ADR-0099), "user" otherwise.
func auditActorKind(ctx context.Context) string {
	if actorKind(ctx) == actorKindAssistant {
		return actorKindAssistant
	}
	return "user"
}

// ListServerAudit returns the audit log for a server owned by the caller.
// The limit is clamped to [1, 500]; a zero or negative value defaults to 100.
// When auditStore is nil (not wired) an empty list is returned rather than an
// error so callers degrade gracefully.
func (s *Service) ListServerAudit(ctx context.Context, r *pb.ListServerAuditRequest) (*pb.ServerAuditList, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	limit := int(r.Limit)
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	if s.auditStore == nil {
		return &pb.ServerAuditList{}, nil
	}
	// Only this server's life, and only its account's rows: its id is its
	// name, the rows of a server deleted earlier under the name — another
	// owner's, perhaps — outlive it, and a server moved to this account keeps
	// the rows of the one it came from.
	entries, err := s.auditStore.ListAuditSince(ctx, r.Id, srv.AccountID, srv.CreatedAt, limit)
	if err != nil {
		log.Printf("ListServerAudit %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := make([]*pb.AuditEntry, len(entries))
	for i, e := range entries {
		out[i] = &pb.AuditEntry{
			AccountId: e.AccountID,
			UserId:    e.UserID,
			ActorKind: e.ActorKind,
			Action:    e.Action,
			// Owner projection: node ids and neighbour-node capacity numbers
			// are replaced here, at the boundary, not at the record site — the
			// stored row stays complete for the admin timeline. See
			// ownerAuditDetail.
			Detail:    ownerAuditDetail(e.Action, e.Detail),
			CreatedAt: e.CreatedAt.UTC().Format(time.RFC3339),
		}
	}
	return &pb.ServerAuditList{Entries: out}, nil
}
