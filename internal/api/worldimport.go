package api

import (
	"context"
	"errors"
	"log"
	"os"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
	"mchost/internal/serverprops"
	"mchost/internal/store"
)

// ImportedWorlds reports what a world import left in the server's data root,
// and whether the import had to change the active world to make it bootable.
//
// It exists because an archive extracts verbatim: the world folder inside it
// carries whatever name the person who packed it chose, while the server boots
// the folder named by level-name. When those disagree the imported world is
// inert — the server generates a brand new one next to it — and every layer
// above (panel, support) needs to say which of the two actually happened.
type ImportedWorlds struct {
	// Activated is the world this import made active, "" when nothing changed.
	Activated string `json:"activated,omitempty"`
	// Found is every world the archive left at the data root.
	Found []string `json:"found"`
	// Active is the world the server will boot on its next start.
	Active string `json:"active"`
}

// WorldImportStoppedFirstText is the world-import route's one answer for a
// server that is not stopped: the route's own state checks, the import's check
// under the lock and the refusal of the agent that holds the server state the
// same fact in the same words.
const WorldImportStoppedFirstText = "stop the server before importing a world"

// worldImportSnapshotFailedText is the answer, and the activity-log line, when
// the snapshot an import takes first fails: nothing was replaced.
const worldImportSnapshotFailedText = "could not take the safety snapshot of the current files before importing. Nothing was replaced; import the world again"

// worldImportStillRunningText is the answer when an import outlives the
// handoff wait: its snapshot of a large server can take minutes.
const worldImportStillRunningText = "world import still running; the server will be usable once it finishes"

// worldImportGoneText is the answer when the node no longer holds the upload
// the route staged there, or the server moved to another node during the
// upload — nothing was replaced.
const worldImportGoneText = "the uploaded archive is no longer on the server's node. Nothing was replaced; import the world again"

// worldImportRowUnreadText is the answer when the server's row cannot be read
// to check it: nothing was replaced, and the upload is dropped.
const worldImportRowUnreadText = "couldn't check the server right now. Nothing was replaced; import the world again"

// worldImportSwapIncompleteText is the answer when the node started removing
// the server's old files but could not put the imported ones in their place:
// some or all of the old files may be gone. The snapshot holds them — unless
// the server had no files to save, which is why it says "if".
const worldImportSwapIncompleteText = "the imported files could not be put in place, and the server's old files may be gone. Restore the “Before world import” backup on the Backups tab if the import took one, then import again"

// WorldImportPreflight is the world-import route's check before it reads the
// upload (R-N4 B7b, ADR-0102 §5): the snapshot the import takes of the
// server's files must fit in its backup space, or the import is refused now,
// with the numbers — not after an upload of up to 512 MB. The route holds the
// server's guard, so no backup changes the numbers before the snapshot.
func (s *Service) WorldImportPreflight(ctx context.Context, srv store.Server) error {
	if !s.takesSnapshots() {
		return nil
	}
	return s.checkSnapshotBudget(ctx, srv, "importing a world")
}

