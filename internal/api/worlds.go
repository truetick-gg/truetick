package api

import (
	"context"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/files"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/levelnbt"
	"mchost/internal/store"
)

// activeWorld returns the active world name from server properties, defaulting to "world".
func activeWorld(srv store.Server) string {
	if name, ok := srv.Properties["level-name"]; ok && name != "" {
		return name
	}
	return "world"
}

// validWorldName checks that name is a plain single folder segment (no slashes,
// not "." or "..") and passes files.CleanRel. Returns InvalidArgument on failure.
func validWorldName(name string) error {
	if name == "" {
		return status.Error(codes.InvalidArgument, "world name must not be empty")
	}
	if strings.ContainsAny(name, `/\`) {
		return status.Error(codes.InvalidArgument, "world name must be a single folder segment (no slashes)")
	}
	if name == "." || name == ".." {
		return status.Error(codes.InvalidArgument, "world name must not be . or ..")
	}
	if _, err := files.CleanRel(name); err != nil {
		if errors.Is(err, files.ErrInvalidPath) {
			return status.Error(codes.InvalidArgument, "invalid world name")
		}
		return status.Error(codes.InvalidArgument, "invalid world name")
	}
	return nil
}

// readLevelDat returns the world's level.dat contents. ok=false on any error
// (robust: a transient read failure must not interrupt the listing).
func (s *Service) readLevelDat(ctx context.Context, id, name string) ([]byte, bool) {
	b, _, err := s.router.ReadFile(ctx, id, name+"/level.dat")
	if err != nil {
		return nil, false
	}
	return b, true
}

// isWorldDir keeps its old meaning for callers that only ask "is this a world".
func (s *Service) isWorldDir(ctx context.Context, id, name string) bool {
	_, ok := s.readLevelDat(ctx, id, name)
	return ok
}

// listWorlds is the shared helper that builds the world list for a server's
// data directory. Used by ListServerWorlds and DeleteServerWorld.
//
// It also reports what the server will actually boot: ActiveName, and
// ActiveMissing when no directory of that name exists at the data root. That
// second field is the whole point of the honesty pass — a level-name pointing
// at nothing loads nothing, the server generates a fresh empty world, and
// until now the panel said nothing at all (lindensmp 2026-08-26: level-name
// "Spawnss3" against a directory named "SpawnSS3").
func (s *Service) listWorlds(ctx context.Context, srv store.Server) (*pb.ServerWorldList, error) {
	active := activeWorld(srv)
	entries, err := s.router.ListFiles(ctx, srv.ID, "")
	if err != nil {
		// A fresh server whose data dir doesn't exist yet → treat as empty. Not
		// "missing" either: nothing has been provisioned to be missing yet.
		if errors.Is(err, os.ErrNotExist) || status.Code(err) == codes.NotFound {
			return &pb.ServerWorldList{ActiveName: active}, nil
		}
		log.Printf("listWorlds %q: ListFiles: %v", srv.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	// First pass: a directory is a world if it holds a level.dat — or if it is the
	// configured active world, whose level.dat may not be flushed to disk yet on a
	// freshly started server (without this the active world vanishes from the list
	// until the first save). We read the level.dat here (not just probe for it)
	// because the second pass needs its bytes to report the real hardcore flag.
	names := make([]string, 0, len(entries))
	isWorld := make(map[string]bool, len(entries))
	levels := make(map[string][]byte, len(entries))
	activeOnDisk := false
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		if e.Name == active {
			// Keyed on the DIRECTORY, not on level.dat: a server that started
			// moments ago has the directory and no level.dat yet, and warning
			// there would cry wolf on every fresh server.
			activeOnDisk = true
		}
		b, ok := s.readLevelDat(ctx, srv.ID, e.Name)
		if e.Name == active || ok {
			isWorld[e.Name] = true
			levels[e.Name] = b
			names = append(names, e.Name)
		}
	}

	// Second pass: fold Bukkit dimension folders into their base world, then
	// report the real hardcore flag from each surviving world's level.dat.
	var worlds []*pb.ServerWorld
	for _, name := range foldDimensions(names, isWorld, active) {
		hardcore := false
		if b := levels[name]; b != nil {
			// Ошибка парсинга (чужой формат, обрезанный файл) — честный false,
			// а не отказ всего списка: панель показывает то, что смогла прочесть.
			if on, found, err := levelnbt.Hardcore(b); err == nil && found {
				hardcore = on
			}
		}
		worlds = append(worlds, &pb.ServerWorld{
			Name:     name,
			Active:   name == active,
			Hardcore: hardcore,
			Path:     name,
		})
	}
	worlds = append(worlds, s.savesWorlds(ctx, srv.ID, isWorld)...)

	return &pb.ServerWorldList{
		Worlds:     worlds,
		ActiveName: active,
		// Only a claim when there is something to contrast it with. A server
		// provisioned but never started has no world at all — level-name points
		// at nothing, and nothing is wrong. Warning there would fire on every
		// new server and train owners to ignore the one warning that matters.
		ActiveMissing: !activeOnDisk && len(worlds) > 0,
	}, nil
}

// foldDimensions drops the Bukkit dimension folders (<base>_nether,
// <base>_the_end) whose base world is also present: they are the same logical
// world's nether/end, not separately manageable worlds. keep — the configured
// active world — is never folded away, so a server deliberately booting a
// dimension folder still sees it.
func foldDimensions(names []string, isWorld map[string]bool, keep string) []string {
	var out []string
	for _, name := range names {
		if name != keep {
			if base, ok := dimensionBase(name); ok && isWorld[base] {
				continue
			}
		}
		out = append(out, name)
	}
	return out
}

// savesWorlds lists the worlds sitting one level down, under saves/.
//
// That is where a modpack's map arrives: saves/ is the CLIENT-side layout of a
// pack's overrides, and itzg copies overrides verbatim, so a pack built around
// a map leaves it at saves/<name>/ (essenceevents 2026-08-25). A server never
// boots from there — the map was invisible in the panel and inert on disk at
// the same time, which is how its owner spent an evening deleting world/ by
// hand.
//
// Only saves/ is scanned, deliberately: walking every top-level directory
// would multiply per-entry level.dat reads across mods/, config/, plugins/ and
// libraries/ — over an mTLS hop to the owning node, on every page open — to
// look for a layout no tool produces. A missing or unreadable saves/ is not an
// error, it is the normal case.
func (s *Service) savesWorlds(ctx context.Context, id string, atRoot map[string]bool) []*pb.ServerWorld {
	entries, err := s.router.ListFiles(ctx, id, "saves")
	if err != nil {
		return nil
	}
	isWorld := make(map[string]bool, len(entries))
	var found []string
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		if _, ok := s.readLevelDat(ctx, id, "saves/"+e.Name); ok {
			isWorld[e.Name] = true
			found = append(found, e.Name)
		}
	}
	// A pack can ship the nether and the end beside the overworld here too.
	// Nothing under saves/ can be the active world, so nothing is kept from
	// folding.
	var out []*pb.ServerWorld
	for _, name := range foldDimensions(found, isWorld, "") {
		// A world of that name already at the root SHADOWS this one: Set active
		// would use the root copy (promotion refuses to rename onto an occupied
		// name), so a second row would carry a button identical to the one
		// above it. That is the state a pack reinstall leaves behind after its
		// map has been imported or promoted once — measured on essenceevents in
		// prod, 2026-08-27, where the panel showed one name twice.
		if atRoot[name] {
			continue
		}
		out = append(out, &pb.ServerWorld{
			Name: name,
			Path: "saves/" + name,
		})
	}
	return out
}

// dimensionBase reports whether name is a Bukkit dimension folder
// (<base>_nether or <base>_the_end) and returns the base world name.
func dimensionBase(name string) (string, bool) {
	for _, suffix := range []string{"_nether", "_the_end"} {
		if base, ok := strings.CutSuffix(name, suffix); ok && base != "" {
			return base, true
		}
	}
	return "", false
}

// ListServerWorlds lists the world directories detected in the server's data
// directory (directories containing a level.dat file). Requires server ownership
// (any member role). Returns an empty list for a fresh/never-started server.
func (s *Service) ListServerWorlds(ctx context.Context, r *pb.ListServerWorldsRequest) (*pb.ServerWorldList, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}

	return s.listWorlds(ctx, srv)
}

// SetActiveWorld changes the active world (level-name property). Owner-only.
// The server does NOT need to be stopped — the change takes effect on next start.
// Never wakes the server.
func (s *Service) SetActiveWorld(ctx context.Context, r *pb.SetActiveWorldRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
		return nil, err
	}
	if err := validWorldName(r.Name); err != nil {
		return nil, err
	}
	// Early, before any promotion out of saves/: patchProperties checks it
	// again where it counts.
	if err := s.worldSwitchRefusal(r.Id, r.Name); err != nil {
		return nil, err
	}
	// A world the server can boot has to sit at the data root. When the only
	// copy is the one a modpack shipped under saves/, promote it first: same
	// filesystem, so this is a rename, not a copy of the whole world. The root
	// copy always wins — if both exist we activate the root one and leave
	// saves/ untouched rather than renaming onto an occupied name.
	if !s.isWorldDir(ctx, r.Id, r.Name) {
		if !s.isWorldDir(ctx, r.Id, "saves/"+r.Name) {
			return nil, status.Error(codes.InvalidArgument, "no such world")
		}
		// Move the WHOLE world. Only the overworld used to be promoted, so an
		// activated world arrived without its nether and end: they stayed under
		// saves/, invisible to the listing, and the server generated fresh empty
		// dimensions on the next start — the overworld survives, everything the
		// players built through a portal looks gone (audit 2026-08-27).
		//
		// The overworld goes FIRST: it is the one whose absence means "not
		// promoted", so a failure part-way leaves a state the next attempt can
		// still finish. A dimension that is not in saves/ is simply skipped —
		// worlds without a nether are normal.
		for _, dir := range levelnbt.WorldDirs(r.Name) {
			if dir != r.Name && !s.isWorldDir(ctx, r.Id, "saves/"+dir) {
				continue
			}
			if err := s.router.RenamePath(ctx, r.Id, "saves/"+dir, dir); err != nil {
				// level-name stays put: pointing it at a world that never reached
				// the data root would generate an empty one on the next start.
				log.Printf("SetActiveWorld %q: promote %q out of saves: %v", r.Id, dir, err)
				return nil, status.Error(codes.Internal, "could not move the world out of saves/")
			}
		}
	}

	// Only level-name is written: the rest of the map and the idle timeout stay
	// as the row holds them, so a Settings save made after srv was read is not
	// put back to its old values (2026-09-23 review of B08, I1).
	updated, err := s.patchProperties(ctx, r.Id, map[string]string{"level-name": r.Name}, nil, nil)
	if _, isStatus := status.FromError(err); err != nil && isStatus {
		return nil, err // the world-change refusal
	}
	if err != nil {
		return nil, propertiesWriteErr("SetActiveWorld", r.Id, err)
	}
	s.recordAudit(ctx, r.Id, "world.set_active", r.Name)
	return s.toPB(ctx, updated), nil
}

// deleteWorldStoppedFirstText is the refusal for deleting a world of a server
// that is not fully stopped — the early check before the guard and the one
// under the lock say the same.
const deleteWorldStoppedFirstText = "stop the server before deleting a world"

// deleteWorldSnapshotFailedText is the answer — and the activity-log line —
// when the safety snapshot before a world deletion fails: nothing is deleted.
const deleteWorldSnapshotFailedText = "could not take the safety snapshot of the current files before deleting the world. Nothing was deleted; try again"

// deleteWorldStillRunningText is the answer when a world deletion outlives the
// handoff wait.
const deleteWorldStillRunningText = "world deletion still running; the world leaves the list when it finishes"

// deletableWorld refuses a world DeleteServerWorld must not delete: a bad
// name, the active world, a world that is not there. The early answer and the
// check under the lock are the same.
func (s *Service) deletableWorld(ctx context.Context, srv store.Server, name string) error {
	if err := validWorldName(name); err != nil {
		return err
	}
	if err := activeWorldDeletionErr(srv, name); err != nil {
		return err
	}
	if !s.isWorldDir(ctx, srv.ID, name) {
		return status.Error(codes.NotFound, "no such world")
	}
	return nil
}

// worldDeletionTargets are the directories deleting world name removes: the
// whole world — its nether and end with it — unless name is itself one
// dimension. The listing folds <name>_nether and <name>_the_end into their
// overworld, so "Delete smp" reads as "delete this world" — but only the base
// name used to be removed, and once the overworld was gone the folding
// stopped applying: the two dimensions reappeared as separate "worlds" the
// owner never made, still holding bytes against their quota (audit
// 2026-08-27). A dimension deleted on its own (already orphaned) removes just
// itself.
func worldDeletionTargets(name string) []string {
	if _, isDimension := levelnbt.DimensionBase(name); isDimension {
		return []string{name}
	}
	return levelnbt.WorldDirs(name)
}

// activeWorldDeletionErr refuses deleting world name when that would remove
// the directory the server boots — level-name — the world itself or one of
// the dimensions deleted with it.
func activeWorldDeletionErr(srv store.Server, name string) error {
	active := activeWorld(srv)
	if active == name {
		return status.Error(codes.FailedPrecondition, "cannot delete the active world")
	}
	if slices.Contains(worldDeletionTargets(name), active) {
		return status.Errorf(codes.FailedPrecondition, "cannot delete %q: %q, deleted with it, is the active world", name, active)
	}
	return nil
}

// worldChange is a running world change that holds the server's choice of
// world: a reset of world — the node resets whatever world is active when it
// deletes — or the deletion of world.
type worldChange struct {
	reset bool
	world string // the world being reset or deleted
}

// The refusals to change the active world — by Set active or a level-name in
// Settings — while a world change holds it.
const (
	worldResetRunningText = "a world reset is running. Switch worlds after it finishes"
	worldBeingDeletedText = "that world is being deleted, so it cannot become the active world"
)

// markWorldChange records c on serverID from the change's claim of the guard
// to its end, for Set active and Settings to refuse what would redirect it:
// neither holds the guard or the lifecycle lock, and the snapshot before the
// change can take minutes (B7a reviews). unmark is safe to call twice, and
// removes only this mark — the guard allows one world change per server at a
// time. The mark is stored under worldChangeMu, the lock every level-name
// write checks it under (patchProperties).
func (s *Service) markWorldChange(serverID string, c worldChange) (unmark func()) {
	s.worldChangeMu.Lock()
	s.worldChanges.Store(serverID, c)
	s.worldChangeMu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { s.worldChanges.CompareAndDelete(serverID, c) }) }
}

// worldSwitchRefusal is the refusal to make name the active world of
// serverID while a world change holds its choice of world; nil when none
// does or this one is not in its way.
func (s *Service) worldSwitchRefusal(serverID, name string) error {
	v, ok := s.worldChanges.Load(serverID)
	if !ok {
		return nil
	}
	switch c := v.(worldChange); {
	case c.reset && name != c.world:
		return status.Error(codes.FailedPrecondition, worldResetRunningText)
	case !c.reset && slices.Contains(worldDeletionTargets(c.world), name):
		return status.Error(codes.FailedPrecondition, worldBeingDeletedText)
	}
	return nil
}

// patchProperties writes a properties patch. One that sets level-name — the
// active world — is checked against the world-change marks under
// worldChangeMu, the lock markWorldChange stores under: the write lands
// either before the mark, where the change's own re-read before it deletes
// sees it, or after, where it is refused here (B7a delta review, M1).
func (s *Service) patchProperties(ctx context.Context, serverID string, set map[string]string, clear []string, idle *int) (store.Server, error) {
	lvl, switches := set["level-name"]
	if !switches {
		return s.cache.PatchServerProperties(ctx, serverID, set, clear, idle)
	}
	s.worldChangeMu.Lock()
	defer s.worldChangeMu.Unlock()
	if err := s.worldSwitchRefusal(serverID, lvl); err != nil {
		return store.Server{}, err
	}
	return s.cache.PatchServerProperties(ctx, serverID, set, clear, idle)
}

// DeleteServerWorld deletes a non-active world directory. Owner-only. The server
// must be stopped (mirrors ResetServerWorld). Returns the refreshed world list.
//
// Since R-N4 B7 it runs like a restore (runAfterSnapshot): the server's files
// are snapshotted first — "Before world deletion", 72 hours — so the deletion
// can be undone. A deletion that outlives the handoff answers "still running"
// and returns no list; the panel lists the worlds again later.
func (s *Service) DeleteServerWorld(ctx context.Context, r *pb.DeleteServerWorldRequest) (*pb.ServerWorldList, error) {
	releaseGuard, err := s.claimDestructiveOp(ctx, r.Id, destructiveOp{minRole: "owner", stoppedFirst: deleteWorldStoppedFirstText})
	if err != nil {
		return nil, err
	}
	unmark := s.markWorldChange(r.Id, worldChange{world: r.Name})
	release := func() { unmark(); releaseGuard() }
	// Early answers, before the answer "started" and before a full-size
	// snapshot is taken for nothing: a world that may not be deleted, a
	// snapshot that would not fit.
	srv, err := s.ownServer(ctx, r.Id)
	if err == nil {
		err = s.deletableWorld(ctx, srv, r.Name)
	}
	if err == nil && s.takesSnapshots() {
		err = s.checkSnapshotBudget(ctx, srv, "deleting a world")
	}
	if err != nil {
		release()
		return nil, err
	}
	err = s.runAfterSnapshot(ctx, release, snapshotOp{
		serverID:       r.Id,
		reason:         backup.ReasonWorldDeletion,
		audit:          "world.delete",
		auditDetail:    func() string { return r.Name },
		snapshotFailed: deleteWorldSnapshotFailedText,
		stillRunning:   deleteWorldStillRunningText,
		check: func(ctx context.Context) error {
			var err error
			srv, err = s.ownServer(ctx, r.Id)
			if err != nil {
				return err
			}
			if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
				return err
			}
			// Reject while the server is live.
			if liveState(srv.State) {
				return status.Error(codes.FailedPrecondition, deleteWorldStoppedFirstText)
			}
			return s.deletableWorld(ctx, srv, r.Name)
		},
		change: func(ctx context.Context) error {
			// Read again, right before deleting: Set active and a level-name
			// in Settings hold neither the guard nor this lock, and a write
			// that began before the mark can land during the snapshot (B7a
			// reviews — markWorldChange refuses the rest).
			fresh, err := s.ownServer(ctx, r.Id)
			if err != nil {
				return err
			}
			if err := activeWorldDeletionErr(fresh, r.Name); err != nil {
				return err
			}
			for _, dir := range worldDeletionTargets(r.Name) {
				if err := s.router.DeleteFile(ctx, r.Id, dir); err != nil {
					log.Printf("DeleteServerWorld %q %q: %v", r.Id, dir, err)
					return status.Error(codes.Internal, "internal error")
				}
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	// Listed after the deletion is done and logged: a listing that fails now
	// must not turn a finished deletion into a failed one in the activity log
	// (B7a review, M1) — nor in the answer (delta review, M2).
	srv, err = s.ownServer(ctx, r.Id)
	var list *pb.ServerWorldList
	if err == nil {
		list, err = s.listWorlds(ctx, srv)
	}
	if err != nil {
		log.Printf("DeleteServerWorld %q: deleted %q, listing after: %v", r.Id, r.Name, err)
		return nil, status.Error(codes.Unavailable, worldDeletedListFailedText)
	}
	return list, nil
}

// worldDeletedListFailedText is the answer when the world was deleted — and
// logged — but the worlds could not be listed after.
const worldDeletedListFailedText = "the world was deleted, but the list could not be loaded. Reload the page"
