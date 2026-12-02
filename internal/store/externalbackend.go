package store

import (
	"context"
	"errors"
	"fmt"

	"mchost/internal/store/sqlc"
)

// ErrExternalPortsExhausted is returned by SetExternalBackend(enable=true)
// when every port in [portFrom,portTo] is already allocated to some server
// (servers_external_backend_port_idx is a GLOBAL partial unique index — one
// public port space for the whole fleet, unlike network_port, which became
// per-node in migration 0064/task-11 — external_backend_port is a
// publicly-dialed port, so its uniqueness genuinely has to be global).
var ErrExternalPortsExhausted = errors.New("no free external backend port in range")

// maxExternalPortRetries bounds the retry loop on a unique-violation race for
// the same port (same class as AttachServerToNetwork/maxAttachPortRetries). A
// package var (not const) so a test can lower it.
var maxExternalPortRetries = 3

// SetExternalBackend enables or disables the public external-backend port on
// a server. Enable allocates the lowest free port in [portFrom,portTo] in a
// transaction (scan used ports -> pick min free -> write), retrying on a
// unique-violation race; ErrExternalPortsExhausted if the range is
// definitively full. Disable clears the port (idempotent). Returns the
// allocated port on enable, 0 on disable.
func (s *Store) SetExternalBackend(ctx context.Context, serverID string, enable bool, portFrom, portTo int) (int, error) {
	if !enable {
		return 0, s.q.ClearExternalBackendPort(ctx, serverID)
	}
	var lastErr error
	for attempt := 0; attempt < maxExternalPortRetries; attempt++ {
		port, err := s.setExternalBackendOnce(ctx, serverID, portFrom, portTo)
		if err == nil {
			return port, nil
		}
		if isUniqueViolationOn(err, "servers_external_backend_port_idx") {
			lastErr = err
			continue // another concurrent enable took the port we picked; rescan and retry
		}
		return 0, err
	}
	// Every retry was consumed by a real unique-violation race, not a
	// definitive "range is full" rescan (setExternalBackendOnce already
	// returns ErrExternalPortsExhausted directly for that case below). The
	// caller must still see the honest sentinel here, never the raw
	// *pgconn.PgError constraint text.
	return 0, fmt.Errorf("%w: exhausted %d retries racing for an external port: %v", ErrExternalPortsExhausted, maxExternalPortRetries, lastErr)
}

func (s *Store) setExternalBackendOnce(ctx context.Context, serverID string, portFrom, portTo int) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	used, err := q.UsedExternalBackendPorts(ctx)
	if err != nil {
		return 0, err
	}
	usedSet := make(map[int]bool, len(used))
	for _, p := range used {
		usedSet[int(p)] = true
	}
	port := 0
	for p := portFrom; p <= portTo; p++ {
		if !usedSet[p] {
			port = p
			break
		}
	}
	if port == 0 {
		return 0, ErrExternalPortsExhausted
	}
	if err := q.SetExternalBackendPort(ctx, sqlc.SetExternalBackendPortParams{ID: serverID, ExternalBackendPort: int32(port)}); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return port, nil
}
