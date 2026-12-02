package store

import (
	"context"

	"mchost/internal/store/sqlc"
)

// IncrFreeAwakeAndGet adds deltaSeconds of awake-time to the account's
// free-tier grant counter for monthKey ('YYYY-MM' UTC, caller-formatted —
// the store treats it as an opaque key) and returns the running total for
// that month. This is a stored counter, NOT wallet credit: it never touches
// balance_micros, and a new month_key starts a fresh row (implicit reset).
func (s *Store) IncrFreeAwakeAndGet(ctx context.Context, accountID, monthKey string, deltaSeconds int64) (int64, error) {
	return s.q.IncrFreeAwake(ctx, sqlc.IncrFreeAwakeParams{
		AccountID:    accountID,
		MonthKey:     monthKey,
		AwakeSeconds: deltaSeconds,
	})
}

// FreeAwakeSeconds returns the account's accumulated free-tier awake-seconds
// for monthKey, or 0 if no row exists yet (never used this month).
func (s *Store) FreeAwakeSeconds(ctx context.Context, accountID, monthKey string) (int64, error) {
	return s.q.FreeAwakeSeconds(ctx, sqlc.FreeAwakeSecondsParams{
		AccountID: accountID,
		MonthKey:  monthKey,
	})
}

// CountServersByAccountAndPlan counts an account's servers on a given plan
// ('free' | 'metered' | 'flat') — used to gate the free-tier one-server-per-
// account limit (Task 3) without caring about server state.
func (s *Store) CountServersByAccountAndPlan(ctx context.Context, accountID, plan string) (int64, error) {
	return s.q.CountServersByAccountAndPlan(ctx, sqlc.CountServersByAccountAndPlanParams{
		AccountID: accountID,
		Plan:      plan,
	})
}

// CountFreeServersByRegion counts live plan='free' servers assigned to nodes
// in region (join through node_id — region lives on the node row). Backs
// GetFreeAvailability's live "slots open" number (free-tier public funnel
// spec, Task C1).
func (s *Store) CountFreeServersByRegion(ctx context.Context, region string) (int64, error) {
	return s.q.CountFreeServersByRegion(ctx, region)
}

// CountFreeServersByNode counts live plan='free' servers on nodeID. Per-node
// existence count (multi-node region spec §2.2): the existence cap is
// enforced on the NODE — wake slots are physically per-node — and region
// numbers are sums of per-node remainders. node_id is fixed at create.
func (s *Store) CountFreeServersByNode(ctx context.Context, nodeID string) (int64, error) {
	return s.q.CountFreeServersByNode(ctx, nodeID)
}

// SumRamMBByNode returns total provisioned ram_mb on nodeID across ALL plans
// (RAM is one shared pool per node) — paid-placement spread heuristic (multi-
// node region spec §2.3). Deterministic, DB-only — no cluster RPC in the
// create path. Empty node -> 0.
func (s *Store) SumRamMBByNode(ctx context.Context, nodeID string) (int64, error) {
	return s.q.SumRamMBByNode(ctx, nodeID)
}
