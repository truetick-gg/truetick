-- +goose Up
-- window_seconds is how long the platform block's throttle/GC deltas
-- (throttled_pct, gc_wall_pct) were actually measured over —
-- diagnose.Platform.WindowSeconds (internal/diagnose/platform.go's Measure),
-- already carried on the internal node-to-control-plane wire
-- (cluster.v1.DiagnosticSnapshot.window_seconds) but dropped at this
-- table's own boundary until now. The panel used to show "over 5s" next to
-- these percentages from a hardcoded frontend constant instead of this real
-- number — true today only because it happens to mirror the same constant
-- the probe itself uses; a fix to the probe's window would silently make
-- that copy wrong without this column ever being consulted.
--
-- NULLable, no default, no backfill: a diagnosis whose platform block is
-- absent (platform_absent != '') never had a window to measure, and every
-- row already in this table predates the field entirely — fabricating a
-- number (0 or the probe's nominal constant) for either case is exactly the
-- kind of invented data this table's own NULL convention exists to refuse.
-- Same reasoning as throttled_pct/gc_wall_pct above it: NULL means "we did
-- not measure this," never "we measured zero."
ALTER TABLE server_diagnostics ADD COLUMN window_seconds double precision;

-- +goose Down
ALTER TABLE server_diagnostics DROP COLUMN window_seconds;