// CommitWorldImport is the second phase of a world import (R-N4 B7b,
// ADR-0102): the world-import route has staged the archive on node, beside the
// server's data dir (router.StageWorldImport), validated by that extraction.
// Now it runs like a restore — detached from the request, under the lifecycle
// lock: the server must still be stopped and still on node, its current files
// are snapshotted ("Before world import", 72 hours), the staged files are
// swapped in, and the world they brought is made active when the server would
// not boot it. release lets go of what the route claimed before the upload —
// the server's guard, the account's import slot — and is called when the
// import ends. Staged files an import leaves unused — refused, failed, its
// snapshot not taken — are discarded on node.
//
// The answer is the import report; an import that outlives the handoff wait
// answers DeadlineExceeded, and its outcome is in the activity log
// ("world.import", "world.import_refused" / "_failed" / "_without_snapshot").
func (s *Service) CommitWorldImport(ctx context.Context, release func(), srv store.Server, node string) (ImportedWorlds, error) {
	discard := func(ctx context.Context) {
		if err := s.router.DiscardWorldImport(ctx, node, srv.ID); err != nil {
			log.Printf("world import %s: discard the staged files on %s: %v", srv.ID, node, err)
		}
	}
	// The row as it is now, after the upload — minutes after the route's own
	// check. A server a player's join woke meanwhile, one deleted (or made
	// again under its name), one moved off the node the upload landed on, is
	// answered at once: waiting for the lock would only wait out a boot, and
	// "started" would announce a snapshot that never begins (B7b review, I1).
	// The check under the lock stays the authority.
	// Read past a caller that went away: the upload is on the node, and the
	// import goes on detached from the request like the rest of it.
	if refusal := s.importRefusal(context.WithoutCancel(ctx), srv, node); refusal != nil {
		log.Printf("world import %s: refused after the upload: %v; dropping the staged files on %s", srv.ID, refusal, node)
		// The answer first; the staged files are dropped behind it, the guard
		// and the slot held until they are. On an agent the discard waits for
		// the server's lock, which a boot holds through its readiness loop —
		// minutes (B7b delta review, I-A).
		go func() {
			defer release()
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
			defer cancel()
			discard(dctx)
		}()
		return ImportedWorlds{}, refusal
	}
	var imported ImportedWorlds
	// keepStaged: a swap that removed the old files but could not put the
	// staged ones in their place leaves them for recovery.
	keepStaged := false
	err := s.runAfterSnapshot(ctx, release, snapshotOp{
		serverID: srv.ID,
		// The route's context carries no caller: the panel authorized the
		// upload, and the rows belong to the server's account.
		accountID:      srv.AccountID,
		reason:         backup.ReasonWorldImport,
		audit:          "world.import",
		auditDetail:    func() string { return imported.Active },
		snapshotFailed: worldImportSnapshotFailedText,
		stillRunning:   worldImportStillRunningText,
		check: func(ctx context.Context) error {
			return s.importRefusal(ctx, srv, node)
		},
		change: func(ctx context.Context) error {
			if err := s.router.CommitWorldImport(ctx, node, srv.ID); err != nil {
				log.Printf("world import %s: commit on %s: %v", srv.ID, node, err)
				if errors.Is(err, backup.ErrSwapIncomplete) || status.Code(err) == codes.DataLoss {
					keepStaged = true
				}
				return worldImportCommitErr(err)
			}
			// The row as it is now: a Settings save made during the upload
			// and the snapshot must survive the activation.
			cur, ok := s.cache.GetServer(ctx, srv.ID)
			if !ok {
				cur = srv
			}
			res, aerr := s.ActivateImportedWorld(ctx, cur)
			if aerr != nil {
				// The files are in; failing now would tell the owner to upload
				// again for nothing. Report what could be determined.
				log.Printf("world import %s: activate imported world: %v", srv.ID, aerr)
			}
			imported = res
			return nil
		},
		abandon: func(ctx context.Context) {
			if keepStaged {
				log.Printf("world import %s: the swap on %s stopped half-way; its staged files are kept for recovery", srv.ID, node)
				return
			}
			discard(ctx)
		},
	})
	if err != nil {
		// imported may still be written by an import past the handoff.
		return ImportedWorlds{}, err
	}
	return imported, nil
}

// importRefusal is the world import's check of the server's row after the
// upload — before its answer, and again under the lock: the row must be
// readable, the server the upload was for (not deleted, not made again under
// its name), stopped, and still on the node the upload was staged on. A
// server that is gone or replaced is refused as notTheServer: the activity
// log it would be written to is not the uploader's.
func (s *Service) importRefusal(ctx context.Context, srv store.Server, node string) error {
	cur, found, err := s.importRow(ctx, srv.ID)
	switch {
	case err != nil:
		log.Printf("world import %s: read the server: %v", srv.ID, err)
		return status.Error(codes.Unavailable, worldImportRowUnreadText)
	case !found, replacedServer(cur, srv):
		return notTheServer{status.Error(codes.NotFound, "server not found")}
	case liveState(cur.State):
		// A player's join may have woken it during the upload.
		return status.Error(codes.FailedPrecondition, WorldImportStoppedFirstText)
	case cur.NodeID != node:
		return status.Error(codes.FailedPrecondition, worldImportGoneText)
	}
	return nil
}

// importRow reads the server's row, telling an absent row from a failed read
// — the cache folds every error into "absent", and a database hiccup must not
// be taken for a deleted server. The name store is the store itself; a
// service without one (tests) reads through the cache.
func (s *Service) importRow(ctx context.Context, id string) (store.Server, bool, error) {
	if s.names != nil {
		return s.names.FindServer(ctx, id)
	}
	srv, ok := s.cache.GetServer(ctx, id)
	return srv, ok, nil
}

