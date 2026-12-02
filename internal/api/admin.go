package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"mchost/internal/fleet"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// chargeKind must match the ledger kind the meter writes for usage charges
// (internal/store/billing.go appends negative "accrual" entries).
// flatKind is the kind written by the daily flat-plan biller.
// usage = metered accrual + daily flat
const (
	chargeKind = "accrual"
	flatKind   = "flat"
)

// systemAccountID is the legacy account seeded at boot (no real user). It is
// hidden from the admin account list (F5).
const systemAccountID = "default"

func (s *Service) AdminGetStats(ctx context.Context, r *pb.AdminGetStatsRequest) (*pb.AdminStatsResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	days := r.Days
	if days <= 0 {
		days = 30
	}
	out := &pb.AdminStatsResponse{Days: days, ServersByState: map[string]int64{}}
	var err error
	if out.UsersTotal, err = s.admin.CountUsers(ctx); err != nil {
		log.Printf("AdminGetStats: count users: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if out.UsersNew, err = s.admin.CountUsersSince(ctx, days); err != nil {
		log.Printf("AdminGetStats: count new users: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if out.TopupMicros, err = s.admin.SumPaddleTopupsSince(ctx, days); err != nil {
		log.Printf("AdminGetStats: sum topups: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	charges, err := s.admin.SumLedgerKindSince(ctx, chargeKind, days)
	if err != nil {
		log.Printf("AdminGetStats: sum charges: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	flatCharges, err := s.admin.SumLedgerKindSince(ctx, flatKind, days)
	if err != nil {
		log.Printf("AdminGetStats: sum flat charges: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out.ChargeMicros = -(charges + flatCharges) // both kinds write negatives; report positive spend
	servers, err := s.cache.ListServers(ctx)
	if err != nil {
		log.Printf("AdminGetStats: list servers: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out.ServersTotal = int64(len(servers))
	for _, v := range servers {
		out.ServersByState[v.State]++
	}
	return out, nil
}

func (s *Service) AdminListAccounts(ctx context.Context, _ *pb.AdminListAccountsRequest) (*pb.AdminListAccountsResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	rows, err := s.admin.AdminListAccounts(ctx)
	if err != nil {
		log.Printf("AdminListAccounts: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.AdminListAccountsResponse{}
	for _, a := range rows {
		if a.ID == systemAccountID {
			continue // legacy boot-time account with no real user (F5)
		}
		out.Accounts = append(out.Accounts, &pb.AdminAccount{
			AccountId: a.ID, Email: a.Email, BalanceMicros: a.BalanceMicros,
			ServersCount: a.ServersCount, CreatedAt: timestamppb.New(a.CreatedAt),
			EmailVerified: a.EmailVerified,
			Frozen:        a.FrozenAt != nil, FrozenReason: a.FrozenReason,
		})
	}
	return out, nil
}

func (s *Service) AdminListServers(ctx context.Context, _ *pb.AdminListServersRequest) (*pb.AdminListServersResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	servers, err := s.cache.ListServers(ctx)
	if err != nil {
		log.Printf("AdminListServers: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	emails, err := s.admin.ListUserEmails(ctx)
	if err != nil {
		log.Printf("AdminListServers: emails: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.AdminListServersResponse{}
	for _, v := range servers {
		as := &pb.AdminServer{Server: s.toPB(ctx, v), OwnerEmail: emails[v.AccountID]}
		// Mirror GetServerMetrics: TickLive drives `live`; tps/mspt/players are only
		// real when TickLive. Latest() already applies the staleness gate. See
		// metrics.go's GetServerMetrics for why tps_source travels alongside tps
		// instead of folding into `live`.
		if latest, ok := s.metrics.Latest(v.ID); ok {
			as.Live = latest.TickLive
			if latest.TickLive {
				as.Tps, as.Mspt, as.Players = latest.TPS, latest.MSPT, int32(latest.Players)
				as.StatsTs = timestamppb.New(latest.At)
				as.TpsSource = toPBTPSSource(latest.TPSSource)
				as.TargetTps, as.MsptP95, as.TickStatus = latest.TargetTPS, latest.MSPTp95, latest.TickStatus
			}
		}
		out.Servers = append(out.Servers, as)
	}
	return out, nil
}

func (s *Service) AdminAdjustWallet(ctx context.Context, r *pb.AdminAdjustWalletRequest) (*pb.Wallet, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if r.AccountId == "" || r.Reason == "" || r.AdminEmail == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id, reason and admin_email are required")
	}
	if r.AmountMicros == 0 {
		return nil, status.Error(codes.InvalidArgument, "amount must be non-zero")
	}
	// Audit identity = the AUTHENTICATED admin (the x-account-id that passed
	// requireAdmin). The client-supplied admin_email is still required by shape
	// (panel back-compat) but its VALUE is ignored for the audit note — a
	// forgeable field would otherwise let one admin attribute a money move to
	// another (M-8). reason is CR/LF-stripped so it can't inject lines into the
	// log or the ledger parser the panel uses (L-10).
	adminEmail := callerAccount(ctx)
	if u, uerr := s.auth.GetUserByAccount(ctx, adminEmail); uerr == nil && u.Email != "" {
		adminEmail = u.Email
	}
	reason := sanitizeAuditText(r.Reason)
	note := fmt.Sprintf("admin:%s: %s", adminEmail, reason)
	bal, err := s.admin.AdjustWallet(ctx, r.AccountId, r.AmountMicros, note)
	if err != nil {
		log.Printf("AdminAdjustWallet: %q %d: %v", r.AccountId, r.AmountMicros, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin wallet adjust: account=%s micros=%d by=%s reason=%q", r.AccountId, r.AmountMicros, adminEmail, reason)
	return &pb.Wallet{AccountId: r.AccountId, BalanceMicros: bal}, nil
}

// sanitizeAuditText strips control characters from an admin-supplied audit string
// so it can't inject lines into operational logs or the ledger-note parser the
// panel renders (L-10): CR and other control chars are dropped, LF/TAB become a
// single space, and the result is length-capped.
func sanitizeAuditText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteByte(' ')
		case r == '\r' || r < 0x20 || r == 0x7f:
			// drop CR and other control characters
		default:
			b.WriteRune(r)
		}
		if b.Len() >= 256 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *Service) AdminSetAccountMaxRam(ctx context.Context, r *pb.AdminSetAccountMaxRamRequest) (*pb.AccountLimits, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id is required")
	}
	if r.MaxRamMb < 2048 || r.MaxRamMb > maxServerRamMB || r.MaxRamMb%2048 != 0 {
		return nil, status.Errorf(codes.InvalidArgument, "max_ram_mb must be 2048..%d and a multiple of 2048", maxServerRamMB)
	}
	if err := s.admin.SetAccountMaxRam(ctx, r.AccountId, r.MaxRamMb); err != nil {
		log.Printf("AdminSetAccountMaxRam: %q %d: %v", r.AccountId, r.MaxRamMb, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin set account max ram: account=%s max_ram_mb=%d", r.AccountId, r.MaxRamMb)
	return &pb.AccountLimits{MaxRamMb: r.MaxRamMb}, nil
}

// AdminSetAccountMaxServers mirrors AdminSetAccountMaxRam above (final
// review #3, 2026-08-16): the per-account server-cap override
// (accounts.max_servers, migration 0065; read side already wired —
// capacity.go/service.go's effectiveMaxServers) had no writer anywhere in
// the codebase, so ops could only raise it with a raw prod UPDATE, which
// hard rule 6 forbids. No new semantics beyond that mirror: same admin-only
// gate, same shape. The bound is ">= 0" rather than max_ram_mb's fixed
// 2048..32768 tiers — there is no hardware-driven tier ladder for a server
// count — matching the disk-quota override's own "0 = default" convention
// (AdminSetServerDiskQuota).
func (s *Service) AdminSetAccountMaxServers(ctx context.Context, r *pb.AdminSetAccountMaxServersRequest) (*pb.AccountLimits, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id is required")
	}
	if r.MaxServers < 0 {
		return nil, status.Error(codes.InvalidArgument, "max_servers must be >= 0 (0 resets to the config default)")
	}
	if err := s.admin.SetAccountMaxServers(ctx, r.AccountId, r.MaxServers); err != nil {
		log.Printf("AdminSetAccountMaxServers: %q %d: %v", r.AccountId, r.MaxServers, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin set account max servers: account=%s max_servers=%d", r.AccountId, r.MaxServers)
	return &pb.AccountLimits{MaxServers: r.MaxServers}, nil
}

// AdminSetAccountDiscount stores the partner discount (ADR-0076). Policy lives
// here, not in the store: bps is capped by config maxDiscountBps (default 50 %
// — a 100 % discount would be the free credit this replaces), an expiry is
// required whenever a discount is set (3 months, renewed at check-in; no
// open-ended discounts), and the note is stamped with the acting admin's
// email + date so the panel shows who set it without a new audit table
// (server_audit is server-keyed). bps 0 clears everything.
func (s *Service) AdminSetAccountDiscount(ctx context.Context, r *pb.AdminSetAccountDiscountRequest) (*pb.AccountLimits, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id is required")
	}
	// A comp (100 %, store.CompBps) sits outside the partner ceiling: it is the
	// founder's "free until a date" lever (2026-11-09), not a partner price.
	// It still needs an end date like every discount below.
	if r.DiscountBps != store.CompBps && (r.DiscountBps < 0 || r.DiscountBps > s.maxDiscountBps) {
		return nil, status.Errorf(codes.InvalidArgument, "discount_bps must be 0..%d (config maxDiscountBps; 0 clears) or %d (comp)", s.maxDiscountBps, store.CompBps)
	}
	var until *time.Time
	note := ""
	if r.DiscountBps > 0 {
		if r.DiscountUntil == nil {
			return nil, status.Error(codes.InvalidArgument, "discount_until is required when discount_bps > 0 — discounts always have an end date (ADR-0076)")
		}
		u := r.DiscountUntil.AsTime().UTC()
		if !u.After(s.now()) {
			return nil, status.Error(codes.InvalidArgument, "discount_until must be in the future")
		}
		until = &u
		// Same identity rule as AdminAdjustWallet (M-8): the actor is the
		// AUTHENTICATED admin, never a client-supplied field.
		adminEmail := callerAccount(ctx)
		if usr, uerr := s.auth.GetUserByAccount(ctx, adminEmail); uerr == nil && usr.Email != "" {
			adminEmail = usr.Email
		}
		note = fmt.Sprintf("by %s %s: %s", adminEmail, s.now().UTC().Format("2006-01-02"), sanitizeAuditText(r.Note))
	}
	if err := s.admin.SetAccountDiscount(ctx, r.AccountId, r.DiscountBps, until, note); err != nil {
		log.Printf("AdminSetAccountDiscount: %q bps=%d: %v", r.AccountId, r.DiscountBps, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin set account discount: account=%s bps=%d until=%v note=%q", r.AccountId, r.DiscountBps, until, note)
	out := &pb.AccountLimits{DiscountBps: r.DiscountBps, DiscountNote: note}
	if until != nil {
		out.DiscountUntil = timestamppb.New(*until)
	}
	return out, nil
}

func (s *Service) AdminSetServerDiskQuota(ctx context.Context, r *pb.AdminSetServerDiskQuotaRequest) (*pb.Server, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if r.ServerId == "" {
		return nil, status.Error(codes.InvalidArgument, "server_id is required")
	}
	if r.QuotaMb < 0 {
		return nil, status.Error(codes.InvalidArgument, "quota_mb must be >= 0 (0 resets to the default)")
	}
	updated, err := s.cache.SetServerDiskQuota(ctx, r.ServerId, r.QuotaMb)
	if err != nil {
		log.Printf("AdminSetServerDiskQuota: %q %d: %v", r.ServerId, r.QuotaMb, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin disk-quota set: server=%s quota_mb=%d", r.ServerId, r.QuotaMb)
	return s.toPB(ctx, updated), nil
}

func (s *Service) AdminCreatePromo(ctx context.Context, r *pb.AdminCreatePromoRequest) (*pb.AdminCreatePromoResponse, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	code := strings.ToUpper(strings.TrimSpace(r.Code))
	if code == "" || r.Source == "" {
		return nil, status.Error(codes.InvalidArgument, "code and source are required")
	}
	if r.AmountMicros <= 0 || r.MaxUses <= 0 {
		return nil, status.Error(codes.InvalidArgument, "amount_micros and max_uses must be positive")
	}
	var exp *time.Time
	if r.ExpiresAtUnix > 0 {
		t := time.Unix(r.ExpiresAtUnix, 0)
		exp = &t
	}
	if err := s.admin.CreatePromo(ctx, code, r.AmountMicros, r.Source, r.MaxUses, exp); err != nil {
		if errors.Is(err, store.ErrPromoCodeExists) {
			return nil, status.Error(codes.AlreadyExists, "code already exists")
		}
		log.Printf("AdminCreatePromo: %q: %v", code, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin promo created: code=%s amount=%d source=%s max=%d", code, r.AmountMicros, r.Source, r.MaxUses)
	return &pb.AdminCreatePromoResponse{Promo: &pb.AdminPromo{
		Code: code, AmountMicros: r.AmountMicros, Source: r.Source, MaxUses: r.MaxUses, Used: 0,
		ExpiresAtUnix: r.ExpiresAtUnix,
	}}, nil
}

func (s *Service) AdminListPromos(ctx context.Context, _ *pb.AdminListPromosRequest) (*pb.AdminListPromosResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	list, err := s.admin.ListPromos(ctx)
	if err != nil {
		log.Printf("AdminListPromos: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.AdminListPromosResponse{}
	for _, p := range list {
		ap := &pb.AdminPromo{
			Code: p.Code, AmountMicros: p.AmountMicros, Source: p.Source,
			MaxUses: p.MaxUses, Used: p.Used, CreatedAtUnix: p.CreatedAt.Unix(),
			Disabled: p.Disabled,
		}
		if p.ExpiresAt != nil {
			ap.ExpiresAtUnix = p.ExpiresAt.Unix()
		}
		out.Promos = append(out.Promos, ap)
	}
	return out, nil
}

func (s *Service) AdminListNodes(ctx context.Context, _ *pb.AdminListNodesRequest) (*pb.AdminListNodesResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	nodes, err := s.admin.ListNodes(ctx)
	if err != nil {
		log.Printf("AdminListNodes: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	servers, err := s.cache.ListServers(ctx)
	if err != nil {
		log.Printf("AdminListNodes: servers: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	total := map[string]int32{}
	running := map[string]int32{}
	for _, sv := range servers {
		total[sv.NodeID]++
		if sv.State != "hibernated" && sv.State != "install_failed" && sv.State != "start_failed" {
			running[sv.NodeID]++
		}
	}
	out := &pb.AdminListNodesResponse{}
	for _, n := range nodes {
		out.Nodes = append(out.Nodes, &pb.AdminNode{
			Id: n.ID, Region: n.Region, State: n.State, Role: n.Role, Provider: n.Provider,
			CostPerHourMicros: n.CostPerHourMicros, ProvisionedAtUnix: n.ProvisionedAt.Unix(),
			PublicIp: n.PublicIP, ServersTotal: total[n.ID], RunningServers: running[n.ID],
		})
	}
	return out, nil
}

func (s *Service) AdminFleetSpend(ctx context.Context, _ *pb.AdminFleetSpendRequest) (*pb.AdminFleetSpendResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	if s.fleet == nil {
		return &pb.AdminFleetSpendResponse{Enabled: false}, nil
	}
	snap := s.fleet.SpendSnapshot(ctx)
	return &pb.AdminFleetSpendResponse{
		Enabled:              true,
		RunRateMicrosPerHour: snap.RunRateMicrosPerHour,
		ProjectedMonthMicros: snap.ProjectedMonthMicros,
		BudgetCapMicrosMonth: snap.BudgetCapMicrosMonth,
		ActiveBurstNodes:     int32(snap.ActiveBurstNodes),
		TotalNodes:           int32(snap.TotalNodes),
	}, nil
}

func (s *Service) AdminProvisionNode(ctx context.Context, r *pb.AdminProvisionNodeRequest) (*pb.AdminProvisionNodeResponse, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if s.fleet == nil {
		return nil, status.Error(codes.FailedPrecondition, "fleet autoscaling is not enabled")
	}
	if r.Region == "" {
		return nil, status.Error(codes.InvalidArgument, "region is required")
	}
	d := fleet.Demand{RAMMb: int(r.RamMb), Modded: r.Modded}
	region := r.Region
	// Provision is slow (minutes); run it detached so the RPC returns immediately.
	// Use a background context so a completed RPC doesn't cancel the provision run.
	go func() {
		if id, err := s.fleet.Provision(context.Background(), region, d); err != nil {
			log.Printf("AdminProvisionNode: region=%s: %v", region, err)
		} else {
			log.Printf("AdminProvisionNode: provisioned %s in region %s", id, region)
		}
	}()
	return &pb.AdminProvisionNodeResponse{Message: "provisioning a node in region " + region + " — watch the admin nodes list"}, nil
}

func (s *Service) AdminDisablePromo(ctx context.Context, r *pb.AdminDisablePromoRequest) (*pb.AdminDisablePromoResponse, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	code := strings.ToUpper(strings.TrimSpace(r.Code))
	if code == "" {
		return nil, status.Error(codes.InvalidArgument, "code is required")
	}
	if err := s.admin.DisablePromo(ctx, code); err != nil {
		if errors.Is(err, store.ErrPromoNotFound) {
			return nil, status.Error(codes.NotFound, "promo code not found")
		}
		log.Printf("AdminDisablePromo: %q: %v", code, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin promo disabled: code=%s", code)
	return &pb.AdminDisablePromoResponse{Promo: &pb.AdminPromo{Code: code, Disabled: true}}, nil
}

func (s *Service) AdminDeletePromo(ctx context.Context, r *pb.AdminDeletePromoRequest) (*pb.AdminDeletePromoResponse, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	code := strings.ToUpper(strings.TrimSpace(r.Code))
	if code == "" {
		return nil, status.Error(codes.InvalidArgument, "code is required")
	}
	if err := s.admin.DeletePromo(ctx, code); err != nil {
		switch {
		case errors.Is(err, store.ErrPromoNotFound):
			return nil, status.Error(codes.NotFound, "promo code not found")
		case errors.Is(err, store.ErrPromoHasRedemptions):
			return nil, status.Error(codes.FailedPrecondition, "promo has redemptions; disable it instead")
		}
		log.Printf("AdminDeletePromo: %q: %v", code, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("admin promo deleted: code=%s", code)
	return &pb.AdminDeletePromoResponse{}, nil
}
