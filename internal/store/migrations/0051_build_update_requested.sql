-- +goose Up
-- build_update_requested_at: when the OWNER last asked for a server-jar update.
-- A sleeping server's wake must never depend on a vendor API (2026-07-16:
-- fill.papermc.io 502 blocked a paying customer's wake), so boots run from the
-- jar on disk. This marker time-boxes the exception: for a short window after an
-- owner-initiated start, the networked install path is allowed to run. It is a
-- timestamp rather than a flag so it self-expires — a failed install boot can
-- never poison later player wakes, and a DB-less agent needs no way to clear it.
ALTER TABLE servers ADD COLUMN build_update_requested_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE servers DROP COLUMN build_update_requested_at;
