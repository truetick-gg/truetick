package api

import (
	"context"
	"log"
	"strconv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// contribHistoryPerAccount bounds the per-account history the review queue
// carries — the most recent N rows, most-recent-first
// (ListContributionsByAccount orders by created_at DESC).
//
// NOT a bound the account's monthly cap enforces for us: a rejected row costs
// nothing against that cap (ContributionMonthTotals only sums pending/approved),
// and the monthly submission limit (6/month by default) is what bounds rows
// per month — but it is config, -1 lifts it, and history spans every month the
// account has existed. 25 can legitimately truncate that account's history;
// the panel says "most recent 25" rather than implying it's everything
// (web/app/dashboard/admin/contributions/page.tsx).
const contribHistoryPerAccount = 25

// The earn queue is the one platform surface with its own two gates instead
// of the rank ladder (ADR-0082). Reading it is a superset of staff's job, so
// staff keeps it; DECIDING on a row moves money and stays with admin plus the
// one role hired to do exactly this and nothing else.
//
// These two names are the complete list of what "reviewer" reaches on the
// PLATFORM surface (the Admin* RPCs). They are not a list of everything the
// human can do here: a reviewer stays an ordinary customer, with the full
// owner surface on their own account, exactly like any other user (ADR-0082).
// An Admin* RPC added tomorrow inherits requireAdmin and is closed to reviewer
// with nobody having to remember it — same fail-closed-by-construction
// property ADR-0078 established for staff.
func (s *Service) requireContribRead(ctx context.Context) error {
	return s.hasPlatformRole(ctx, "admin", "staff", "reviewer")
}

func (s *Service) requireContribReview(ctx context.Context) error {
	return s.hasPlatformRole(ctx, "admin", "reviewer")
}

// refuseSelfReview keeps a reviewer from deciding on a submission from an
// account they belong to — their own, or any account where they hold a
// membership row in any role (owner / member / limited).
//
// Admins are exempt by design: the founder may decide on any row.
//
// A failed membership lookup is a REFUSAL. Membership returns ("", nil) for a
// non-member, so a non-nil error means the store could not answer — and
// "could not answer" must never resolve to "go ahead and credit".
func (s *Service) refuseSelfReview(ctx context.Context, accountID string) error {
	if platformRank(s.platformRole(ctx, callerUser(ctx))) >= platformRankAdmin {
		return nil
	}
	role, err := s.members.Membership(ctx, accountID, callerUser(ctx))
	if err != nil {
		log.Printf("refuseSelfReview: membership(%s): %v", accountID, err)
		return status.Error(codes.PermissionDenied, "cannot review this submission")
	}
	if role != "" {
		return status.Error(codes.PermissionDenied, "cannot review your own account's submission")
	}
	return nil
}

// AdminListContributions returns the review queue plus the program's monthly
// ceiling so the reviewer can see how much room is left before the door shuts,
// and each queued account's own submission history.
func (s *Service) AdminListContributions(ctx context.Context, r *pb.AdminListContributionsRequest) (*pb.AdminListContributionsResponse, error) {
	if err := s.requireContribRead(ctx); err != nil {
		return nil, err
	}
	if s.contributions == nil {
		return nil, status.Error(codes.Unavailable, "contributions not configured")
	}
	limit := r.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.contributions.ListPendingContributions(ctx, limit)
	if err != nil {
		log.Printf("AdminListContributions: %v", err)
		return nil, status.Error(codes.Internal, "lookup failed")
	}
	out := &pb.AdminListContributionsResponse{ProgramCapMicros: s.contribRates.ProgramCap}
	for _, c := range rows {
		out.Contributions = append(out.Contributions, toPBContribution(c, true))
	}
	// Program usage is account-agnostic, and it must be read even when the queue
	// is EMPTY: an empty queue with the month's $300 already approved would
	// otherwise render as "0 used" and invite an approval the cap forbids. A
	// failure here must NOT degrade into that same zero — both sibling RPCs
	// hard-fail on this call, and so does this one.
	_, prog, err := s.contributions.ContributionMonthTotals(ctx, "")
	if err != nil {
		log.Printf("AdminListContributions: totals: %v", err)
		return nil, status.Error(codes.Internal, "lookup failed")
	}
	out.ProgramUsedMicros = prog

	// Account history for every account in the queue (spec §10). The duplicate
	// index keys on url_norm, and url_norm keeps unrecognized query parameters —
	// ?v=abc&foo=1 is a different key for the same video — so the human reviewer
	// is the compensating control this design names, and a reviewer shown a bare
	// account id has nothing to compensate with.
	//
	// One query per DISTINCT account, not per row. A read failure hard-fails the
	// whole listing for the same reason the program total above does: an empty
	// history renders as "no earlier submissions", which is exactly the false
	// clearance the reviewer would act on.
	seen := map[string]bool{}
	for _, c := range rows {
		if c.AccountID == "" || seen[c.AccountID] {
			continue
		}
		seen[c.AccountID] = true
		hist, herr := s.contributions.ListContributionsByAccount(ctx, c.AccountID, contribHistoryPerAccount)
		if herr != nil {
			log.Printf("AdminListContributions: history %q: %v", c.AccountID, herr)
			return nil, status.Error(codes.Internal, "lookup failed")
		}
		for _, h := range hist {
			out.AccountHistory = append(out.AccountHistory, toPBContribution(h, true))
		}
	}
	return out, nil
}

// AdminReviewContribution approves (crediting the wallet) or rejects one
// submission.
//
// Audit identity = the AUTHENTICATED ACTING USER (x-user-id — the caller that
// passed requireContribReview, an admin or a reviewer). admin_email is accepted
// for panel back-compat but its VALUE is ignored — a forgeable field would let
// one admin attribute a money move to another. Same rule as AdminAdjustWallet
// (internal/api/admin.go).
//
// It resolves from the USER, never from x-account-id, and that is not a detail:
// a reviewer is by construction an ordinary customer who may hold memberships
// in other accounts, and the panel's account switcher re-mints the session with
// a different accountId and the same platform role (switchAccountAction,
// web/app/actions.ts). An account-keyed lookup answers with the OWNER of
// whatever account the caller is currently switched into
// (store.GetUserByAccount) — so reviewed_by, the only audit trail behind an
// irreversible credit, would name an innocent customer.
func (s *Service) AdminReviewContribution(ctx context.Context, r *pb.AdminReviewContributionRequest) (*pb.Contribution, error) {
	if err := s.requireContribReview(ctx); err != nil {
		return nil, err
	}
	if s.contributions == nil {
		return nil, status.Error(codes.Unavailable, "contributions not configured")
	}
	if r.Id == "" {
		return nil, status.Error(codes.InvalidArgument, "id required")
	}
	// Resolve the acting user to the human's email so this audit column holds
	// the same kind of value as the rest of the admin audit surface. The ACTING
	// USER id is the fallback when no email resolves — never the account id,
	// which would name the wrong entity even when it names nobody. GetUserByID
	// answers with a zero User for an unknown id, so an empty Email covers both
	// "not found" and "no email on file".
	reviewer := callerUser(ctx)
	if u, uerr := s.members.GetUserByID(ctx, reviewer); uerr == nil && u.Email != "" {
		reviewer = u.Email
	}
	cur, err := s.contributions.GetContribution(ctx, r.Id)
	if err != nil {
		log.Printf("AdminReviewContribution: get %q: %v", r.Id, err)
		return nil, status.Error(codes.NotFound, "contribution not found")
	}

	// Before anything can be written: a reviewer must not decide on a row from
	// an account they belong to. Placed after the load because the account is
	// the row's, and before both branches because a self-REJECT is as much a
	// conflict of interest as a self-approve.
	if err := s.refuseSelfReview(ctx, cur.AccountID); err != nil {
		return nil, err
	}

	if !r.Approve {
		// sanitizeAuditText is the package's existing helper for this input class
		// (internal/api/admin.go): it strips control characters and bounds the
		// length, which a hand-rolled CR/LF replacer does not. The value is stored
		// and then shown to the customer.
		reason := sanitizeAuditText(r.Reason)
		if reason == "" {
			return nil, status.Error(codes.InvalidArgument, "reason required to reject")
		}
		ok, err := s.contributions.RejectContribution(ctx, r.Id, reason, reviewer)
		if err != nil {
			log.Printf("AdminReviewContribution: reject %q: %v", r.Id, err)
			return nil, status.Error(codes.Internal, "review failed")
		}
		if !ok {
			return nil, status.Error(codes.FailedPrecondition, "contribution is not pending")
		}
		log.Printf("AdminReviewContribution: rejected %q by %q", r.Id, reviewer)
		cur.Status, cur.RejectReason, cur.RewardMicros = "rejected", reason, 0
		s.notifyContributionDecision(ctx, cur, false, 0, reason)
		return s.reloadContribution(ctx, r.Id, cur), nil
	}

	// The ONLY bound is what the submission-time caps RESERVED — the row's own
	// reward_micros. The live tariff is not consulted in either direction.
	//
	// Upward that is obvious: a rate raised after acceptance must not pay more
	// than the ceiling admitted, or the ceiling stops guarding the door.
	//
	// Downward it is the same promise. The author was shown "Quoted at $30",
	// did the work on those terms, and $30 was committed against both monthly
	// caps at accept time. An earlier revision clamped down to the live tariff,
	// which made one config drift forgivable and its sibling punitive: a kind
	// switched OFF (-1) still paid the full reserved amount, while a kind merely
	// cut to $5 shaved the accepted promise — the same operator action, opposite
	// treatment, with the customer paying for the difference.
	bound := cur.RewardMicros
	if bound <= 0 {
		return nil, status.Error(codes.FailedPrecondition, "contribution carries no reserved reward")
	}
	amount := r.RewardMicros
	if amount == 0 {
		amount = bound
	}
	if amount < 0 || amount > bound {
		return nil, status.Error(codes.InvalidArgument, "reward must be 0 (meaning the reserved amount) or between 1 and the reserved amount")
	}
	paid, err := s.contributions.ApproveContributionAndCredit(ctx, r.Id, amount, reviewer)
	if err != nil {
		log.Printf("AdminReviewContribution: approve %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "review failed")
	}
	if !paid {
		return nil, status.Error(codes.FailedPrecondition, "contribution is not pending")
	}
	log.Printf("AdminReviewContribution: approved %q for %d micros by %q", r.Id, amount, reviewer)
	cur.Status, cur.RewardMicros = "approved", amount
	s.notifyContributionDecision(ctx, cur, true, amount, "")
	return s.reloadContribution(ctx, r.Id, cur), nil
}

// reloadContribution re-reads the row after a write so the response describes
// what storage actually holds — including reviewed_at, which only the database
// knows. A read failure falls back to the local copy rather than failing a
// review that already succeeded.
func (s *Service) reloadContribution(ctx context.Context, id string, fallback store.Contribution) *pb.Contribution {
	if fresh, err := s.contributions.GetContribution(ctx, id); err == nil && fresh.ID != "" {
		return toPBContribution(fresh, true)
	}
	return toPBContribution(fallback, true)
}

// notifyContributionDecision queues the decision email. Best-effort and
// nil-safe by design: a review that already moved money must not fail because
// the outbox could not be written. The dedup key is the contribution id, so a
// repeated review of the same row cannot produce a second email.
func (s *Service) notifyContributionDecision(ctx context.Context, c store.Contribution, approved bool, amount int64, reason string) {
	if s.adminOps == nil {
		return
	}
	payload := map[string]string{"kind": c.Kind, "approved": strconv.FormatBool(approved)}
	if approved {
		payload["rewardMicros"] = strconv.FormatInt(amount, 10)
	} else {
		payload["reason"] = reason
	}
	if err := s.adminOps.InsertNotification(ctx, store.Notification{
		AccountID: c.AccountID,
		Kind:      "contribution_decision",
		Payload:   payload,
		DedupKey:  "contribution_decision:" + c.ID,
	}); err != nil {
		log.Printf("notify contribution_decision %s: %v", c.ID, err)
	}
}
