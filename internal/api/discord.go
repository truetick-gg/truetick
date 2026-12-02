package api

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// linkCodeAlphabet excludes ambiguous characters (0/O, 1/I/L).
const linkCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

const linkCodeTTL = 10 * time.Minute

// genLinkCode returns an unambiguous 8-char code formatted as XXXX-XXXX, drawing
// randomness from r. It uses rejection sampling so every alphabet symbol is
// equally likely (a plain byte%len would bias the first 256%len symbols), and it
// surfaces RNG errors instead of silently emitting a predictable code.
func genLinkCode(r io.Reader) (string, error) {
	const n = 8 // alphabet chars, rendered as XXXX-XXXX (length 9)
	out := make([]byte, 0, 9)
	buf := make([]byte, 1)
	// Reject byte values at or above the largest multiple of the alphabet length
	// that fits in a byte (= 248 for a 31-char alphabet) so the modulo is unbiased.
	const limit = 256 - (256 % len(linkCodeAlphabet))
	for placed := 0; placed < n; {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", err
		}
		if int(buf[0]) >= limit {
			continue // reject to avoid modulo bias
		}
		if placed == 4 {
			out = append(out, '-')
		}
		out = append(out, linkCodeAlphabet[int(buf[0])%len(linkCodeAlphabet)])
		placed++
	}
	return string(out), nil
}

