package api

import (
	"context"
	"log"
	"time"

	"mchost/internal/backup"
)

// adoptMinAge is how old an on-disk archive must be before the sweep will
// adopt it. It is deliberately the same value as the detached operation
// ceiling (dataPlane.backupOpTimeout, 30m): nothing older than the ceiling can
// still be in flight, so anything older is finished — complete or abandoned.
const adoptMinAge = 30 * time.Minute

// AdoptOrphanBackups records archives that exist on a node's disk but have no
// row in the central DB.
//
// They arise whenever a snapshot's caller went away before InsertBackup ran:
// the agent finished writing a perfectly good archive that the panel could not
// see (ListBackups reads the central DB) and retention never pruned (prune
// walks DB rows). Two such archives sat on eu-2 for ashsmp on 2026-08-04
// while the customer was told the backup had failed.
//
// busy reports whether a long operation is currently claimed for a server;
// those are skipped so a half-written archive is never adopted. moving
// mirrors runBackupSweep's own moving check (cmd/controlplane/backupsweep.go):
// a server mid node-move is skipped for the same reason the sweep skips it —
// this function routes by serverID, so during a move it would read the
// SOURCE node's disk and insert a central row that Move's DeprovisionOn is
// about to delete out from under, right after the flip. Without this check,
// AdoptOrphanBackups reintroduces exactly the "row with nothing behind it"
// failure class runBackupSweep's own moving check exists to prevent — busy
// (opGuard) does not cover a move in progress, since servermove never
// touches opGuard (whole-branch review, 2026-08-05).
func AdoptOrphanBackups(ctx context.Context, router RouterPort, bs BackupStore, busy func(string) bool, moving func(string) bool, now time.Time, serverIDs []string) int {
	adopted := 0
	for _, id := range serverIDs {
		if busy(id) || moving(id) {
			continue
		}
		onNode, err := router.ListBackups(ctx, id)
		if err != nil {
			log.Printf("adopt: list %q: %v", id, err)
			continue
		}
		known, err := bs.ListBackups(ctx, id)
		if err != nil {
			log.Printf("adopt: db list %q: %v", id, err)
			continue
		}
		have := make(map[string]struct{}, len(known))
		for _, b := range known {
			have[b.ID] = struct{}{}
		}
		for _, m := range onNode {
			if _, ok := have[m.ID]; ok {
				continue
			}
			created := time.Unix(m.CreatedAtUnix, 0)
			row := backup.Backup{
				ID:        m.ID,
				ServerID:  id,
				CreatedAt: created,
				SizeBytes: m.SizeBytes,
				Path:      m.Path,
				Kind:      backup.KindAdopted,
			}
			labelled := backup.IsSnapshotLabel(created)
			if m.Kind == backup.KindPreop || labelled {
				// A safety snapshot whose row was lost: its operation failed at
				// the insert, or the process died between the two. It is adopted
				// as what it is — a snapshot outside rotation — not as a
				// Recovered backup (ADR-0102 §6, R-N4 B6). The node says so by
				// kind while it remembers the archive, with its real time; a disk
				// scan knows it only by the label (backup.SnapshotMtime), which
				// stands where its time was — then it is dated when found, not
				// 1970. Either way it is kept 72 hours from when it was found, by
				// this process's clock — the one the janitor compares against: a
				// snapshot found late (a node away, a server long busy) would
				// otherwise be recorded already expired and deleted in the same
				// pass, archive and all, before its owner ever saw it.
				if labelled {
					row.CreatedAt = now
				}
				exp := now.Add(backup.PreopTTL)
				row.Kind, row.ExpiresAt = backup.KindPreop, &exp
			}
			// The age gate reads the archive's time: a labelled one reads 1970
			// and passes at once. For it, the busy check below is what keeps
			// adoption off a snapshot whose operation is still between its
			// archive and its row (that operation holds the guard from before
			// the snapshot to after the insert).
			if now.Sub(created) < adoptMinAge {
				continue // may still be being written
			}
			if busy(id) {
				break // an operation started since the check above: next pass
			}
			if err := bs.InsertBackup(ctx, row); err != nil {
				log.Printf("adopt: insert %q/%q: %v", id, m.ID, err)
				continue
			}
			log.Printf("adopt: recorded orphaned backup %q for %q (%d bytes)", m.ID, id, m.SizeBytes)
			adopted++
		}
	}
	return adopted
}
