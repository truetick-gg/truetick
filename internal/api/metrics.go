package api

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

// headlineWindow is the panel tile's headline window (Task 7): the trailing
// 60 seconds, counted off the world tick counter the same way aggregateMinute
// counts a whole minute — see serverstats.HeadlineTPS. The value itself lives
// in serverstats, next to the arithmetic that depends on it: the window and
// the poll cadence together decide how far a healthy server's headline can be
// understated for one poll (serverstats.HeadlineFloorTPS), so they must not
// drift apart in two packages.
const headlineWindow = serverstats.HeadlineWindow

// TickHistoryStore is the central-DB side of the minute-bucket tick history
// GetServerTickHistory reads (honest-tick-metrics Task 5's
// server_tick_minutes, written by the Task 6 aggregator). Satisfied by
// *store.Store.
type TickHistoryStore interface {
	ListTickMinutesSince(ctx context.Context, serverID string, since time.Time, limit int32) ([]store.TickMinute, error)
}

// SetTickHistoryStore wires the minute-bucket tick history store (optional
// dependency, same convention as SetForensicsStore). Nil means
// GetServerTickHistory always fails Internal instead of panicking.
func (s *Service) SetTickHistoryStore(t TickHistoryStore) { s.tickHistory = t }

// Tick-history window bounds (task-7 brief): hours is clamped into [1, 720]
// server-side rather than rejected — a request outside range still gets a
// useful (if adjusted) window, and the response's own Hours field always
// reports what was actually applied, so a caller can never be misled about
// which window it is looking at.
const (
	minTickHistoryHours     = 1
	maxTickHistoryHours     = 720
	defaultTickHistoryHours = 24
)

// tickHistoryRowCap is the row bound handed to the store for a given window.
// One bucket per minute is the table's own primary key (server_id, minute),
// so hours*60 is the most a correct table can hold inside the window; the
// spare minute absorbs a boundary row without ever letting the bound become
// the thing that decides what the caller sees.
//
// It matters because the window itself is generous: 720 hours is 43,200
// minutes, and at one row each that is a single response in the megabytes.
// The cap does not make that response smaller — asking for 30 days of
// minute-resolution data is a request for 30 days of minute-resolution data —
// but it does mean the worst case is a number stated here rather than
// "whatever is in the table", so a duplicated or corrupted row set cannot turn
// one authenticated GET into an unbounded read. Callers who want a long span
// cheaply should ask for narrower windows, not rely on this.
func tickHistoryRowCap(hours int32) int32 { return hours*60 + 1 }

// clampTickHistoryHours enforces the [1, 720] contract: 0 (proto3 zero / the
// field left unset) defaults to a day; anything else out of range clamps to
// the nearest bound.
func clampTickHistoryHours(h int32) int32 {
	switch {
	case h == 0:
		return defaultTickHistoryHours
	case h < minTickHistoryHours:
		return minTickHistoryHours
	case h > maxTickHistoryHours:
		return maxTickHistoryHours
	default:
		return h
	}
}

// GetServerTickHistory returns up to `hours` of minute-bucket tick health for
// one server (honest-tick-metrics Task 7), for the panel's 24h chart (Task
// 10) and similar API/CLI consumers. Ownership goes through the same
// s.ownServer helper GetServerMetrics uses below — a second copy of that
// check is how the two RPCs' account-scoping would eventually drift apart.
func (s *Service) GetServerTickHistory(ctx context.Context, r *pb.GetServerTickHistoryRequest) (*pb.GetServerTickHistoryResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if s.tickHistory == nil {
		return nil, status.Error(codes.Internal, "tick history is not configured")
	}
	hours := clampTickHistoryHours(r.Hours)
	// Never before this server existed: minutes are keyed by its id — its
	// name — and a server deleted earlier under the name left its own.
	since := laterOf(s.now().Add(-time.Duration(hours)*time.Hour), srv.CreatedAt)
	rows, err := s.tickHistory.ListTickMinutesSince(ctx, r.Id, since, tickHistoryRowCap(hours))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list tick minutes: %v", err)
	}
	out := &pb.GetServerTickHistoryResponse{Hours: hours}
	for _, row := range rows {
		out.Minutes = append(out.Minutes, &pb.TickMinute{
			Minute:   timestamppb.New(row.Minute),
			Tps:      row.TPS,
			MsptMean: row.MSPTMean,
			// row.MSPTp95 is already *float64 (nil = NULL in the DB, meaning "no
			// tail" — cores below the tick-command floor never print one). Assign
			// the pointer directly: a NULL row must round-trip as an absent field,
			// never as a fabricated 0.0 (see store.TickMinute's own doc).
			MsptP95: row.MSPTp95,
			Players: row.Players,
			Lagging: row.Lagging,
			Samples: row.Samples,
		})
	}
	return out, nil
}

