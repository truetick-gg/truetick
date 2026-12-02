package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// ErrTickWaitReportNotFound is returned for an unknown (or deleted) report id.
var ErrTickWaitReportNotFound = errors.New("tickwait report not found")

// ErrTickWaitTokenMismatch: the report exists but the delete token isn't its own.
// Distinct from not-found so the plugin never tells its owner "deleted" when it
// wasn't (a report's existence is public anyway — its page is).
var ErrTickWaitTokenMismatch = errors.New("tickwait delete token mismatch")

// TickWaitReport is one uploaded TickWait measurement (ADR-0105). Payload is the
// validated report JSON; the labelled columns are a copy for listing.
type TickWaitReport struct {
	ID             string
	CreatedAt      time.Time
	PluginVersion  string
	HostLabel      string
	PlanLabel      string
	ServerSoftware string
	MCVersion      string
	CPUModel       string
	// FleetNodeID is our node the upload came from (by source address) and
	// FleetRegion its region; both "" for everyone else's servers.
	FleetNodeID string
	FleetRegion string
	WindowStart time.Time
	WindowEnd   time.Time
	Minutes     int32
	Payload     []byte
}

// InsertTickWaitReport stores a report with the hash of its delete token.
func (s *Store) InsertTickWaitReport(ctx context.Context, r TickWaitReport, deleteTokenHash string) error {
	return s.q.InsertTickWaitReport(ctx, sqlc.InsertTickWaitReportParams{
		ID:              r.ID,
		DeleteTokenHash: deleteTokenHash,
		PluginVersion:   r.PluginVersion,
		HostLabel:       r.HostLabel,
		PlanLabel:       r.PlanLabel,
		ServerSoftware:  r.ServerSoftware,
		McVersion:       r.MCVersion,
		CpuModel:        r.CPUModel,
		FleetNodeID:     pgtype.Text{String: r.FleetNodeID, Valid: r.FleetNodeID != ""},
		FleetRegion:     r.FleetRegion,
		WindowStart:     pgtype.Timestamptz{Time: r.WindowStart, Valid: true},
		WindowEnd:       pgtype.Timestamptz{Time: r.WindowEnd, Valid: true},
		Minutes:         r.Minutes,
		Payload:         r.Payload,
	})
}

// GetTickWaitReport returns a report by id, or ErrTickWaitReportNotFound.
func (s *Store) GetTickWaitReport(ctx context.Context, id string) (TickWaitReport, error) {
	row, err := s.q.GetTickWaitReport(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TickWaitReport{}, ErrTickWaitReportNotFound
		}
		return TickWaitReport{}, err
	}
	return TickWaitReport{
		ID:             row.ID,
		CreatedAt:      row.CreatedAt.Time,
		PluginVersion:  row.PluginVersion,
		HostLabel:      row.HostLabel,
		PlanLabel:      row.PlanLabel,
		ServerSoftware: row.ServerSoftware,
		MCVersion:      row.McVersion,
		CPUModel:       row.CpuModel,
		FleetNodeID:    row.FleetNodeID.String,
		FleetRegion:    row.FleetRegion,
		WindowStart:    row.WindowStart.Time,
		WindowEnd:      row.WindowEnd.Time,
		Minutes:        row.Minutes,
		Payload:        row.Payload,
	}, nil
}

// DeleteTickWaitReport removes a report when the token hash matches:
// ErrTickWaitReportNotFound for an unknown id, ErrTickWaitTokenMismatch for a
// wrong token.
func (s *Store) DeleteTickWaitReport(ctx context.Context, id, deleteTokenHash string) error {
	n, err := s.q.DeleteTickWaitReport(ctx, sqlc.DeleteTickWaitReportParams{ID: id, DeleteTokenHash: deleteTokenHash})
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if _, err := s.q.GetTickWaitDeleteTokenHash(ctx, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTickWaitReportNotFound
		}
		return err
	}
	return ErrTickWaitTokenMismatch
}

// TickWaitReportsBytes is the table's total size on disk (rows, TOAST, indexes).
func (s *Store) TickWaitReportsBytes(ctx context.Context) (int64, error) {
	return s.q.TickWaitReportsBytes(ctx)
}

// ListFeaturedTickWaitReports returns the reports an operator marked as our own
// measurements, newest first.
func (s *Store) ListFeaturedTickWaitReports(ctx context.Context, limit int32) ([]TickWaitReport, error) {
	rows, err := s.q.ListFeaturedTickWaitReports(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]TickWaitReport, 0, len(rows))
	for _, row := range rows {
		out = append(out, TickWaitReport{
			ID:             row.ID,
			CreatedAt:      row.CreatedAt.Time,
			PluginVersion:  row.PluginVersion,
			HostLabel:      row.HostLabel,
			PlanLabel:      row.PlanLabel,
			ServerSoftware: row.ServerSoftware,
			MCVersion:      row.McVersion,
			CPUModel:       row.CpuModel,
			FleetNodeID:    row.FleetNodeID.String,
			FleetRegion:    row.FleetRegion,
			WindowStart:    row.WindowStart.Time,
			WindowEnd:      row.WindowEnd.Time,
			Minutes:        row.Minutes,
			Payload:        row.Payload,
		})
	}
	return out, nil
}