// replacedServer reports whether cur is not the server the upload was for:
// the route authorized the upload for srv, and a server deleted during it
// frees its name for anyone — the id alone does not tell the two apart (B7b
// delta review, I-B).
func replacedServer(cur, srv store.Server) bool {
	return cur.AccountID != srv.AccountID || !cur.CreatedAt.Equal(srv.CreatedAt)
}

// worldImportCommitErr is the answer for a commit the node refused or failed.
func worldImportCommitErr(err error) error {
	switch {
	case errors.Is(err, lifecycle.ErrServerMoving):
		return status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingBusyText)
	case errors.Is(err, backup.ErrNoStagedImport), errors.Is(err, cluster.ErrStagedElsewhere):
		return status.Error(codes.FailedPrecondition, worldImportGoneText)
	case errors.Is(err, backup.ErrSwapIncomplete):
		return status.Error(codes.Internal, worldImportSwapIncompleteText)
	}
	switch status.Code(err) {
	case codes.DataLoss:
		// The agent's backup.ErrSwapIncomplete.
		return status.Error(codes.Internal, worldImportSwapIncompleteText)
	case codes.FailedPrecondition:
		// The agent refused the swap: the container runs (bak-01).
		return status.Error(codes.FailedPrecondition, WorldImportStoppedFirstText)
	case codes.NotFound:
		return status.Error(codes.FailedPrecondition, worldImportGoneText)
	case codes.Unavailable:
		return status.Error(codes.Unavailable, "node unavailable")
	}
	return status.Error(codes.Internal, "internal error")
}

// worldDirs returns the data-root directories that really hold a level.dat.
// Unlike listWorlds it grants the configured active world no exemption: a
// leftover empty world/ directory must NOT count as a world here, or it would
// mask the world the archive actually brought.
// keep names the configured active world, which is never folded away.
func (s *Service) worldDirs(ctx context.Context, id, keep string) ([]string, error) {
	entries, err := s.router.ListFiles(ctx, id, "")
	if err != nil {
		// A data root that doesn't exist yet → no worlds, not an error.
		if errors.Is(err, os.ErrNotExist) || status.Code(err) == codes.NotFound {
			return nil, nil
		}
		return nil, err
	}
	isWorld := make(map[string]bool, len(entries))
	var found []string
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		if _, ok := s.readLevelDat(ctx, id, e.Name); ok {
			isWorld[e.Name] = true
			found = append(found, e.Name)
		}
	}
	// Same folding as listWorlds: an ordinary single-world archive carries the
	// nether and the end as siblings, and counting them separately would make
	// it look ambiguous.
	return foldDimensions(found, isWorld, keep), nil
}

// ActivateImportedWorld inspects srv's data root right after an archive import
// and, when the archive brought exactly one world that the server would not
// boot, points level-name at it.
//
// The caller (CommitWorldImport's change) already holds the server lock, and
// the world-import route did the authorization, so this method takes neither:
// it must not be wired to an RPC. The import's activity-log line is the
// caller's, and names the world the server boots.
func (s *Service) ActivateImportedWorld(ctx context.Context, srv store.Server) (ImportedWorlds, error) {
	out := ImportedWorlds{Active: activeWorld(srv)}
	names, err := s.worldDirs(ctx, srv.ID, out.Active)
	if err != nil {
		return out, err
	}
	out.Found = names
	// The server already boots one of the imported worlds — the archive
	// agreed with level-name, so there is nothing to fix and nothing to claim.
	for _, n := range names {
		if n == out.Active {
			return out, nil
		}
	}
	if len(names) != 1 {
		return out, nil
	}
	name := names[0]
	// level-name reaches the container as the LEVEL env var and itzg writes it
	// into server.properties, so a name that file cannot carry (newline, over
	// the 64-char cap) must not be written even though the directory exists.
	// The owner can still reach the world through Files; we simply report it
	// as found and change nothing.
	if err := validWorldName(name); err != nil {
		return out, nil
	}
	if err := serverprops.Validate(map[string]string{"level-name": name}); err != nil {
		return out, nil
	}

	// Only level-name is written. srv is the row the handler read before the
	// archive streamed in, possibly minutes ago, and a Settings save made in
	// between does not wait for the handler's lock: writing srv's map and idle
	// timeout back would undo it (2026-09-23 review of B08, I1).
	if _, err := s.cache.PatchServerProperties(ctx, srv.ID, map[string]string{"level-name": name}, nil, nil); err != nil {
		log.Printf("ActivateImportedWorld %q: persist level-name %q: %v", srv.ID, name, err)
		return out, err
	}
	out.Activated, out.Active = name, name
	return out, nil
}
