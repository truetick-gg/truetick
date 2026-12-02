package api

import (
	"context"
	"errors"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

const maxContribNoteLen = 500

func toPBContribution(c store.Contribution, withAccount bool) *pb.Contribution {
	out := &pb.Contribution{
		Id: c.ID, Kind: c.Kind, Url: c.URL, Note: c.Note, Status: c.Status,
		RewardMicros: c.RewardMicros, RejectReason: c.RejectReason,
	}
	if !c.CreatedAt.IsZero() {
		out.CreatedAtUnix = c.CreatedAt.Unix()
	}
	if !c.ReviewedAt.IsZero() {
		out.ReviewedAtUnix = c.ReviewedAt.Unix()
	}
	if withAccount {
		out.AccountId = c.AccountID
	}
	return out
}

// SubmitContribution queues one contribution for human review. Everything that
// can refuse the submission refuses it HERE, before the row exists: once a
// submission is accepted it is a promise to pay, so the monthly caps guard the
// door rather than the payout.
func (s *Service) SubmitContribution(ctx context.Context, r *pb.SubmitContributionRequest) (*pb.Contribution, error) {
	if UnpaidCreditEnded {
		return nil, errEarnEnded
	}
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	if s.contributions == nil {
		return nil, status.Error(codes.Unavailable, "contributions not configured")
	}
	// A rate of -1 means the kind is switched off in config, and it lands here
	// as "unknown" — the same refusal an unlisted kind gets. Reviews were never
	// in the catalog at all.
	reward := s.contribRates.RewardFor(r.Kind)
	if reward <= 0 {
		return nil, status.Error(codes.InvalidArgument, "unknown contribution kind")
	}
	// FTC: hosting credit is "anything of value", so the disclosure has to be in
	// the content itself. Confirming it is a condition of submission, and its
	// absence is a reject at review time — never a "we'll pay and ask later".
	if !r.DisclosureConfirmed {
		return nil, status.Error(codes.InvalidArgument, "disclosure must be confirmed")
	}
	norm, err := normalizeContribURL(r.Url)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "url must be a public http(s) link")
	}
	note := strings.TrimSpace(r.Note)
	if rs := []rune(note); len(rs) > maxContribNoteLen {
		note = string(rs[:maxContribNoteLen])
	}

	// Email-verification gate (spec §5 and §6). UNCONDITIONAL, unlike
	// StartServer's and AddServerPort's, which hang on emailVerifyRequired:
	// that flag decides whether a PAYING customer may run a server (ADR-0020
	// layer 2) and is false in every checked-in config, so reusing it here
	// would ship a money-OUT gate that is switched off exactly where the money
	// is. Sits with the other storage-backed gates, and — like all of them —
	// before CreateContribution: an accepted row is a promise to pay, so every
	// refusal has to happen while the row still does not exist.
	verified, err := s.auth.EmailVerified(ctx, r.AccountId)
	if err != nil {
		log.Printf("SubmitContribution: email-verified %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "submission failed")
	}
	if !verified {
		return nil, status.Error(codes.FailedPrecondition, "verify your email before submitting a contribution")
	}

	month, err := s.contributions.CountContributionsThisMonth(ctx, r.AccountId)
	if err != nil {
		log.Printf("SubmitContribution: count month %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "submission failed")
	}
	if s.contribRates.MonthlyLimit > 0 && month >= int64(s.contribRates.MonthlyLimit) {
		return nil, status.Error(codes.ResourceExhausted, "monthly submission limit reached")
	}
	accUsed, progUsed, err := s.contributions.ContributionMonthTotals(ctx, r.AccountId)
	if err != nil {
		log.Printf("SubmitContribution: totals %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "submission failed")
	}
	// Both messages name what actually happened. "Paused" would be a lie in the
	// headroom band: with $290 of a $300 program cap committed, a $10 post is
	// still accepted while a $30 video is not, and telling the $30 submitter the
	// program stopped would make them abandon work we would have paid for.
	if accUsed+reward > s.contribRates.AccountCap {
		return nil, status.Error(codes.ResourceExhausted, "not enough of your monthly cap left for this reward")
	}
	if progUsed+reward > s.contribRates.ProgramCap {
		return nil, status.Error(codes.ResourceExhausted, "not enough program budget left this month for this reward")
	}

	c, err := s.contributions.CreateContribution(ctx, store.Contribution{
		AccountID: r.AccountId, Kind: r.Kind, URL: strings.TrimSpace(r.Url), URLNorm: norm,
		Note: note, RewardMicros: reward,
	})
	if err != nil {
		if errors.Is(err, store.ErrDuplicateContribURL) {
			return nil, status.Error(codes.AlreadyExists, "this link was already submitted")
		}
		log.Printf("SubmitContribution: create %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "submission failed")
	}
	return toPBContribution(c, false), nil
}

// ListContributions returns the caller's own submissions. Account-scoped: a row
// belonging to another account is never visible here.
func (s *Service) ListContributions(ctx context.Context, r *pb.ListContributionsRequest) (*pb.ListContributionsResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	if s.contributions == nil {
		return nil, status.Error(codes.Unavailable, "contributions not configured")
	}
	rows, err := s.contributions.ListContributionsByAccount(ctx, r.AccountId, 50)
	if err != nil {
		log.Printf("ListContributions: %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "lookup failed")
	}
	out := &pb.ListContributionsResponse{}
	for _, c := range rows {
		out.Contributions = append(out.Contributions, toPBContribution(c, false))
	}
	return out, nil
}

// GetEarnStatus feeds the panel the numbers it needs to tell the truth about
// what is still available: rates, the account's remaining cap, whether the
// program is paused this month, and how many submissions are left this month.
func (s *Service) GetEarnStatus(ctx context.Context, r *pb.GetEarnStatusRequest) (*pb.GetEarnStatusResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	if s.contributions == nil {
		return nil, status.Error(codes.Unavailable, "contributions not configured")
	}
	accUsed, progUsed, err := s.contributions.ContributionMonthTotals(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetEarnStatus: totals %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "lookup failed")
	}
	month, err := s.contributions.CountContributionsThisMonth(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetEarnStatus: count month %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "lookup failed")
	}
	// -1 means "no monthly limit" and is passed through as the same sentinel the
	// config uses. Clamping it to 0 here would make this RPC tell the user they
	// may submit nothing while SubmitContribution happily accepts them — the two
	// must never disagree about one config value.
	left := int64(-1)
	if s.contribRates.MonthlyLimit > 0 {
		left = int64(s.contribRates.MonthlyLimit) - month
		if left < 0 {
			left = 0
		}
	}
	// Paused means "no kind can be accepted program-wide" — not "the cap is
	// exactly full". The account side is deliberately NOT folded in here: this
	// field is named program_paused, and the panel derives account exhaustion
	// from the caps and rates it already receives.
	cheapest := s.contribRates.cheapestEnabledRate()
	paused := cheapest == 0 ||
		s.contribRates.ProgramCap < 0 ||
		progUsed+cheapest > s.contribRates.ProgramCap
	return &pb.GetEarnStatusResponse{
		PostMicros:             s.contribRates.Post,
		VideoMicros:            s.contribRates.Video,
		ModpackMicros:          s.contribRates.Modpack,
		AccountCapMicros:       s.contribRates.AccountCap,
		AccountUsedMicros:      accUsed,
		ProgramPaused:          paused,
		MonthlySubmissionsLeft: int32(left),
	}, nil
}
