package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/mail"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
)

// inviteTTL is the maximum age of an invite before it is considered expired.
const inviteTTL = 7 * 24 * time.Hour

// maxMembersPerAccount is the hard cap on the number of members (including the
// owner) per account. Kept as a package constant to avoid NewService churn.
const maxMembersPerAccount = 5

// ListMembers returns the current members of an account. Owner-only.
func (s *Service) ListMembers(ctx context.Context, r *pb.ListMembersRequest) (*pb.ListMembersResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	ms, err := s.members.ListMembers(ctx, r.AccountId)
	if err != nil {
		log.Printf("ListMembers: %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// One query for the whole account rather than one per member.
	scopes, err := s.members.ServerScopesByAccount(ctx, r.AccountId)
	if err != nil {
		log.Printf("ListMembers: scopes %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	resp := &pb.ListMembersResponse{}
	for _, m := range ms {
		holder, err := s.isAccountHolder(ctx, r.AccountId, m.UserID)
		if err != nil {
			log.Printf("ListMembers: holder lookup %q/%q: %v", r.AccountId, m.UserID, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		resp.Members = append(resp.Members, &pb.MemberInfo{
			UserId:        m.UserID,
			Email:         m.Email,
			Role:          m.Role,
			ServerIds:     scopes[m.UserID], // empty for owner/member by construction
			AccountHolder: holder,
		})
	}
	return resp, nil
}

// RemoveMember removes a user from an account. Owner-only. Blocks removal of
// the account holder (ADR-0085) and of the last owner (FailedPrecondition).
func (s *Service) RemoveMember(ctx context.Context, r *pb.RemoveMemberRequest) (*pb.RemoveMemberResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if err := s.refuseAccountHolder(ctx, "RemoveMember", r.AccountId, r.UserId, "cannot remove the account holder"); err != nil {
		return nil, err
	}
	// Look up the target's current role to apply the last-owner guard.
	targetRole, err := s.members.Membership(ctx, r.AccountId, r.UserId)
	if err != nil {
		log.Printf("RemoveMember: membership lookup %q/%q: %v", r.AccountId, r.UserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if targetRole == "owner" {
		n, err := s.members.CountOwners(ctx, r.AccountId)
		if err != nil {
			log.Printf("RemoveMember: count owners %q: %v", r.AccountId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if n <= 1 {
			return nil, status.Error(codes.FailedPrecondition, "cannot remove the last owner")
		}
	}
	removed, err := s.members.RemoveMember(ctx, r.AccountId, r.UserId)
	if err != nil {
		log.Printf("RemoveMember: %q/%q: %v", r.AccountId, r.UserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// Recorded before the scope clear: the removal has landed even if the
	// clear below fails the RPC. Only when a row was actually deleted — a
	// non-member, or a concurrent removal that got there first, deletes
	// nothing and gets no row.
	if removed != "" {
		s.recordAccountAudit(ctx, r.AccountId, accountAuditMemberRemove, r.UserId, removed)
	}
	// The membership row is gone; its scope rows must go with it. FK ON DELETE
	// CASCADE covers a deleted USER or SERVER, not a removed MEMBERSHIP.
	//
	// A failure here fails the RPC (it used to be logged and swallowed): the
	// membership is already deleted, so orphaned scope rows are invisible to
	// the owner in the panel yet would be restored wholesale the moment the
	// same user is re-invited as "limited" — the exact revoked-access-comes-
	// back class SetMemberRole's clear was written to prevent. Reporting
	// Internal after a partial write is honest; silently diverging is not.
	if err := s.members.ClearServerMembers(ctx, r.AccountId, r.UserId); err != nil {
		log.Printf("RemoveMember: clear scope %q/%q: %v", r.AccountId, r.UserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.RemoveMemberResponse{}, nil
}

// SetMemberRole changes a member's role within an account. Owner-only.
// Valid roles are "owner", "member" and "limited" (per-server scope, ADR-0077).
// Blocks demoting the account holder (ADR-0085) and the last owner.
func (s *Service) SetMemberRole(ctx context.Context, r *pb.SetMemberRoleRequest) (*pb.SetMemberRoleResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if r.Role != "owner" && r.Role != "member" && r.Role != "limited" {
		return nil, status.Error(codes.InvalidArgument, `role must be "owner", "member" or "limited"`)
	}
	// Last-owner guard: demoting the only owner (to ANY role below owner) is
	// forbidden. Used to check only r.Role == "member"; "limited" is just as
	// much a demotion.
	if r.Role != "owner" {
		if err := s.refuseAccountHolder(ctx, "SetMemberRole", r.AccountId, r.UserId, "cannot demote the account holder"); err != nil {
			return nil, err
		}
		cur, err := s.members.Membership(ctx, r.AccountId, r.UserId)
		if err != nil {
			log.Printf("SetMemberRole: membership lookup %q/%q: %v", r.AccountId, r.UserId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if cur == "owner" {
			n, err := s.members.CountOwners(ctx, r.AccountId)
			if err != nil {
				log.Printf("SetMemberRole: count owners %q: %v", r.AccountId, err)
				return nil, status.Error(codes.Internal, "internal error")
			}
			if n <= 1 {
				return nil, status.Error(codes.FailedPrecondition, "cannot demote the last owner")
			}
		}
	}
	old, err := s.members.SetMemberRole(ctx, r.AccountId, r.UserId, r.Role)
	if err != nil {
		log.Printf("SetMemberRole: %q/%q -> %q: %v", r.AccountId, r.UserId, r.Role, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// old is "" when the UPDATE touched nothing (not a member, or removed
	// concurrently), and equal to r.Role for a no-op — neither gets a row.
	if old != "" && old != r.Role {
		s.recordAccountAudit(ctx, r.AccountId, accountAuditMemberRole, r.UserId, old+" -> "+r.Role)
	}
	if r.Role != "limited" {
		// Role no longer carries a per-server scope; leaving the rows would
		// silently restore an old access set on a later demotion to limited.
		// Failing the RPC rather than logging and continuing: the role write
		// already landed, so a swallowed error here is precisely the state
		// this clear exists to prevent, with nothing on screen to say so.
		if err := s.members.ClearServerMembers(ctx, r.AccountId, r.UserId); err != nil {
			log.Printf("SetMemberRole: clear scope %q/%q: %v", r.AccountId, r.UserId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
	}
	return &pb.SetMemberRoleResponse{}, nil
}

// isAccountHolder reports whether accountID is userID's home account
// (users.account_id) — the account the user signed up with and the one login
// always lands in. An unknown user is not a holder.
func (s *Service) isAccountHolder(ctx context.Context, accountID, userID string) (bool, error) {
	u, err := s.members.GetUserByID(ctx, userID)
	if err != nil {
		return false, err
	}
	return u.ID != "" && u.AccountID == accountID, nil
}

// refuseAccountHolder returns FailedPrecondition(msg) when userID holds
// accountID (ADR-0025 made all owners peers; ADR-0085 carves the holder out:
// removed or demoted in their home account, the holder is locked out of it —
// login lands there and every call answers "account not found"). A lookup
// failure fails closed with Internal, before any write.
func (s *Service) refuseAccountHolder(ctx context.Context, rpc, accountID, userID, msg string) error {
	holder, err := s.isAccountHolder(ctx, accountID, userID)
	if err != nil {
		log.Printf("%s: holder lookup %q/%q: %v", rpc, accountID, userID, err)
		return status.Error(codes.Internal, "internal error")
	}
	if holder {
		return status.Error(codes.FailedPrecondition, msg)
	}
	return nil
}

// SetMemberServers replaces the FULL set of servers a member may reach.
// Owner-only. Meaningful for role "limited" only; on any other role the set is
// empty by definition, so the call is refused rather than silently stored —
// a stored-but-ignored ACL is the kind of thing an owner would read as enforced.
func (s *Service) SetMemberServers(ctx context.Context, r *pb.SetMemberServersRequest) (*pb.SetMemberServersResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	role, err := s.members.Membership(ctx, r.AccountId, r.UserId)
	if err != nil {
		log.Printf("SetMemberServers: membership %q/%q: %v", r.AccountId, r.UserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if role == "" {
		return nil, status.Error(codes.NotFound, "member not found")
	}
	if role != "limited" {
		return nil, status.Error(codes.FailedPrecondition, `only a member with role "limited" has a per-server scope`)
	}
	// Cross-table invariant (ADR-0077): every id must be a server of THIS
	// account. Checked BEFORE any write, so a rejected call writes nothing.
	ids, err := s.validateServerScope(ctx, r.AccountId, r.ServerIds)
	if err != nil {
		return nil, err
	}
	if err := s.members.ReplaceServerMembers(ctx, r.AccountId, r.UserId, ids); err != nil {
		log.Printf("SetMemberServers: replace %q/%q: %v", r.AccountId, r.UserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	scope := strings.Join(ids, ",")
	if scope == "" {
		scope = "none"
	}
	s.recordAccountAudit(ctx, r.AccountId, accountAuditMemberServers, r.UserId, scope)
	return &pb.SetMemberServersResponse{}, nil
}

// validateServerScope checks that every id in serverIDs is a server of
// accountID, deduplicating along the way, and returns the deduplicated set.
// It is called BEFORE any write in both callers (CreateInvite and
// SetMemberServers) so a rejected call writes nothing. A foreign or unknown
// id is masked exactly like ownServer's "not found" wording, so a caller
// probing for other accounts' server ids learns nothing.
func (s *Service) validateServerScope(ctx context.Context, accountID string, serverIDs []string) ([]string, error) {
	seen := make(map[string]bool, len(serverIDs))
	ids := make([]string, 0, len(serverIDs))
	for _, id := range serverIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		srv, ok := s.cache.GetServer(ctx, id)
		if !ok || srv.AccountID != accountID {
			return nil, status.Errorf(codes.NotFound, "server %q not found", id)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// ListInvites returns the pending invites for an account. Owner-only.
func (s *Service) ListInvites(ctx context.Context, r *pb.ListInvitesRequest) (*pb.ListInvitesResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	invs, err := s.members.ListInvites(ctx, r.AccountId)
	if err != nil {
		log.Printf("ListInvites: %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	resp := &pb.ListInvitesResponse{}
	for _, inv := range invs {
		resp.Invites = append(resp.Invites, &pb.InviteInfo{
			Token:     inv.Token,
			Email:     inv.Email,
			Role:      inv.Role,
			ServerIds: inv.ScopedServerIDs,
		})
	}
	return resp, nil
}

// RevokeInvite cancels a pending invite. Owner-only. An owner may only revoke
// invites that belong to their own account (cross-account revoke → NotFound).
func (s *Service) RevokeInvite(ctx context.Context, r *pb.RevokeInviteRequest) (*pb.RevokeInviteResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	inv, err := s.members.GetInvite(ctx, r.Token)
	if err != nil {
		log.Printf("RevokeInvite: get invite: %v", err) // token redacted (bearer credential, L-15)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if inv == nil || inv.AccountID != r.AccountId {
		return nil, status.Error(codes.NotFound, "invite not found")
	}
	if err := s.members.RevokeInvite(ctx, r.Token); err != nil {
		log.Printf("RevokeInvite: %v", err) // token redacted (L-15)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.RevokeInviteResponse{}, nil
}

// CreateInvite creates a pending invite for the given email. Owner-only.
// Role defaults to "member" when omitted or invalid; "limited" is accepted.
// server_ids is a snapshot of the scope for a "limited" invite (validated
// against this account before the invite is written) and is a contradiction
// on any other role. Sends an invite email when a mailer is configured
// (nil-safe — no-op in dev/tests).
func (s *Service) CreateInvite(ctx context.Context, r *pb.CreateInviteRequest) (*pb.CreateInviteResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if _, err := mail.ParseAddress(r.Email); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid email address")
	}
	role := r.Role
	if role != "owner" && role != "member" && role != "limited" {
		role = "member"
	}
	// A scope only means anything for "limited". Accepting one on a
	// whole-account invite would leave the owner believing the helper is
	// scoped when they are not — refuse instead of dropping it silently.
	if len(r.ServerIds) > 0 && role != "limited" {
		return nil, status.Error(codes.InvalidArgument, `server_ids requires role "limited"`)
	}
	// Cross-table invariant (ADR-0077): every id must be a server of THIS
	// account. Checked BEFORE any write, so a rejected call writes nothing.
	scope, err := s.validateServerScope(ctx, r.AccountId, r.ServerIds)
	if err != nil {
		return nil, err
	}
	n, err := s.members.CountMembers(ctx, r.AccountId)
	if err != nil {
		log.Printf("CreateInvite: count members %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if n >= maxMembersPerAccount {
		return nil, status.Error(codes.FailedPrecondition, "member limit reached")
	}
	token := randToken()
	if err := s.members.CreateInvite(ctx, token, r.AccountId, strings.ToLower(r.Email), role, callerUser(ctx), scope); err != nil {
		log.Printf("CreateInvite: store %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.sendInvite(r.Email, token, r.AccountId)
	return &pb.CreateInviteResponse{Token: token}, nil
}

// sendInvite emails an invite link when a mailer is configured.
// No-op (with no error) when email is disabled (mailer == nil).
func (s *Service) sendInvite(toEmail, token, accountID string) {
	if s.mailer == nil {
		return
	}
	link := s.publicBaseURL + "/invite?token=" + token
	subject, text, html := email.InviteEmailContent(link, accountID)
	if err := s.mailer.Send(toEmail, subject, text, html); err != nil {
		log.Printf("CreateInvite: send invite email to %q: %v", toEmail, err)
	}
}

// randToken returns a 24-byte cryptographically-random hex token for invite links.
func randToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// AcceptInvite lets a verified user claim a pending invite addressed to their
// email. Security invariants (all must hold):
//   - x-user-id must be present (real user session, not legacy panel)
//   - the user's email must be verified
//   - the invite token must exist and be unaccepted
//   - the invite must not be expired (> 7 days old)
//   - the acting user's email must match the invite email (case-insensitive)
//   - the invite must not target the user's own home account: AddMember is an
//     upsert, so accepting would demote the account holder (ADR-0085)
func (s *Service) AcceptInvite(ctx context.Context, r *pb.AcceptInviteRequest) (*pb.AcceptInviteResponse, error) {
	userID := callerUser(ctx)
	if userID == "" {
		// No x-user-id: could be legacy panel. Either way, we require a real user.
		if _, err := requireCaller(ctx); err != nil {
			return nil, err
		}
		return nil, status.Error(codes.FailedPrecondition, "must be signed in as a user to accept an invite")
	}
	u, err := s.members.GetUserByID(ctx, userID)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	if u.ID == "" {
		return nil, status.Error(codes.FailedPrecondition, "no such user")
	}
	if !u.EmailVerified {
		return nil, status.Error(codes.FailedPrecondition, "verify your email before accepting an invite")
	}
	inv, err := s.members.GetInvite(ctx, r.Token)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	if inv == nil {
		return nil, status.Error(codes.NotFound, "invite not found")
	}
	if inv.AcceptedAt != nil {
		return nil, status.Error(codes.FailedPrecondition, "invite already used")
	}
	if time.Since(inv.CreatedAt) > inviteTTL {
		return nil, status.Error(codes.FailedPrecondition, "invite expired")
	}
	if !strings.EqualFold(u.Email, inv.Email) {
		return nil, status.Error(codes.PermissionDenied, "invite is for a different email")
	}
	if u.AccountID == inv.AccountID {
		return nil, status.Error(codes.FailedPrecondition, "this is your own account")
	}
	if n, err := s.members.CountMembers(ctx, inv.AccountID); err == nil && n >= maxMembersPerAccount {
		return nil, status.Error(codes.FailedPrecondition, "member limit reached")
	}
	// For the audit row only: accepting while already a member is an upsert,
	// and "already had access" is exactly what tells a real removal apart from
	// a needless re-invite. A failed read just loses that note.
	prevRole, err := s.members.Membership(ctx, inv.AccountID, userID)
	if err != nil {
		log.Printf("AcceptInvite: prior membership %q/%q: %v", inv.AccountID, userID, err)
		prevRole = ""
	}
	if err := s.members.AddMember(ctx, inv.AccountID, userID, inv.Role); err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	// Recorded as soon as the membership write lands, before the fallible
	// scope write below: that one can fail the RPC after the role change has
	// happened, and a retry would then read "already a member" — the very
	// shape this row exists to tell apart from a real removal.
	joined := inv.Role
	if prevRole != "" {
		joined += " (already a member as " + prevRole + ")"
	}
	s.recordAccountAudit(ctx, inv.AccountID, accountAuditMemberJoin, userID, joined)
	// The invite carried a snapshot of the scope; materialize it now. A server
	// deleted between invite and accept simply isn't in the account any more —
	// skip it rather than refusing the whole accept.
	ids := make([]string, 0, len(inv.ScopedServerIDs))
	if inv.Role == "limited" {
		for _, id := range inv.ScopedServerIDs {
			if srv, ok := s.cache.GetServer(ctx, id); ok && srv.AccountID == inv.AccountID {
				ids = append(ids, id)
			}
		}
	}
	// The write is UNCONDITIONAL, for every role — ids is simply empty for
	// "owner"/"member", so it degenerates to a clear. AddMember above is an
	// upsert, which makes accepting an invite a second way an EXISTING
	// member's role changes; before this, a "limited" member who accepted a
	// "member" invite kept their server_members rows, and a later "Limit to
	// servers" handed them back an access set the owner had already revoked
	// (the panel, meanwhile, optimistically drew an empty one). SetMemberRole
	// clears the rows for exactly this reason; the invite path must not be the
	// door around that guard.
	//
	// Fail closed: this runs AFTER AddMember, so a failure leaves a "limited"
	// member with no scope — access to nothing — never with more than the
	// invite granted. MarkInviteAccepted has not run yet, so the invite is
	// still claimable and retrying is the recovery.
	if err := s.members.ReplaceServerMembers(ctx, inv.AccountID, userID, ids); err != nil {
		log.Printf("AcceptInvite: scope %q/%q: %v", inv.AccountID, userID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if err := s.members.MarkInviteAccepted(ctx, r.Token); err != nil {
		log.Printf("AcceptInvite: mark accepted: %v", err) // token redacted (L-15)
	}
	return &pb.AcceptInviteResponse{AccountId: inv.AccountID, Role: inv.Role}, nil
}

// ListMyAccounts returns all accounts the caller is a member of. This RPC does
// not call requireMemberOf and has never read x-actor-kind; it decides on
// x-user-id alone. There is no "legacy panel" anymore (Task 3 made the panel
// always send x-user-id) and a ttk_ key can't reach this RPC at all (keyDenied,
// scopes.go) — so the no-x-user-id branch below is now reachable only by a
// caller on the shared service-key path that omits x-user-id: the Discord bot
// (which never calls this RPC) or a service-key holder that asserts an account
// without a user, which falls back to returning that single x-account-id as an
// owner account.
func (s *Service) ListMyAccounts(ctx context.Context, _ *pb.ListMyAccountsRequest) (*pb.ListMyAccountsResponse, error) {
	userID := callerUser(ctx)
	if userID == "" {
		// No per-user identity asserted — return the caller's own account as owner.
		caller, err := requireCaller(ctx)
		if err != nil {
			return nil, err
		}
		return &pb.ListMyAccountsResponse{
			Accounts: []*pb.AccountMembershipInfo{
				{AccountId: caller, Role: "owner", Frozen: s.accountFrozenFlag(ctx, caller)},
			},
		}, nil
	}
	accts, err := s.members.AccountsForUser(ctx, userID)
	if err != nil {
		log.Printf("ListMyAccounts: user %q: %v", userID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	resp := &pb.ListMyAccountsResponse{}
	for _, a := range accts {
		resp.Accounts = append(resp.Accounts, &pb.AccountMembershipInfo{
			AccountId: a.AccountID,
			Name:      a.Name,
			Role:      a.Role,
			// One AccountFrozen call per listed account is fine at this scale
			// (a handful of accounts per user); batch (single query keyed by
			// account_id list) if account lists grow large enough to matter.
			Frozen: s.accountFrozenFlag(ctx, a.AccountID),
		})
	}
	return resp, nil
}

// accountFrozenFlag reports whether accountID is frozen, for display to its
// own owner (admin-ops, slice 3, Task 6). Fail-open, same convention as
// frozenPrecheck/adminFrozenPrecheck: a nil adminOps (feature not wired) or a
// store read error (transient DB blip) must never falsely claim suspension,
// so both cases resolve to false. A read error is logged for operator
// visibility but never surfaced to the caller.
func (s *Service) accountFrozenFlag(ctx context.Context, accountID string) bool {
	if s.adminOps == nil {
		return false
	}
	frozen, _, err := s.adminOps.AccountFrozen(ctx, accountID)
	if err != nil {
		log.Printf("ListMyAccounts: AccountFrozen %q: %v", accountID, err)
		return false
	}
	return frozen
}