// CreateDiscordLinkCode mints a code that links a Discord user to the WHOLE
// account (redeemed by /link). Account-level, so a "member" floor is enough —
// this must not reach "limited" (ADR-0077's per-server role), but there is no
// reason to make it owner-only: the panel calls it for any active session
// (createDiscordLinkCodeAction, web/app/actions.ts) and does not restrict it
// to owners.
func (s *Service) CreateDiscordLinkCode(ctx context.Context, r *pb.CreateDiscordLinkCodeRequest) (*pb.CreateDiscordLinkCodeResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	code, err := genLinkCode(rand.Reader)
	if err != nil {
		log.Printf("CreateDiscordLinkCode: genLinkCode: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if err := s.discord.CreateDiscordLinkCode(ctx, code, r.AccountId, time.Now().Add(linkCodeTTL)); err != nil {
		log.Printf("CreateDiscordLinkCode: %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.CreateDiscordLinkCodeResponse{Code: code, ExpiresInSeconds: int64(linkCodeTTL / time.Second)}, nil
}

// redeem rate-limit defaults: bearer link codes are guessable, so throttle
// failed redeem attempts per Discord user to a sliding window. Overridable in
// tests via the Service fields below.
const (
	defaultRedeemLimit  = 10
	defaultRedeemWindow = 10 * time.Minute
)

// redeemAttempts is a per-Discord-user sliding-window counter of failed redeem
// attempts. Process-local (single control-plane instance) and mutex-guarded.
type redeemAttempts struct {
	mu      sync.Mutex
	buckets map[string]*redeemBucket
}

type redeemBucket struct {
	count   int
	resetAt time.Time
}

// allow reports whether another attempt is within budget WITHOUT consuming a
// slot (so only failures count). Expired windows reset.
func (a *redeemAttempts) allow(user string, limit int, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.buckets[user]
	if b == nil || now.After(b.resetAt) {
		return true
	}
	return b.count < limit
}

// recordFailure increments the failure count for user, opening a fresh window if
// none is active.
func (a *redeemAttempts) recordFailure(user string, window time.Duration, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.buckets[user]
	if b == nil || now.After(b.resetAt) {
		a.buckets[user] = &redeemBucket{count: 1, resetAt: now.Add(window)}
		return
	}
	b.count++
}

// clear drops a user's counter (called on a successful redeem).
func (a *redeemAttempts) clear(user string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.buckets, user)
}

// redeemLimiter lazily initializes and returns the per-user limiter, so tests
// that build a bare &Service{} don't need to touch NewService.
func (s *Service) redeemLimiter() *redeemAttempts {
	s.redeemOnce.Do(func() {
		s.redeem = &redeemAttempts{buckets: map[string]*redeemBucket{}}
	})
	return s.redeem
}

func (s *Service) redeemLimits() (int, time.Duration) {
	limit := s.redeemLimit
	if limit <= 0 {
		limit = defaultRedeemLimit
	}
	window := s.redeemWindow
	if window <= 0 {
		window = defaultRedeemWindow
	}
	return limit, window
}

func (s *Service) RedeemDiscordLinkCode(ctx context.Context, r *pb.RedeemDiscordLinkCodeRequest) (*pb.RedeemDiscordLinkCodeResponse, error) {
	if r.DiscordUserId == "" || r.Code == "" {
		return nil, status.Error(codes.InvalidArgument, "discord_user_id and code required")
	}
	lim := s.redeemLimiter()
	limit, window := s.redeemLimits()
	now := time.Now()
	if !lim.allow(r.DiscordUserId, limit, now) {
		return nil, status.Error(codes.ResourceExhausted, "too many attempts, try later")
	}
	acc, err := s.discord.RedeemDiscordLinkCode(ctx, r.DiscordUserId, r.Code)
	switch {
	case errors.Is(err, store.ErrInvalidLinkCode):
		lim.recordFailure(r.DiscordUserId, window, now)
		return nil, status.Error(codes.NotFound, "invalid or expired code")
	case errors.Is(err, store.ErrAccountLinkedElsewhere):
		return nil, status.Error(codes.FailedPrecondition, "that account is already linked to another Discord user")
	case err != nil:
		log.Printf("RedeemDiscordLinkCode: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	lim.clear(r.DiscordUserId)
	return &pb.RedeemDiscordLinkCodeResponse{AccountId: acc}, nil
}

func (s *Service) ResolveDiscordAccount(ctx context.Context, r *pb.ResolveDiscordAccountRequest) (*pb.ResolveDiscordAccountResponse, error) {
	acc, err := s.discord.ResolveDiscordAccount(ctx, r.DiscordUserId)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, store.ErrInvalidLinkCode) {
		return nil, status.Error(codes.NotFound, "not linked")
	}
	if err != nil {
		log.Printf("ResolveDiscordAccount: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.ResolveDiscordAccountResponse{AccountId: acc}, nil
}

// GetDiscordLinkStatus reads the WHOLE account's Discord link status. Same
// "member" floor as CreateDiscordLinkCode above — the profile page reads it
// for any active session (dashboard/profile/page.tsx), not owner-only.
func (s *Service) GetDiscordLinkStatus(ctx context.Context, r *pb.GetDiscordLinkStatusRequest) (*pb.GetDiscordLinkStatusResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	link, err := s.discord.GetDiscordLinkByAccount(ctx, r.AccountId)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, store.ErrInvalidLinkCode) {
		return &pb.GetDiscordLinkStatusResponse{Linked: false}, nil
	}
	if err != nil {
		log.Printf("GetDiscordLinkStatus: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.GetDiscordLinkStatusResponse{Linked: true, LinkedAt: timestamppb.New(link.CreatedAt)}, nil
}

// UnlinkDiscord is destructive over the WHOLE account's Discord link. Same
// "member" floor as CreateDiscordLinkCode above — unlinkDiscordAction
// (web/app/actions.ts) calls it for any active session, not owner-only.
func (s *Service) UnlinkDiscord(ctx context.Context, r *pb.UnlinkDiscordRequest) (*pb.UnlinkDiscordResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	if _, err := s.discord.DeleteDiscordLink(ctx, r.AccountId); err != nil {
		log.Printf("UnlinkDiscord: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.UnlinkDiscordResponse{}, nil
}

// defaultNotifLimit caps a bot poll when it asks for <= 0.
const defaultNotifLimit = 50

func (s *Service) ListPendingNotifications(ctx context.Context, r *pb.ListPendingNotificationsRequest) (*pb.ListPendingNotificationsResponse, error) {
	limit := r.Limit
	if limit <= 0 || limit > 200 {
		limit = defaultNotifLimit
	}
	rows, err := s.discord.ListPendingNotifications(ctx, limit)
	if err != nil {
		log.Printf("ListPendingNotifications: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListPendingNotificationsResponse{}
	for _, n := range rows {
		out.Notifications = append(out.Notifications, &pb.Notification{
			Id: n.ID, AccountId: n.AccountID, DiscordUserId: n.DiscordUserID,
			Kind: n.Kind, ServerId: n.ServerID, Payload: n.Payload,
		})
	}
	return out, nil
}

func (s *Service) MarkNotificationsDelivered(ctx context.Context, r *pb.MarkNotificationsDeliveredRequest) (*pb.MarkNotificationsDeliveredResponse, error) {
	if err := s.discord.MarkNotificationsDelivered(ctx, r.Ids); err != nil {
		log.Printf("MarkNotificationsDelivered: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.MarkNotificationsDeliveredResponse{}, nil
}
