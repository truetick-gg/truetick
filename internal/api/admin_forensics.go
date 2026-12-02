package api

import (
	"context"
	"log"
	"sort"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// ForensicsStore is the subset of *store.Store the admin forensics RPCs need.
// RecordServerEvent (admin-ops, slice 3, Task 3) lets admin-ops handlers
// (e.g. AdminSetAccountFrozen's freeze stop-loop) append a system event
// through the same store this RPC set reads from. *store.Store already
// satisfies it.
type ForensicsStore interface {
	ListServerEvents(ctx context.Context, serverID string, limit int) ([]store.ServerEvent, error)
	RecordServerEvent(ctx context.Context, e store.ServerEvent) error
}

// SetForensicsStore wires the forensic event store (optional dependency,
// same convention as SetLocalNodeID). Also used by admin-ops handlers via
// recordOpsEvent (admin_ops.go) to log best-effort system events.
func (s *Service) SetForensicsStore(f ForensicsStore) { s.forensics = f }

// AdminGetServer returns a single server's forensic snapshot (server row +
// owner email + live tick sample) with no ownership check — reachable by a
// full admin or a read-only staff caller, gated on requireStaff. Mirrors
// AdminListServers' per-server mapping.
func (s *Service) AdminGetServer(ctx context.Context, r *pb.AdminGetServerRequest) (*pb.AdminServer, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	srv, ok := s.cache.GetServer(ctx, r.Id)
	if !ok {
		return nil, status.Error(codes.NotFound, "server not found")
	}
	emails, err := s.admin.ListUserEmails(ctx)
	if err != nil {
		log.Printf("AdminGetServer: emails: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	as := &pb.AdminServer{Server: s.toPB(ctx, srv), OwnerEmail: emails[srv.AccountID]}
	// Mirror AdminListServers/GetServerMetrics: TickLive drives `live`; tps_source
	// travels alongside tps — see metrics.go's GetServerMetrics for why.
	if latest, ok := s.metrics.Latest(srv.ID); ok {
		as.Live = latest.TickLive
		if latest.TickLive {
			as.Tps, as.Mspt, as.Players = latest.TPS, latest.MSPT, int32(latest.Players)
			as.StatsTs = timestamppb.New(latest.At)
			as.TpsSource = toPBTPSSource(latest.TPSSource)
			as.TargetTps, as.MsptP95, as.TickStatus = latest.TargetTPS, latest.MSPTp95, latest.TickStatus
		}
	}
	return as, nil
}

// AdminServerTimeline returns a merged, reverse-chronological forensic feed
// for a server: system events (server_events, best-effort recorded at
// lifecycle choke points) interleaved with user actions (server_audit). No
// ownership check — reachable by a full admin or a read-only staff caller,
// gated on requireStaff. limit is clamped to [1, 500]; 0/negative
// defaults to 100 and applies to the FINAL merged+sorted list (not each
// source independently).
func (s *Service) AdminServerTimeline(ctx context.Context, r *pb.AdminServerTimelineRequest) (*pb.AdminServerTimelineResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	limit := int(r.Limit)
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	out := &pb.AdminServerTimelineResponse{}
	if s.forensics != nil {
		evs, err := s.forensics.ListServerEvents(ctx, r.Id, limit)
		if err != nil {
			log.Printf("AdminServerTimeline: events: %v", err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		for _, e := range evs {
			out.Entries = append(out.Entries, &pb.TimelineEntry{
				Ts: timestamppb.New(e.CreatedAt), Source: "system", Kind: e.Kind, Detail: e.Detail,
			})
		}
	}
	if s.auditStore != nil {
		aud, err := s.auditStore.ListAudit(ctx, r.Id, limit)
		if err != nil {
			log.Printf("AdminServerTimeline: audit: %v", err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		for _, a := range aud {
			out.Entries = append(out.Entries, &pb.TimelineEntry{
				Ts: timestamppb.New(a.CreatedAt), Source: "user", Kind: a.Action, Detail: a.Detail, Actor: a.UserID,
			})
		}
	}
	sort.SliceStable(out.Entries, func(i, j int) bool {
		return out.Entries[i].Ts.AsTime().After(out.Entries[j].Ts.AsTime())
	})
	if len(out.Entries) > limit {
		out.Entries = out.Entries[:limit]
	}
	return out, nil
}

// AdminServerMetrics mirrors GetServerMetrics (internal/api/metrics.go) minus
// the ownership check — reachable by a full admin or a read-only staff
// caller, gated on requireStaff.
func (s *Service) AdminServerMetrics(ctx context.Context, r *pb.AdminServerMetricsRequest) (*pb.ServerMetrics, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	out := &pb.ServerMetrics{CpuPercent: -1}
	latest, ok := s.metrics.Latest(r.Id)
	if ok {
		out.Live = latest.TickLive
		if latest.TickLive {
			out.Tps, out.Mspt, out.Players = latest.TPS, latest.MSPT, int32(latest.Players)
			out.TpsSource = toPBTPSSource(latest.TPSSource)
			out.TargetTps, out.MsptP95, out.TickStatus = latest.TargetTPS, latest.MSPTp95, latest.TickStatus
		}
		out.CpuPercent, out.MemUsedMb, out.MemLimitMb = latest.CPUPercent, latest.MemUsedMB, latest.MemLimitMB
	}
	// tps_source (and target_tps/mspt_p95/tick_status) travel per-point too —
	// see the same note in metrics.go's GetServerMetrics.
	for _, sm := range s.metrics.Series(r.Id) {
		out.Series = append(out.Series, &pb.MetricSample{
			Tps: sm.TPS, Mspt: sm.MSPT, Players: int32(sm.Players), Ts: timestamppb.New(sm.At),
			CpuPercent: sm.CPUPercent, MemUsedMb: sm.MemUsedMB, MemLimitMb: sm.MemLimitMB,
			TpsSource:  toPBTPSSource(sm.TPSSource),
			TargetTps:  sm.TargetTPS,
			MsptP95:    sm.MSPTp95,
			TickStatus: sm.TickStatus,
		})
	}
	return out, nil
}

// AdminGetServerLogs mirrors GetServerLogs (internal/api/logs.go) minus the
// ownership check — reachable by a full admin or a read-only staff caller,
// gated on requireStaff. Reads docker log lines for any server via the
// router regardless of who owns it.
func (s *Service) AdminGetServerLogs(ctx context.Context, r *pb.AdminGetServerLogsRequest) (*pb.GetServerLogsResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	lines, cursor, missing, err := s.router.ServerLogs(ctx, r.Id, sanitizeCursor(r.Cursor), clampTail(int(r.Tail)))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "logs: %v", err)
	}
	return &pb.GetServerLogsResponse{Lines: lines, Cursor: cursor, ContainerMissing: missing}, nil
}
