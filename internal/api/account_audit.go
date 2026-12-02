package api

import (
	"context"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Account-level audit actions (migration 0086). Membership changes belong to
// no server, so server_audit never saw them: a co-owner could remove another
// owner and nobody could tell afterwards who did it (cedarsmp, 2026-09-28 —
// a member re-invited nine times, removed at least once, no trace of by whom).
const (
	accountAuditMemberRemove  = "member.remove"
	accountAuditMemberRole    = "member.role"    // detail: "<old> -> <new>"
	accountAuditMemberJoin    = "member.join"    // detail: the role the invite granted
	accountAuditMemberServers = "member.servers" // detail: the new server set, comma-separated
)

// recordAccountAudit writes one row for a change that has ALREADY landed, so
// it detaches from the caller's cancellation (same reasoning as
// recordAuditDetached) and never fails the RPC: the membership write is done,
// and refusing now would only hide that it happened.
func (s *Service) recordAccountAudit(ctx context.Context, accountID, action, targetUserID, detail string) {
	timeout := s.auditWriteTimeout
	if timeout <= 0 { // a Service built without NewService
		timeout = 5 * time.Second
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	// "account": a caller acting for the whole account with no signed-in user
	// (x-actor-kind: account — the Discord bot; ttk_ keys can't reach these
	// RPCs). Stored as such rather than as a "user" with an empty id.
	kind := auditActorKind(ctx)
	if actorKind(ctx) == actorKindAccount {
		kind = actorKindAccount
	}
	e := store.AccountAuditEntry{
		ID:           newAuditID(),
		AccountID:    accountID,
		ActorUserID:  callerUser(ctx),
		ActorKind:    kind,
		Action:       action,
		TargetUserID: targetUserID,
		Detail:       detail,
	}
	if err := s.members.InsertAccountAudit(auditCtx, e); err != nil {
		log.Printf("account audit %s/%s: %v", accountID, action, err)
	}
}

// ListAccountAudit returns the account's membership changes, newest first.
// Owner-only, like ListMembers: it names every member's email. The limit is
// clamped to [1, 200]; zero or negative means 50.
func (s *Service) ListAccountAudit(ctx context.Context, r *pb.ListAccountAuditRequest) (*pb.ListAccountAuditResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	limit := int(r.Limit)
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := s.members.ListAccountAudit(ctx, r.AccountId, limit)
	if err != nil {
		log.Printf("ListAccountAudit %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	resp := &pb.ListAccountAuditResponse{Entries: make([]*pb.AccountAuditEntry, len(rows))}
	for i, e := range rows {
		resp.Entries[i] = &pb.AccountAuditEntry{
			ActorUserId:  e.ActorUserID,
			ActorEmail:   e.ActorEmail,
			ActorKind:    e.ActorKind,
			Action:       e.Action,
			TargetUserId: e.TargetUserID,
			TargetEmail:  e.TargetEmail,
			Detail:       e.Detail,
			CreatedAt:    e.CreatedAt.UTC().Format(time.RFC3339),
		}
	}
	return resp, nil
}
