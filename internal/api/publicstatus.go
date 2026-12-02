package api

import (
	"context"
	"log"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// SetPublicStatus toggles the per-server public status page (owner-gated). On
// first enable it mints a stable, non-enumerable slug; the slug never changes
// afterward (disable keeps it so the shared link doesn't rot).
func (s *Service) SetPublicStatus(ctx context.Context, r *pb.SetPublicStatusRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	slug := srv.PublicSlug
	if slug == "" && r.Enabled {
		// Mint a slug; check uniqueness against existing slugs (UNIQUE index is the
		// backstop). Name source = hostname localpart.
		name := srv.Hostname
		if i := strings.IndexByte(name, '.'); i >= 0 {
			name = name[:i]
		}
		for i := 0; i < 5; i++ {
			cand := publicSlugCandidate(name)
			if _, exists := s.cache.GetServerBySlug(ctx, cand); !exists {
				slug = cand
				break
			}
		}
		if slug == "" {
			return nil, status.Error(codes.Internal, "could not allocate a public slug")
		}
	}
	updated, err := s.cache.SetPublicStatus(ctx, r.Id, r.Enabled, r.ShowAddress, slug)
	if err != nil {
		log.Printf("SetPublicStatus: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return s.toPB(ctx, updated), nil
}

// GetPublicServerStatus is ANONYMOUS (no x-account-id) — like GetFleetStats. It
// returns only public-safe fields. A disabled page and an unknown slug return the
// SAME NotFound (anti-enumeration). The connect address leaves this handler only
// when the owner enabled public_show_address.
func (s *Service) GetPublicServerStatus(ctx context.Context, r *pb.GetPublicServerStatusRequest) (*pb.GetPublicServerStatusResponse, error) {
	srv, ok := s.cache.GetServerBySlug(ctx, r.Slug)
	if !ok || !srv.PublicStatusEnabled {
		return nil, status.Error(codes.NotFound, "status page not found")
	}
	out := &pb.GetPublicServerStatusResponse{
		DisplayLabel: srv.Motd,
		State:        publicState(srv.State),
		WakesOnJoin:  s.publicWakesOnJoin(ctx, srv),
		Version:      srv.Version,
		Flavor:       srv.Type,
	}
	if srv.PublicShowAddress {
		out.Addr = srv.Hostname
	}
	// Region + node label: resolve from the registry index (mirror toPB).
	s.nodeMu.RLock()
	if ni, found := s.nodeByID[srv.NodeID]; found {
		out.Region = ni.Region
		out.NodeLabel = ni.Label
		if out.NodeLabel == "" {
			out.NodeLabel = regionDefaultLabel(ni.Region)
		}
	} else if srv.NodeID != "" {
		if i := strings.LastIndex(srv.NodeID, "-"); i > 0 {
			out.Region = srv.NodeID[:i]
		}
	}
	s.nodeMu.RUnlock()
	// Uptime: time since the server last became active, only while running.
	if srv.State == "running" && srv.LastActiveAt != nil {
		if d := time.Since(*srv.LastActiveAt); d > 0 {
			out.UptimeSeconds = int64(d.Seconds())
		}
	}
	// Metrics through the staleness gate — honest-empty when not live. Latest()'s
	// own ok is NOT enough on its own: it is true for any fresh sample at all,
	// including a resource-only one (a VELOCITY proxy, or a tick-flavor server
	// on its first poll before rateTracker ever produces a rate) — TickLive is
	// the actual "tick data is real" gate, same as every other metrics endpoint
	// (metrics.go, admin.go, admin_forensics.go). This is the most public
	// surface in the product (the /s/<slug> status page and its badge.svg,
	// per web/lib/badge.ts) — it must not print a fabricated 0.0 as a reading.
	if latest, ok := s.metrics.Latest(srv.ID); ok && latest.TickLive {
		out.Live = true
		out.Tps, out.Mspt, out.Players = latest.TPS, latest.MSPT, int32(latest.Players)
		out.TpsSource = toPBTPSSource(latest.TPSSource)
		out.TargetTps, out.MsptP95, out.TickStatus = latest.TargetTPS, latest.MSPTp95, latest.TickStatus
	}
	// tps_source (and target_tps/mspt_p95/tick_status) travel per-point too —
	// see the same note in metrics.go's GetServerMetrics.
	for _, sm := range s.metrics.Series(srv.ID) {
		out.Series = append(out.Series, &pb.MetricSample{
			Tps: sm.TPS, Mspt: sm.MSPT, Players: int32(sm.Players), Ts: timestamppb.New(sm.At),
			TpsSource:  toPBTPSSource(sm.TPSSource),
			TargetTps:  sm.TargetTPS,
			MsptP95:    sm.MSPTp95,
			TickStatus: sm.TickStatus,
		})
	}
	// Enrichment (best-effort; a store hiccup must not 5xx the public page).
	now := time.Now()
	// Samples are keyed by the server's id — its name — and outlive a deleted
	// server: a peak from before this server existed is another server's.
	if peak, err := s.cache.PeakPlayersSince(ctx, srv.ID, laterOf(now.Add(-24*time.Hour), srv.CreatedAt)); err == nil {
		out.PeakPlayers_24H = peak
	}
	if peak, err := s.cache.PeakPlayersSince(ctx, srv.ID, laterOf(now.Add(-7*24*time.Hour), srv.CreatedAt)); err == nil {
		out.PeakPlayers_7D = peak
	}
	out.UptimePct_24H = s.publicUptimePct(ctx, srv.ID, srv.State == "running", srv.CreatedAt, now.Add(-24*time.Hour), now)
	out.UptimePct_7D = s.publicUptimePct(ctx, srv.ID, srv.State == "running", srv.CreatedAt, now.Add(-7*24*time.Hour), now)
	return out, nil
}

// publicUptimePct resolves the window's start-state (from the last state.*
// event strictly before it, falling back to the server's current running
// state when there's no prior history — conservative for brand-new servers)
// and derives the uptime% via uptimePct. The window start is clamped to the
// server's createdAt so a server younger than the window is never charged
// (or credited) uptime for the period before it existed — otherwise a
// currently-running young server would fall back to "running" for its whole
// pre-existence gap and report a phantom 100% instead of an honest
// 100%-of-its-real-lifetime. Best-effort: a store error yields the honest 0,
// never a failed RPC.
func (s *Service) publicUptimePct(ctx context.Context, id string, runningNow bool, createdAt, from, to time.Time) float64 {
	if createdAt.After(from) {
		from = createdAt // never claim uptime for a period before the server existed
	}
	evs, err := s.cache.ListServerEventsSince(ctx, id, from)
	if err != nil {
		return 0
	}
	startRunning := runningNow
	// An event from before the server existed is another server's that held
	// the name — it says nothing about this one's start-state.
	if prev, found, err := s.cache.LastEventBefore(ctx, id, from); err == nil && found && !prev.CreatedAt.Before(createdAt) && strings.HasPrefix(prev.Kind, "state.") {
		startRunning = prev.Kind == "state.running"
	}
	return uptimePct(evs, startRunning, from, to)
}

// laterOf is the later of two times.
func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// publicState normalizes internal states to the two public-safe values. All
// non-running states (starting/stopping/installing/error) collapse to "sleeping".
// publicWakesOnJoin reports whether a player joining this server now would
// start it — the ONLY basis on which a public surface may say "starts when a
// player joins". It mirrors the node's wakeJoinBlocked
// (cmd/controlplane/edgeadapters.go: a boot in progress admits the join
// whatever the toggle) and the admit gates a sleeping server fails on
// (lifecycle.Controller.admit): only a hibernated server can be woken — a
// start_failed server is latched off for auto-wakes, and installing /
// install_failed / stopping cannot transition to starting — then the owner's
// toggle, the disk quota, a frozen account, an empty wallet, email
// verification, the free grant and the spend cap. Store errors answer false:
// on a public page saying less is the honest failure. Transient refusals
// (capacity, low disk, a node move, the start-fail cooldown) are not modelled.
// The copy that reads this never names which gate said no.
func (s *Service) publicWakesOnJoin(ctx context.Context, srv store.Server) bool {
	switch srv.State {
	case "starting":
		return true
	case "hibernated":
	default:
		return false
	}
	if !srv.WakeOnJoin || srv.QuotaExceeded {
		return false
	}
	if s.accountFrozenFlag(ctx, srv.AccountID) {
		return false
	}
	if ok, err := s.accountFunded(ctx, srv.AccountID); err != nil || !ok {
		return false
	}
	if s.emailVerifyRequired {
		if ok, err := s.auth.EmailVerified(ctx, srv.AccountID); err != nil || !ok {
			return false
		}
	}
	if srv.Plan == "free" && s.freeGrantSeconds > 0 {
		used, err := s.billing.FreeAwakeSeconds(ctx, srv.AccountID, monthKeyUTC(time.Now()))
		if err != nil || used >= s.freeGrantSeconds {
			return false
		}
	}
	if srv.Plan == "metered" && s.spendCap != nil {
		// Fail-open like the admit gate (SpendCapOK): an unreadable or unset
		// cap never blocks a wake, so it never blocks the sentence either.
		if capMicros, err := s.spendCap.SpendCap(ctx, srv.AccountID); err == nil && capMicros > 0 {
			if spent, err := s.spendCap.MonthSpend(ctx, srv.AccountID); err == nil && spent >= capMicros {
				return false
			}
		}
	}
	return true
}

func publicState(s string) string {
	if s == "running" {
		return "running"
	}
	return "sleeping"
}
