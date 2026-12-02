package main

import (
	"context"
	"time"

	"mchost/internal/api"
	"mchost/internal/diagnose"
	"mchost/internal/store"
)

// This file wires lag-diagnostics Task 10's AutoSnapshotter to Postgres.
//
// It used to carry its own field-for-field copy of internal/api/
// diagnostics.go's private snapshotToStore/marshalContentDetail, because
// that pair was unexported and cmd/controlplane could not reach them. Task
// 10b (ruling R28) closed that seam: internal/api's converter is now
// exported (api.SnapshotToStore) and this file delegates to it instead of
// keeping a second copy in sync by hand. There is exactly one place left
// that decides what a diagnose.Snapshot becomes in server_diagnostics —
// api.SnapshotToStore — used by both RunServerDiagnostic (manual) and
// newAutoDiagnosticSaver below (auto). No import cycle: cmd/controlplane
// already imports internal/api for its own service wiring.

// autoDiagnosticInserter is the one *store.Store method this file needs.
// Defined locally, rather than taking *store.Store directly, so
// newAutoDiagnosticSaver is unit-testable with a fake instead of a real
// Postgres connection — store.Store itself exposes no narrower interface
// for this single call.
type autoDiagnosticInserter interface {
	InsertDiagnostic(ctx context.Context, d store.Diagnostic) error
}

// newAutoDiagnosticSaver builds the diagnose.SaveFunc AutoSnapshotter uses
// to persist a completed auto-snapshot. Always writes kind="auto",
// depth="counters": this slice never takes a "profile"-depth auto-snapshot
// (design doc §5 reserves "profile" — the main-thread spark capture — for a
// hard daily quota, out of this slice's scope; every auto-snapshot here is
// the cheap counters-only measurement).
//
// api.SnapshotToStore does not set ServerID (RunServerDiagnostic's own
// caller stamps it from the request id, for the same reason) — so this
// wrapper stamps it from the snapshot instead, same as the deleted local
// copy did. Mints its own id/CreatedAt rather than reading them back from
// the DB, for the same reason RunServerDiagnostic does
// (internal/api/diagnostics.go): InsertDiagnostic is :exec (no RETURNING)
// and relies on the column's own DEFAULT now() — there is no cheap way to
// read the exact DB-assigned timestamp back without an extra round trip
// this background path does not need either.
func newAutoDiagnosticSaver(st autoDiagnosticInserter, now func() time.Time) diagnose.SaveFunc {
	return func(ctx context.Context, snap diagnose.Snapshot) error {
		d := api.SnapshotToStore(snap, "auto", "counters")
		d.ServerID = snap.ServerID
		d.ID = randomHex(16)
		d.CreatedAt = now()
		return st.InsertDiagnostic(ctx, d)
	}
}
