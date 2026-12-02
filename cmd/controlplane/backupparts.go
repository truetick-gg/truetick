package main

import (
	"context"
	"log"
	"time"

	"mchost/internal/backup"
)

// staleBackupPartAge is how long a partial archive must have gone unwritten
// before the sweep deletes it (see backup.RemoveStaleParts). A tar in progress
// writes continuously, so an hour of silence means its process is gone.
const staleBackupPartAge = time.Hour

// staleBackupPartSweepEvery is how often the sweep runs after the first time.
const staleBackupPartSweepEvery = time.Hour

// runStaleBackupPartSweep is sweepStaleBackupParts on its production ticker,
// as main() and runAgent start it.
func runStaleBackupPartSweep(ctx context.Context, root string) {
	t := time.NewTicker(staleBackupPartSweepEvery)
	defer t.Stop()
	sweepStaleBackupParts(ctx, root, t.C)
}

// sweepStaleBackupParts deletes, under a node's backupRoot, the partial
// archives left by a tar whose process died mid-write. It sweeps right away
// and then on every tick, until ctx is done. Both the control process
// (its local node) and each agent run it: whichever process died owned the
// tar, and only that node's disk holds the leftover.
//
// Every deploy recreates the control container and can kill a tar in flight,
// and the due-by-age backup loop runs a pass five minutes after every start
// (hours long after a release that finds much overdue). Such a leftover is
// only minutes old when the new process starts, so the startup sweep leaves
// it; a sweep an hour or so later removes it.
func sweepStaleBackupParts(ctx context.Context, root string, ticks <-chan time.Time) {
	for {
		n, err := backup.RemoveStaleParts(root, staleBackupPartAge, time.Now())
		if n > 0 {
			log.Printf("backup: removed %d partial archive(s) under %s left by a tar that died mid-write", n, root)
		}
		if err != nil {
			log.Printf("backup: partial-archive sweep of %s: %v", root, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}