func (s *Service) GetServerMetrics(ctx context.Context, r *pb.GetServerMetricsRequest) (*pb.ServerMetrics, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	out := &pb.ServerMetrics{CpuPercent: -1}
	latest, ok := s.metrics.Latest(r.Id)
	if ok {
		out.Live = latest.TickLive // tick stats drive `live`; resource rides separately
		if latest.TickLive {
			out.Tps, out.Mspt, out.Players = latest.TPS, latest.MSPT, int32(latest.Players)
			// tps_source travels alongside tps, not instead of `live`: `live` means
			// "tick data exists" (players/mspt are real), which is NOT the same
			// claim as "a TPS reading exists" — the `tick` flavor can set TickLive
			// before rateTracker ever produces a rate (first poll after start/wake,
			// or any other Observe ok=false case). TPS_SOURCE_UNSPECIFIED here means
			// exactly that: 0.0 is an absence, not a measurement, and the consumer
			// must read tps together with tps_source to tell them apart (Task 9
			// teaches the panel to do this; until then this endpoint at least stops
			// hiding MSPT/players behind a TPS reading that hasn't happened yet).
			out.TpsSource = toPBTPSSource(latest.TPSSource)
			// target_tps/mspt_p95/tick_status land alongside tps/mspt above — see
			// the proto comment on ServerMetrics.tps_source for why these three
			// need no analogous presence flag (each one's own zero value is
			// unambiguous, unlike TPS's).
			out.TargetTps, out.MsptP95, out.TickStatus = latest.TargetTPS, latest.MSPTp95, latest.TickStatus
		}
		out.CpuPercent, out.MemUsedMb, out.MemLimitMb = latest.CPUPercent, latest.MemUsedMB, latest.MemLimitMB
		out.HeapUsedMb, out.HeapMaxMb = latest.HeapUsedMB, latest.HeapMaxMB
	}
	// tps_source travels per-point too: a bucket with no TPS reading (same
	// TickLive-true-but-Unspecified state as the current sample above) must be
	// distinguishable from a bucket that measured an actual zero, so a future
	// chart (Task 10) can draw a gap instead of a fabricated dip to 0.
	series := s.metrics.Series(r.Id)
	for _, sm := range series {
		out.Series = append(out.Series, &pb.MetricSample{
			Tps: sm.TPS, Mspt: sm.MSPT, Players: int32(sm.Players), Ts: timestamppb.New(sm.At),
			CpuPercent: sm.CPUPercent, MemUsedMb: sm.MemUsedMB, MemLimitMb: sm.MemLimitMB,
			HeapUsedMb: sm.HeapUsedMB, HeapMaxMb: sm.HeapMaxMB,
			TpsSource:  toPBTPSSource(sm.TPSSource),
			TargetTps:  sm.TargetTPS,
			MsptP95:    sm.MSPTp95,
			TickStatus: sm.TickStatus,
		})
	}
	// headline_tps/headline_window_seconds (Task 7): the trailing-60s headline,
	// counted off the tick counter the same way as the minute buckets — NOT the
	// same number as `tps` above, which is the single latest poll's own reading
	// (used by the sparkline/alerter; see serverstats.HeadlineTPS's doc). When
	// ok is false both fields stay at their honest zero — headline_window_
	// seconds == 0 is self-describing "no headline yet", since a real (ok=true)
	// window always rounds up to at least 1 second below, never 0.
	//
	// Fewer than two readings in the window is only ONE of the ways ok comes
	// back false, and this comment used to name it as the only one — see
	// HeadlineTPS's own doc, which is the authority: two or more readings still
	// yield false when no step in the window provably ticked (counterRate's
	// activeSpan branch) or when the counter never moved with nobody confirmed
	// online (honestZeroDelta, the pause-when-empty gate). Nothing here depends
	// on which case it was; the zero-value contract above is the same for all
	// of them.
	if hp, actual, hok := serverstats.HeadlineTPS(series, headlineWindow, s.now()); hok {
		out.HeadlineTps = hp
		// Round UP to whole seconds: truncating (int32(actual.Seconds())) could
		// print headline_window_seconds == 0 for a genuine sub-second window
		// sitting right next to a nonzero headline_tps — exactly the
		// contradiction the zero-value convention above depends on not
		// happening (0 must mean "no headline", never "a live one under a
		// second old").
		out.HeadlineWindowSeconds = int32((actual + time.Second - 1) / time.Second)
	}
	return out, nil
}

// toPBTPSSource maps the collector's own serverstats.TPSSource onto the wire
// enum by name, not by numeric identity — an explicit switch survives either
// enum being reordered/extended independently, where a bare int32 cast would
// silently start lying the moment they diverged. Shared by every internal/api
// handler that publishes tps_source (admin.go, admin_forensics.go): all three
// wire messages (ServerMetrics, MetricSample, AdminServer) use the same
// controlplane.v1.TPSSource enum.
func toPBTPSSource(s serverstats.TPSSource) pb.TPSSource {
	switch s {
	case serverstats.TPSSourceCore:
		return pb.TPSSource_TPS_SOURCE_CORE
	case serverstats.TPSSourceMeasured:
		return pb.TPSSource_TPS_SOURCE_MEASURED
	default:
		return pb.TPSSource_TPS_SOURCE_UNSPECIFIED
	}
}
