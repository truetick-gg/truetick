// Package backup snapshots a server's data dir to a tar.gz and restores it.
package backup

import (
	"archive/tar"
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mchost/internal/files"
)

var ErrNotFound = errors.New("backup not found")

// ErrNoData is CreateFile's answer for a server that has no data directory
// at all — nothing to archive. A restore's safety snapshot then has nothing to
// save, and the restore goes ahead without one (api.RestoreBackup): refusing
// it would leave a server whose files are gone with no way back to a backup.
// Across the cluster RPC it travels as FailedPrecondition with exactly this
// text (clustersvc.NodeServer.CreateBackup; api.snapshotHasNoData matches both).
var ErrNoData = errors.New("the server has no data directory to back up")

// ErrTooLarge is returned when an imported archive's decompressed size exceeds
// the Manager's extract cap (zip-bomb defense for user-supplied archives).
var ErrTooLarge = errors.New("archive exceeds decompressed size limit")

// ErrNoStagedImport is CommitStaged's answer for a server with no staged
// import to commit: none was staged on this node, or it was discarded (R-N4
// B7b). Nothing is changed.
var ErrNoStagedImport = errors.New("no staged world import")

// ErrSwapIncomplete is CommitStaged's answer when removing the old data
// directory failed part-way, or it was removed and the staged files could not
// be moved into its place: some or all of /data is gone, and the staged files
// — the import — are still beside it. They are left there; a caller holding a
// snapshot of the old files points the owner at it (R-N4 B7b review, M6).
var ErrSwapIncomplete = errors.New("the old files were removed, all or in part, but the new ones could not be moved into place")

// ErrBadArchive marks client-attributable archive errors: unsupported format,
// corrupt compression/headers, jail-escaping paths, or unsupported entry types
// (symlinks etc.). Callers use errors.Is(err, ErrBadArchive) to map these to
// HTTP 400 while keeping host-side failures (disk I/O) as 500.
var ErrBadArchive = errors.New("bad archive")

// ErrPathConflict marks an ordinary merge collision: the archive needs a
// directory at a name the destination already holds as a plain file. Nothing
// is corrupt, oversized, or malicious — the owner just has to move or delete
// that one file — which is exactly why it gets its own sentinel instead of
// being folded into ErrBadArchive, whose customer-facing text says "corrupt …
// or isn't a zip, tar.gz or tar". Before this it carried no sentinel at all and
// fell through every mapping to a flat "internal error" (whole-branch review,
// 2026-09-07) — the same lie class Task 5 had just removed from this path.
//
// Only ExtractArchive can produce it: ImportArchive extracts into a staging
// directory this package just created and emptied, so nothing is there to
// collide with.
var ErrPathConflict = errors.New("path conflict")

// defaultExtractCap bounds the total decompressed bytes of a user-imported
// archive (2 GiB). Our own backups (Restore) are exempt — see untargz.
const defaultExtractCap = 2 << 30

// defaultMaxEntries bounds the number of entries in a user-imported archive. An
// archive can stay under the byte cap yet carry millions of tiny/empty entries —
// an inode-exhaustion bomb on the shared data volume (cross-tenant, M-9). A real
// world is well under this (region files + mods + configs). 0 = unlimited
// (trusted Restore path).
const defaultMaxEntries = 200_000

// DefaultExtractCap and DefaultMaxEntries are the exported forms of the same
// ceilings, for RPC callers (internal/api's ExtractArchive) that pass a value
// down rather than relying on the Manager's own clamp. Aliases, not separate
// constants — the ceiling belongs to the Manager (see ExtractArchive's doc
// comment), and a second numeric literal here would be one more place that
// could drift from it.
const (
	DefaultExtractCap = defaultExtractCap
	DefaultMaxEntries = defaultMaxEntries
)

// nodeExtractCap / nodeMaxEntries bound ImportNodeArchive: a data-dir archive
// one of OUR OWN nodes produced from a live /data during a server move. They
// are deliberately unlimited, exactly like Restore's untargz — same provenance,
// same trust. The zip-bomb reasoning behind defaultExtractCap does not apply:
// nothing here was supplied by a customer, the tree already existed on the
// source node under that server's disk quota, and the compressed stream is
// already ceilinged by the receiving node's spool (clustersvc.nodeTransferCap,
// 20 GiB). A disk-full extraction is still safe — importArchive stages and only
// then swaps, so the live /data survives it.
//
// Until 2026-09-20 the move path used the UPLOAD caps instead, which made any
// server over 2 GiB unmovable: MigrateServer streamed the whole archive and
// then failed with ErrTooLarge (maple, 4828 MB, eu-2 -> eu-5). Both owner
// buttons — change region and move-to-a-node-with-room — ride the same path.
const (
	nodeExtractCap = int64(math.MaxInt64)
	nodeMaxEntries = 0
)

type Backup struct {
	ID, ServerID string
	CreatedAt    time.Time
	SizeBytes    int64
	Path         string
	// Kind says which path took the backup (the Kind* constants); Reason
	// qualifies it where one kind has several causes — for KindPreop, the
	// operation the snapshot was taken before. Reason is recorded centrally
	// only. The node that holds the archive knows Kind while it remembers the
	// archive (the kind its CreateBackup carried), and a disk scan tells
	// KindPreop by its label (SnapshotMtime) — nothing else.
	Kind, Reason string
	// ExpiresAt is when a snapshot taken before an operation (KindPreop) is
	// deleted by the TTL janitor; nil for every other kind — and for a preop
	// row recorded before snapshots carried one, which the janitor dates from
	// CreatedAt + PreopTTL.
	ExpiresAt *time.Time
	// PinnedAt is when the owner kept the backup (Keep, R-N4 B9); nil when it
	// isn't kept. A kept backup is in no retention bucket and past no TTL —
	// neither rotation nor the TTL janitor deletes it; deleting its server
	// still does — and it counts toward the server's backup space whatever
	// its kind. Recorded centrally only.
	PinnedAt *time.Time
}

// Kinds of backup (backups.kind, migration 0085). Every path that records a
// backup names its kind, the panel labels rows by it, and retention keeps
// each kind in its own bucket (Retention; ADR-0089 D05, ADR-0102).
const (
	KindLegacy    = "legacy"    // recorded before kinds existed
	KindAuto      = "auto"      // the daily sweep
	KindManual    = "manual"    // the owner's "Back up now"
	KindScheduled = "scheduled" // a backup schedule, run on time or with "Run now"
	KindPreop     = "preop"     // taken right before a destructive operation (Reason says which)
	KindReaped    = "reaped"    // the free-tier reaper's last backup of a server it removes
	KindAdopted   = "adopted"   // an archive found on disk with no row (the adoption sweep)
)

// ReasonVersionChange is the Reason of the snapshot a version change takes
// before it switches the server's type or version.
const ReasonVersionChange = "version-change"

// ReasonRestore is the Reason of the snapshot a restore takes of the server's
// current state before it replaces /data: restoring that snapshot undoes the
// restore (ADR-0102 §5, batch B5).
const ReasonRestore = "restore"

// ReasonWorldReset and ReasonWorldDeletion are the Reasons of the snapshots a
// world reset and a world deletion take of the server's files before they
// delete a world (ADR-0102 §5, batch B7): restoring one undoes the change.
const (
	ReasonWorldReset    = "world-reset"
	ReasonWorldDeletion = "world-deletion"
)

// ReasonWorldImport is the Reason of the snapshot a world import takes of the
// server's files before it replaces them with the uploaded archive (ADR-0102
// §5, batch B7b): restoring it brings those files back. The active world is
// a setting, not a file — an import that switched it leaves it switched.
const ReasonWorldImport = "world-import"

// PreopTTL is how long a snapshot taken before an operation is kept (ADR-0102
// §5). It sits outside rotation: nothing but this TTL removes it.
const PreopTTL = 72 * time.Hour

// SnapshotMtime is the modification time an operation's safety snapshot
// (KindPreop) is written with — the label the offsite scripts see (ADR-0102
// §6, R-N4 B6). deploy/backup-offsite.sh and deploy/backup-offsite-agent.sh
// mirror each server's newest archive by mtime (ls -1t | head -1), and nothing
// is older than the Unix epoch: the snapshot itself is never the archive they
// take, and the scripts on the boxes need no change to know it. (A restore
// also re-dates the archive it restored — see Restore — so the mirror follows
// the world the server now runs.) The row keeps the real time
// (Backup.CreatedAt); only a disk scan reads the mtime back (IsSnapshotLabel).
var SnapshotMtime = time.Unix(0, 0)

// IsSnapshotLabel reports whether t, an archive's modification time as a disk
// scan reads it, is SnapshotMtime: the archive is an operation's safety
// snapshot, and its real time is not on the disk.
func IsSnapshotLabel(t time.Time) bool { return t.Unix() == SnapshotMtime.Unix() }

// BackupStore is the metadata persistence the Manager needs (satisfied by *store.Store).
type BackupStore interface {
	InsertBackup(ctx context.Context, b Backup) error
	ListBackups(ctx context.Context, serverID string) ([]Backup, error) // newest-first
	GetBackup(ctx context.Context, id string) (Backup, error)
	DeleteBackup(ctx context.Context, id string) error
}

// Quiescer flushes and pauses world saves for a server before a snapshot and
// returns a release func to resume saves. A nil Quiescer or an error means a
// best-effort snapshot without quiescing (the caller logs).
type Quiescer func(serverID string) (release func(), err error)

type Manager struct {
	dataRoot, backupRoot string
	store                BackupStore
	retention            int
	now                  func() time.Time
	extractCap           int64 // max total decompressed bytes for ImportArchive
	maxEntries           int   // max entry count for ImportArchive (inode-bomb guard); 0 = unlimited
	quiesce              Quiescer
	// removeAll is os.RemoveAll, overridable in tests to deterministically
	// simulate a failure removing dst mid-Restore (a real EBUSY/EPERM there is
	// rare and hard to trigger portably in a test).
	removeAll func(string) error
	// rename is os.Rename, overridable in tests to deterministically force
	// moveFile's cross-device fallback (a genuine cross-volume rename, e.g.
	// EXDEV, is hard to trigger portably in a test environment). A Manager
	// field rather than a package var — same convention as removeAll — so
	// tests mutate their own instance instead of shared package state (unsafe
	// under t.Parallel()).
	//
	// Also CreateFile's promotion step (<id>.tar.gz.part -> <id>.tar.gz, C2):
	// going through the seam is what lets a test assert what is on disk at the
	// exact instant before promotion — the state an abnormally killed snapshot
	// leaves behind — without racing a background goroutine against the tar.
	rename func(string, string) error
	// syncFile is (*os.File).Sync, overridable in tests for the same reason
	// rename is: an fsync is not observable from the outside, so the durability
	// steps in moveFile's copy fallback and in CreateFile are asserted through
	// this hook.
	syncFile func(*os.File) error
	// syncDir fsyncs a directory (defaultSyncDir; a no-op on Windows). CreateFile
	// runs it on the backup dir right after promoting the archive, so the new
	// name is as durable as the bytes behind it. Overridable for the same reason
	// as syncFile.
	syncDir func(dir string) error
	// disk and reserved: the free-disk check of CreateFileOfKind and Restore
	// (diskguard.go). Off until SetDiskGuard.
	disk     DiskGuard
	reserved diskReservations
}

// SetQuiescer installs a hook that flushes + pauses world saves before a
// snapshot (and resumes them after via the returned release). Best-effort: a
// nil quiescer or an error from it does not fail the backup.
func (m *Manager) SetQuiescer(q Quiescer) { m.quiesce = q }

func New(dataRoot, backupRoot string, store BackupStore, retention int) *Manager {
	return &Manager{dataRoot: dataRoot, backupRoot: backupRoot, store: store, retention: retention, now: time.Now, extractCap: defaultExtractCap, maxEntries: defaultMaxEntries, removeAll: os.RemoveAll, rename: os.Rename, syncFile: (*os.File).Sync, syncDir: defaultSyncDir}
}

func randID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// resolvePath returns b.Path, or — if empty — the path CreateFile always
// writes an archive to: <backupRoot>/<serverID>/<id>.tar.gz. Rows written
// before cluster.BackupMeta carried a Path field (C1, cluster-aware backups
// review 2026-07-26) never had a path recorded in the central DB — every
// automatic sweep snapshot on an agent-owned server, and every na-1 (local)
// row the sweep touched, came out path-less. The convention path always
// matches the real file on disk because Create/CreateFile have never written
// anywhere else, so this heals those rows without a migration.
func (m *Manager) resolvePath(b Backup) string {
	if b.Path != "" {
		return b.Path
	}
	return filepath.Join(m.backupRoot, b.ServerID, b.ID+".tar.gz")
}

func (m *Manager) List(ctx context.Context, serverID string) ([]Backup, error) {
	return m.store.ListBackups(ctx, serverID)
}

// dataRootInUse is nil when root holds at least one server's directory — a
// directory whose name is a valid server id. What the platform itself keeps
// there does not count: every running node writes .rcon, .tmp and .sftp into
// its data root at startup, and na-1 keeps cluster/ — into the bare mount point
// too, when the data volume is not mounted (B4+B5 review of the delta, I1). Its
// errors are plain (%v): a missing root must not read as fs.ErrNotExist
// anywhere upstream.
func dataRootInUse(root string) error {
	f, err := os.Open(root)
	if err != nil {
		return fmt.Errorf("data root: %v", err)
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(64)
		for _, e := range entries {
			if e.IsDir() && files.ValidateServerID(e.Name()) == nil {
				return nil
			}
		}
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("data root %s holds no server directories — is its volume mounted?", root)
		}
		if err != nil {
			return fmt.Errorf("data root %s: %v", root, err)
		}
	}
}

// CreateFile is CreateFileOfKind for an archive with no label: the transfer
// snapshot of a move, a drain's copy, and every path that does not know a kind.
func (m *Manager) CreateFile(ctx context.Context, serverID string) (Backup, error) {
	return m.CreateFileOfKind(ctx, serverID, "")
}

// CreateFileOfKind snapshots the server's data dir to a tar.gz and returns the
// resulting Backup without persisting metadata to the store. The caller is
// responsible for calling InsertBackup (or equivalent) exactly once.
// This is used by the cluster layer so that the control-plane API can own the
// single authoritative DB insert (preventing a double-write when the local
// backup.Manager is wired through the cluster adapter). kind is the backup's
// kind (Kind*) as the control plane will record it: an operation's safety
// snapshot (KindPreop) is labelled with SnapshotMtime; every other kind is
// left as written.
func (m *Manager) CreateFileOfKind(ctx context.Context, serverID, kind string) (Backup, error) {
	// serverID is a filesystem path component on BOTH sides here (the tar
	// source under dataRoot, the archive directory under backupRoot) and it is
	// now WIRE-REACHABLE: clustersvc.NodeServer.CreateTransferSnapshot
	// (node-rebalance) hands req.Id straight to this method with only a
	// non-empty check upstream. Same guard, same reason as ImportBackupArchive
	// and DeleteFile — and it covers the pre-existing Create shape too, which
	// calls straight through here.
	if !validPathComponent(serverID) {
		return Backup{}, fmt.Errorf("%w: serverID=%q", ErrInvalidID, serverID)
	}
	src := filepath.Join(m.dataRoot, serverID)
	if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
		// Only when the data root holds other servers' directories: a missing
		// root, or one without any — the mount point of a volume that is not
		// mounted — is the node's fault, not this server having no files, and
		// a restore must not go ahead there without its snapshot: it would
		// extract onto the system disk under the mount point (B4+B5 delta
		// review, M3). The cost: a node whose only server lost its directory
		// refuses that restore too.
		if err := dataRootInUse(m.dataRoot); err != nil {
			return Backup{}, err
		}
		return Backup{}, fmt.Errorf("%w: %s", ErrNoData, serverID)
	}
	dir := filepath.Join(m.backupRoot, serverID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Backup{}, err
	}
	// An automatic backup of files that have not changed since the newest
	// automatic archive is skipped (ErrUnchanged, ADR-0107): it would be a
	// copy. Only the automatic kind — every other is asked for, or protects an
	// operation. A fingerprint that cannot be taken skips nothing.
	var fingerprint string
	if kind == KindAuto {
		if fp, err := treeFingerprint(src); err == nil {
			if sameAsLastAuto(dir, fp) {
				return Backup{}, fmt.Errorf("%w: %s", ErrUnchanged, serverID)
			}
			fingerprint = fp
		} else {
			log.Printf("backup %s: fingerprint of its files: %v (backing up anyway)", serverID, err)
		}
	}
	// Refused before anything is written, rather than left to fill the disk
	// and fail on ENOSPC (ErrLowDisk). The estimate is the data's own size —
	// an upper bound for the archive, and current: the newest archive is not,
	// on a server whose backups have been failing for days.
	releaseDisk, err := m.reserveDisk(dir, treeBytes(src), m.floorFor(kind), "the archive of "+serverID)
	if err != nil {
		return Backup{}, err
	}
	defer releaseDisk()
	// Flush + pause world saves before tarring /data so a live world is not
	// snapshotted mid-write (torn region files). Best-effort: a nil quiescer or
	// an error (RCON down, server not running) means we back up anyway.
	if m.quiesce != nil {
		if release, qerr := m.quiesce(serverID); qerr != nil {
			log.Printf("backup: quiesce %s: %v (snapshotting live)", serverID, qerr)
		} else if release != nil {
			defer release()
		}
	}
	id := randID()
	path := filepath.Join(dir, id+".tar.gz")
	// Tar to a .part name and promote by rename only on success, so an archive
	// NEVER occupies its final name while it is still being written (C2,
	// whole-branch review 2026-08-05).
	//
	// The error branch below already handled the orderly failures (a mid-tar
	// deadline, a disk error). What it cannot handle is abnormal death of this
	// process: SIGKILL, OOM (agent nodes run game servers and already carry a
	// memWatch), host reboot, or the agent container restarting — which this
	// release's own rollout performs. No deferred cleanup runs then, and the
	// truncated file survives with its mtime frozen at the moment of death.
	//
	// Under the old naming that leftover was <id>.tar.gz, and thirty minutes
	// later nothing could tell it from a complete archive: AdoptOrphanBackups
	// (internal/api/backupadopt.go) knows only not-busy, not-moving, older than
	// adoptMinAge, and both disk scanners (internal/clustersvc/agentbackup.go,
	// cmd/controlplane/main.go) match *.tar.gz and read size/mtime straight off
	// the dir entry. So the corrupt archive was adopted into the customer's
	// restore list AND counted toward retention — and since the adopted row's
	// CreatedAt is recent, CreateAndRecordBackup's newest-first prune pushed a
	// REAL older backup out and the router deleted its file. Data loss caused
	// by the adoption feature.
	//
	// Making partials structurally invisible fixes it at the source: both
	// scanners filter on the .tar.gz suffix, which .tar.gz.part does not have.
	// The rename stays inside `dir`, so it is atomic. Collision with a leftover
	// .part from an earlier death is impossible: id is a fresh 16-byte randID()
	// per call, so the .part name is as unique as the archive name it derives
	// from. The promotion goes through m.rename (os.Rename in production) —
	// the Manager's existing rename seam, which is what lets a test observe the
	// on-disk state at the instant before promotion.
	//
	// Durability (bak-14, best-hosting review 2026-09-22): the archive is
	// fsynced while it is still the .part, and the directory right after the
	// rename. Without the first, a crash soon after the promotion can leave a
	// zero-length or truncated file under the final name of a backup whose row
	// the caller has already written — the rename reaches the disk through the
	// journal long before the bytes do through writeback. Without the second,
	// the name itself may not survive. A failed archive fsync fails the backup;
	// a failed directory fsync is logged only (see the call below).
	partPath := path + ".part"
	size, err := targzSync(ctx, src, partPath, m.syncFile)
	if err != nil {
		_ = os.Remove(partPath)
		return Backup{}, err
	}
	if err := m.rename(partPath, path); err != nil {
		_ = os.Remove(partPath)
		return Backup{}, err
	}
	// Logged, not returned: by now the archive is complete, fsynced and under
	// its final name. Failing here would discard a good archive — or strand it
	// as an orphan — because the filesystem cannot fsync a directory; the only
	// thing at stake is the name surviving a crash in the next few seconds.
	if m.syncDir != nil {
		if err := m.syncDir(dir); err != nil {
			log.Printf("backup %s: fsync of %s after promoting the archive: %v (archive is complete; its name may not survive a crash right now)", path, dir, err)
		}
	}
	// The label goes on the final name, not on the .part: a .part with an
	// epoch mtime is what the stale-part sweep deletes on sight, and it could
	// run between the two. Logged, not returned: an unlabelled snapshot is a
	// complete archive — the cost is that the offsite mirror may take it as
	// the server's newest until a later backup, not a failed operation.
	if kind == KindPreop {
		if err := os.Chtimes(path, SnapshotMtime, SnapshotMtime); err != nil {
			log.Printf("backup %s: labelling the safety snapshot for the offsite mirror: %v (the mirror may take it as this server's newest archive)", path, err)
		}
	}
	// Logged, not returned: without the record the next automatic backup is
	// taken in full — the behaviour before ADR-0107, not a lost archive. The
	// fingerprint is of the files before the archive was written: one that
	// changed while it was, changes the next fingerprint too.
	if fingerprint != "" {
		if err := recordAuto(dir, fingerprint, id, size); err != nil {
			log.Printf("backup %s: recording the fingerprint of %s: %v (the next automatic backup is taken whatever changed)", serverID, id, err)
		}
	}
	return Backup{ID: id, ServerID: serverID, CreatedAt: m.now(), SizeBytes: size, Path: path, Kind: kind}, nil
}

func (m *Manager) Create(ctx context.Context, serverID string) (Backup, error) {
	b, err := m.CreateFile(ctx, serverID)
	if err != nil {
		return Backup{}, err
	}
	if err := m.store.InsertBackup(ctx, b); err != nil {
		_ = os.Remove(b.Path)
		return Backup{}, err
	}
	_ = m.prune(ctx, serverID)
	return b, nil
}

// validPathComponent reports whether s is safe to use as a single filesystem
// path component (a serverID or backupID segment): non-empty, not "." or
// "..", and free of path separators or ".." sequences.
//
// ImportBackupArchive is a WRITE path for these IDs, and unlike Manager's
// other methods (Open/Restore/Delete/CreateFile), serverID here arrives
// straight off a node-to-node RPC — an ImportBackup stream from another
// control-plane node during a server move — not from an internal call the
// api layer already scoped to an owned server. A path-traversal serverID or
// backupID (e.g. "../../etc") would otherwise land directly in
// filepath.Join(m.backupRoot, serverID) with only a non-empty check upstream
// (clustersvc.NodeServer.ImportBackup) guarding it.
func validPathComponent(s string) bool {
	return s != "" && s != "." && s != ".." &&
		!strings.ContainsAny(s, `/\`) && !strings.Contains(s, "..")
}

// ErrInvalidID marks a serverID or backupID that is not safe to use as a
// filesystem path component (see validPathComponent) — a client-attributable
// error, not a host failure.
var ErrInvalidID = errors.New("invalid server or backup id")

// ImportBackupArchive places a backup archive that was streamed in from
// another node — a server move between nodes (node-rebalance) — at this
// node's canonical path for backupID under serverID:
// <backupRoot>/<serverID>/<backupID>.tar.gz (the same convention resolvePath
// falls back to). Unlike ImportArchive (used for user-uploaded worlds), the
// archive is placed as-is, not extracted: for backups the tar.gz IS the
// artifact, and the central backups DB row (path already matching this
// convention) survives the node change untouched — only the bytes need to
// follow it onto the new node's disk, or the customer's snapshot history has
// nothing to restore from.
func (m *Manager) ImportBackupArchive(_ context.Context, serverID, backupID, archivePath string) error {
	if !validPathComponent(serverID) || !validPathComponent(backupID) {
		return fmt.Errorf("%w: serverID=%q backupID=%q", ErrInvalidID, serverID, backupID)
	}
	dir := filepath.Join(m.backupRoot, serverID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	dest := filepath.Join(dir, backupID+".tar.gz")
	return m.moveFile(archivePath, dest)
}

// moveFile places src at dest. It first tries an atomic same-filesystem
// rename (via m.rename, os.Rename in production); if that fails (most
// commonly because src and dest live on different volumes — a real
// possibility here, since the caller's spool dir and backupRoot are
// independently configured, config.prod.example.yaml), it falls back to
// copying src into a sibling temp file next to dest and renaming that into
// place (same directory as dest, so still atomic — a real os.Rename, not
// m.rename: this second rename never crosses the filesystem boundary that
// made the first one fail), then removing src.
func (m *Manager) moveFile(src, dest string) error {
	if err := m.rename(src, dest); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("moveFile: open src: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".copy-*")
	if err != nil {
		_ = in.Close()
		return fmt.Errorf("moveFile: create sibling temp: %w", err)
	}
	tmpName := tmp.Name()
	_, copyErr := io.Copy(tmp, in)
	// fsync the copy BEFORE it is renamed into place. The rename is durable on
	// its own, the bytes are not: a crash or power loss right after it would
	// otherwise leave a zero-length (or truncated) file at the canonical path
	// of a real customer backup, while the central backups row still lists it
	// — "a row whose bytes are gone", the shape this codebase has already been
	// bitten by once. Only meaningful when the copy itself succeeded.
	var syncErr error
	if copyErr == nil && m.syncFile != nil {
		syncErr = m.syncFile(tmp)
	}
	// Close both handles explicitly (not via defer) BEFORE the os.Remove(src)
	// below: on Windows an open read handle keeps the file locked, so removing
	// src while in is still open (as a deferred Close would leave it) silently
	// fails and leaks the spool file — caught by
	// TestImportBackupArchiveFallsBackToCopyOnCrossDeviceRename.
	closeInErr := in.Close()
	closeTmpErr := tmp.Close()
	if copyErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("moveFile: copy: %w", copyErr)
	}
	if syncErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("moveFile: fsync sibling temp: %w", syncErr)
	}
	if closeInErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("moveFile: close src: %w", closeInErr)
	}
	if closeTmpErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("moveFile: close sibling temp: %w", closeTmpErr)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("moveFile: rename sibling into place: %w", err)
	}
	_ = os.Remove(src) // best-effort; caller's own cleanup of src covers either outcome
	return nil
}

// Open returns a ReadCloser over the backup archive and its size in bytes.
// It validates that the backup belongs to serverID (anti-IDOR) before opening
// the file. The caller must Close the returned ReadCloser when done.
// ctx is propagated to the store lookup so callers can cancel long-running reads.
func (m *Manager) Open(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	b, err := m.store.GetBackup(ctx, backupID)
	if err != nil {
		return nil, 0, err
	}
	if b.ServerID != serverID {
		return nil, 0, ErrNotFound
	}
	f, err := os.Open(m.resolvePath(b))
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// OpenFile returns a ReadCloser over the archive at the canonical
// <backupRoot>/<serverID>/<backupID>.tar.gz path, plus its size in bytes,
// with NO store interaction at all — no GetBackup lookup, no ownership check
// against a row. The caller must Close the returned ReadCloser.
//
// This is CreateFile's READ-side counterpart, the third leg of the store-free
// trio (CreateFile writes, OpenFile reads, DeleteFile removes). Same contract,
// same warning as DeleteFile: safe ONLY for an id this Manager (or its remote
// counterpart, via the same path convention) wrote via CreateFile and never
// registered in the store.
//
// Exists because Open — the general-purpose read — calls store.GetBackup
// FIRST and returns whatever error that produces before it ever opens a file.
// A node-move transfer snapshot has no store row by construction (CreateFile
// never inserts one, deliberately: that is what keeps it out of the
// customer's backup list and out of retention pruning), so against a
// central-Postgres store Open is a GUARANTEED ErrNotFound for one. That is
// not theoretical — it is the 2026-07-30 production failure of the first real
// node move (MigrateServer a11 na-1 -> na-2: "download: backup not found"),
// where na-1 is the control node. On an AGENT node the same call happens to
// work, because clustersvc.agentBackupStore.GetBackup falls back to scanning
// backupRoot and so resolves an untracked id — the asymmetry that hid this
// through every review, and the same one that already forced DeleteFile into
// existence for the delete leg.
//
// The ownership check Open performs (b.ServerID != serverID -> ErrNotFound)
// is not lost here, it is structural: the archive is looked up UNDER
// serverID's own directory, so an id belonging to another server simply is
// not at this path.
func (m *Manager) OpenFile(_ context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	if !validPathComponent(serverID) || !validPathComponent(backupID) {
		return nil, 0, fmt.Errorf("%w: serverID=%q backupID=%q", ErrInvalidID, serverID, backupID)
	}
	path := filepath.Join(m.backupRoot, serverID, backupID+".tar.gz")
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// Restore replaces serverID's /data with the contents of backupID.
//
// Staging-then-swap (mirrors ImportArchive below): the archive is extracted
// into a sibling staging dir first, and the live world is wiped only after
// extraction fully succeeds. Before this fix, Restore called os.RemoveAll(dst)
// FIRST and only then tried to open/extract the archive — a missing archive
// (e.g. a path-less row, C1) or a corrupt one destroyed the world for
// nothing, with no way back (C1, cluster-aware backups review 2026-07-26).
func (m *Manager) Restore(ctx context.Context, serverID, backupID string) error {
	b, err := m.store.GetBackup(ctx, backupID)
	if err != nil {
		return err
	}
	if b.ServerID != serverID {
		return ErrNotFound
	}
	path := m.resolvePath(b)
	dst := filepath.Join(m.dataRoot, serverID)
	staging := dst + ".restore"
	// Read the target ownership BEFORE the swap: dst is what the game container
	// owns, and after the rename it is gone. Everything extracted here is
	// root-owned (this process runs as root in its container); itzg chowns its
	// mount at startup and hides that, Pumpkin does not — and its config seed is
	// skipped because the archive already contains pumpkin.toml, so the server
	// could not write its own world after a restore (audit 2026-08-27).
	uid, gid, haveOwner := ownerOfPath(dst)
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	// The extraction writes a full copy next to the world it replaces. Its size
	// is not known until it is done; the estimate is the larger of the archive
	// grown by restoreRatio and the current world — the archive alone is short
	// of it, and the current world may be a fresh, small one (on 2026-10-16 the
	// extraction of a 34 GB archive of a 43 GB world ran eu-2 out of disk).
	need := max(int64(float64(fileBytes(path))*restoreRatio), treeBytes(dst))
	release, err := m.reserveDisk(m.dataRoot, need, m.disk.MinFreeMB, "restoring "+serverID)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return err
	}
	if err := untargz(ctx, path, staging); err != nil {
		// Extraction itself failed: staging is incomplete/garbage and dst was
		// never touched, so it's safe (and correct) to clean it up.
		_ = os.RemoveAll(staging)
		return err
	}
	// Extraction succeeded: only now is the existing world removed.
	if err := m.removeAll(dst); err != nil {
		// Do NOT remove staging here. os.RemoveAll is not atomic: a failure
		// partway through can leave the live world partially deleted, and
		// staging is the only complete, good copy left standing at that
		// point. Every other failure branch in this function cleans staging
		// up because the live world there is still intact and staging really
		// is disposable garbage — this is the one branch where the opposite
		// is true, so leave it on disk and point the operator at it for
		// manual recovery instead of destroying the last good copy too.
		log.Printf("backup: restore %s: dst removal failed after successful extraction, staging left at %s for manual recovery: %v", serverID, staging, err)
		return err
	}
	if err := os.Rename(staging, dst); err != nil {
		return err
	}
	if haveOwner {
		// Best-effort: the data is already in place. Failing here would trade
		// a fixable ownership annoyance for a lost world.
		_ = reownTree(dst, uid, gid)
	}
	// The offsite mirror takes the server's newest archive by mtime: re-dated
	// now, the archive just restored is that one, and R2 follows the world the
	// server runs — not the newest backup of the one the restore replaced
	// (ADR-0102 §6). Its row keeps its time. Best-effort, like the ownership.
	now := m.now()
	if err := os.Chtimes(path, now, now); err != nil {
		log.Printf("backup: restore %s: re-dating %s for the offsite mirror: %v", serverID, path, err)
	}
	return nil
}

// Delete removes backupID's archive and metadata row.
//
// A store.DeleteBackup that returns ErrNotFound is tolerated, not propagated
// as Delete's own failure (task-6 review IMPORTANT finding 3). This matters
// for exactly one real store: agentBackupStore (the agent-node BackupStore)
// returns ErrNotFound from DeleteBackup for any id it never registered in
// its in-memory map — which is every backup a node-rebalance move places on
// an agent via ImportBackupArchive (that path deliberately never calls
// InsertBackup, see Move's doc comments), and every backup GetBackup only
// ever rediscovered through its filesystem-scan fallback (e.g. after an
// agent restart). Before this fix, that ErrNotFound propagated as Delete's
// own result even though the archive file above was ALREADY removed —
// which meant CreateAndRecordBackup's retention-prune loop
// (internal/api/backups.go) saw router.DeleteBackup fail, logged it, and
// skipped ("continue"d) the central-DB row removal entirely: the bytes were
// gone, but the row lived forever, and the customer's backup list showed a
// snapshot that could never be restored. The file removal above (the
// operation that actually matters) already defines success; a metadata
// store that had no row to begin with achieving the exact same end state —
// no file, no row for this id — is not a real failure. Any OTHER store
// error still propagates: this is not a blanket "ignore delete errors".
func (m *Manager) Delete(ctx context.Context, serverID, backupID string) error {
	b, err := m.store.GetBackup(ctx, backupID)
	if err != nil {
		return err
	}
	if b.ServerID != serverID {
		return ErrNotFound
	}
	_ = os.Remove(m.resolvePath(b))
	if err := m.store.DeleteBackup(ctx, backupID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// DeleteFile removes the archive at the canonical
// <backupRoot>/<serverID>/<backupID>.tar.gz path directly, with NO store
// interaction at all — no GetBackup lookup, no store.DeleteBackup call.
// This is CreateFile's delete-side counterpart: safe ONLY for an id this
// Manager (or its remote counterpart, via the same convention) wrote via
// CreateFile and that was never registered in the store; using it on a
// real, store-tracked backup would remove the file out from under a row
// that still claims to reference it, desyncing the two.
//
// Exists to clean up the node-move pipeline's ephemeral transfer snapshot
// after a pre-flip failure (task-7 review IMPORTANT finding 1): that
// snapshot has no store row by construction (CreateFile never inserts one),
// so the general-purpose Delete above — which calls store.GetBackup FIRST
// and returns whatever error that produces BEFORE ever touching the
// filesystem — can never reach its os.Remove call for it against a
// Postgres-backed store: store.Store.GetBackup returns ErrNotFound
// immediately (there is no filesystem-scan fallback there, unlike
// agentBackupStore.GetBackup on an agent node), so Delete returns that
// error without removing anything. DeleteFile bypasses the lookup
// entirely, going straight for the path CreateFile is documented to always
// have used.
//
// A missing file is not an error: the goal ("no archive at this path") is
// already achieved, and a caller retrying cleanup after a partial success
// must not see a spurious failure.
func (m *Manager) DeleteFile(_ context.Context, serverID, backupID string) error {
	if !validPathComponent(serverID) || !validPathComponent(backupID) {
		return fmt.Errorf("%w: serverID=%q backupID=%q", ErrInvalidID, serverID, backupID)
	}
	path := filepath.Join(m.backupRoot, serverID, backupID+".tar.gz")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Prune drops the backups of serverID that the retention policy does not keep
// (DefaultRetention with the configured daily count — the same per-kind
// buckets the control plane prunes by in CreateAndRecordBackup), removing both
// the filesystem archive and the metadata row. It is idempotent and
// best-effort: individual remove/delete errors are silently ignored (the same
// as the internal prune behaviour in Create).
//
// No production path calls it or Create today: every node takes its archive
// with CreateFile, and the control plane records the row and prunes centrally.
// It keeps the same buckets anyway, so wiring it in cannot quietly bring back
// the old single pool of the newest N — which would delete the weekly, manual
// and scheduled buckets' backups (R-N4 B3 review, M1). It does NOT apply the
// automatic backups' size cap (ADR-0106, Retention.AutoBytes): the Manager
// does not know the server's disk quota. Wiring it in keeps more, never less.
func (m *Manager) Prune(ctx context.Context, serverID string) error {
	return m.prune(ctx, serverID)
}

func (m *Manager) prune(ctx context.Context, serverID string) error {
	if m.retention <= 0 {
		return nil // pruning off, as in CreateAndRecordBackup
	}
	bs, err := m.store.ListBackups(ctx, serverID)
	if err != nil {
		return err
	}
	for _, b := range DefaultRetention(m.retention).Prunable(bs) {
		_ = os.Remove(m.resolvePath(b))
		_ = m.store.DeleteBackup(ctx, b.ID)
	}
	return nil
}

// targz writes src/ into a gzip'd tar at dest and returns the archive size.
// ctx is checked once per entry: a snapshot of a large world runs for minutes,
// and the caller's deadline (or the detached op ceiling) must be able to stop
// it. Without this check the walk runs to completion no matter what — which is
// exactly how ashsmp produced two complete archives for two "failed" backups
// (2026-08-04).
// entryMode maps an archived entry's recorded mode onto the mode we create it
// with. Only permission bits survive, and setuid/setgid/sticky are dropped:
// the archive can come from a customer upload, and /data is a tenant jail.
// A zero/absent mode falls back to 0644 (the old hardcoded value) so an
// archive written by something that did not record modes still restores
// readable files rather than unreadable ones.
func entryMode(m os.FileMode) os.FileMode {
	perm := m.Perm() & 0o777
	if perm == 0 {
		return 0o644
	}
	return perm
}

// archivable reports whether an entry of this mode can be written into a
// backup AND restored from one. It exists because the two halves disagreed:
// tar.FileInfoHeader happily turns a symlink into a TypeSymlink header (with
// an EMPTY Linkname, no error), while untargzLimited rejects every
// non-regular entry and aborts the WHOLE archive. One symlink under /data
// therefore produced a backup that looked fine, took a slot, showed a size —
// and could never be restored, moved between nodes, or used by a drain
// (audit 2026-08-27). A socket was worse: FileInfoHeader ERRORS on it, which
// failed the whole snapshot, so no backup was taken at all.
//
// Skipping these loses nothing a customer can miss: a symlink under /data
// could not be restored into the jail anyway, and a socket is a live plugin
// artifact, not data.
func archivable(m os.FileMode) bool { return m.IsRegular() || m.IsDir() }

// targz is targzSync without the durability step.
func targz(ctx context.Context, src, dest string) (int64, error) {
	return targzSync(ctx, src, dest, nil)
}

// targzSync writes src/ into a gzip'd tar at dest and returns the archive size
// (see the targz notes above entryMode). sync, when non-nil, runs on the
// finished archive — after the gzip trailer, on the same handle that wrote it,
// before it is closed — and its error fails the whole call: an archive whose
// fsync failed is not a backup (CreateFile, bak-14).
func targzSync(ctx context.Context, src, dest string, sync func(*os.File) error) (int64, error) {
	f, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	skipped := 0 // non-regular entries left out; see archivable
	torn := 0    // entries whose content did not match their header size
	walkErr := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if !archivable(info.Mode()) {
			skipped++
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			if err := copyExactlyCounted(tw, in, hdr.Size, &torn); err != nil {
				return err
			}
		}
		return nil
	})
	if walkErr != nil {
		_ = tw.Close()
		_ = gz.Close()
		return 0, walkErr
	}
	if err := tw.Close(); err != nil {
		return 0, err
	}
	if skipped > 0 {
		log.Printf("backup %s: skipped %d non-regular entries (symlinks/sockets/devices) — they cannot be restored", dest, skipped)
	}
	if torn > 0 {
		log.Printf("backup %s: %d file(s) changed size while being archived and were padded — "+
			"their contents in this backup are NOT consistent (world was live; quiesce is best-effort)", dest, torn)
	}
	if err := gz.Close(); err != nil {
		return 0, err
	}
	if sync != nil {
		if err := sync(f); err != nil {
			return 0, fmt.Errorf("fsync %s: %w", dest, err)
		}
	}
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// copyExactly writes exactly size bytes of r into w.
//
// A tar header is written before the body is read, so the size it carries
// describes a moment that has already passed. The quiescer is best-effort by
// design — an RCON failure means the snapshot proceeds against a LIVE world —
// so between the walk's stat and this copy the file can grow (a plugin
// database, an appending log) or shrink (a rotation, a compaction). archive/tar
// rejects both: "write too long" on the extra bytes here, "missed writing N
// bytes" at flush on the missing ones. Either one fails the WHOLE snapshot, not
// just the entry — ashsmp, 2026-08-07: 17 consecutive failures including the
// nightly sweep, on a 20 GB world whose world/ledger.sqlite (2.8 GB) is
// rewritten every tick, leaving a paying customer three days without a backup.
//
// Extra bytes are dropped and a short read is zero-padded to the declared size.
// That is the same "file changed as we read it" semantics GNU tar warns about
// and carries on with — one entry is a torn snapshot of a file that was moving
// anyway, which is strictly better than no archive at all.
func copyExactly(w io.Writer, r io.Reader, size int64) error {
	var ignored int
	return copyExactlyCounted(w, r, size, &ignored)
}

// copyExactlyCounted is copyExactly plus a tally of TORN entries — files whose
// content did not match the size their header promised.
//
// The padding is not optional: tar is a stream, and writing fewer bytes than
// the header declared desyncs every entry after it. What was missing is that
// nobody was told. The quiescer is best-effort, so tar regularly walks a LIVE
// world; a file that shrank between stat and read gets NUL-padded, gzip
// computes its CRC over those zeros, and the archive verifies clean. The
// customer gets a corrupt region file or plugin database back from a restore
// that reported success (audit 2026-08-27).
func copyExactlyCounted(w io.Writer, r io.Reader, size int64, torn *int) error {
	n, err := io.Copy(w, io.LimitReader(r, size))
	if err != nil {
		return err
	}
	if n == size {
		return nil
	}
	*torn++
	_, err = io.CopyN(w, zeroReader{}, size-n)
	return err
}

// zeroReader is an endless stream of NUL bytes; callers bound it with io.CopyN.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// ExtractedEntry describes one file or directory that an extractor created on
// disk. Size is for files only, and is the number of bytes actually WRITTEN
// (a delta of the running decompressed-bytes counter around copyCapped) —
// never the size an archive header claims. extract-archive plan, Task 2 turns
// this into a customer-facing byte count ("Extracted N files"), which must
// match what is really on disk.
type ExtractedEntry struct {
	Path  string
	IsDir bool
	Size  int64
	// RootRel is Path expressed relative to a rootJail's base — set only
	// when the extraction that produced this entry was jailed (nil jail
	// leaves it ""). ExtractArchive uses it to chown through root.Lchown on
	// a root-relative name instead of raw os.Chown on the absolute Path,
	// which follows symlinks (review round 3, residual Critical).
	RootRel string
}

// mkdirAllReporting is os.MkdirAll(path, perm), except it also reports every
// directory it actually creates through onEntry.
//
// Both extractors already call plain MkdirAll to materialize a file entry's
// parent directory — but a tar/zip writer is not obliged to also emit a
// header for that directory (or for its own ancestors): many tools write
// only leaf file entries with full relative paths. Without this, an archive
// that never names its own directories would create real ones that onEntry
// never learns about — and extract-archive plan, Task 2's reowning pass
// (handing new files to the game uid) would skip exactly those, leaving a
// directory the archive plainly produced still owned by this process
// instead of the tenant's server.
//
// A directory that already exists is not reported: onEntry's contract is
// "what extraction created," and re-announcing a pre-existing directory
// (e.g. one an earlier sibling file's parent chain already brought into
// being) would make Task 2's reown pass redundant work at best and would
// inflate any future "created N entries" count at worst.
//
// Review round 3: the same rule applies even when Stat found nothing but
// Mkdir then hits EEXIST anyway (another writer won a narrow race) — that
// path still did not create this level, so it still must not be reported.
// This directory is not chowned in that case either; on this package's other
// caller (ExtractArchive, via rootMkdirAllReporting below) that is exactly
// what keeps a race-won name from being handed to a chown.
func mkdirAllReporting(path string, perm os.FileMode, onEntry func(ExtractedEntry) error) error {
	path = filepath.Clean(path)
	if info, err := os.Stat(path); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s: not a directory", path)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	// Ensure (and report) the parent chain before this level, same order
	// os.MkdirAll itself uses.
	if parent := filepath.Dir(path); parent != path {
		if err := mkdirAllReporting(parent, perm, onEntry); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, perm); err != nil {
		if os.IsExist(err) {
			return nil // raced: not created by this call, so not reported
		}
		return err
	}
	if onEntry == nil {
		return nil
	}
	return onEntry(ExtractedEntry{Path: path, IsDir: true})
}

// rootJail, when passed to untargzLimited/unzipLimited, routes every actual
// mkdir/open/stat those extractors perform through root (an *os.Root opened
// on the server's data-dir root) using paths relative to it, instead of the
// plain os.* calls on an absolute path.
//
// Why this exists and why it is NOT the default: the extractors were written
// for ImportArchive, which extracts into a staging directory this package
// just created and emptied itself — nothing under it can already be a
// tenant-planted symlink, so a plain os.Stat/os.MkdirAll/os.OpenFile on an
// absolute path is safe there. ExtractArchive extracts into a LIVE directory
// the tenant controls (they have SFTP and their own server process), and a
// plain os.Stat/os.OpenFile on an absolute path is not safe there: a
// "plugins/evil -> /" symlink stats as a directory and becomes dst, and a
// pre-existing "config.yml -> /etc/shadow" gets opened with O_TRUNC as root
// (Task 2 review, round 2). os.Root refuses any resolution — including
// through a symlink — that would leave the root, which is exactly the
// property internal/files.FileStore already relies on for the same reason.
//
// rel is dst expressed as a path relative to root's base, so entry names can
// be joined onto it the same way they are joined onto the absolute dst.
type rootJail struct {
	root *os.Root
	rel  string
}

// rootMkdirAllReporting is mkdirAllReporting's root-jailed twin: identical
// "only report what I actually created" contract, but every Stat/Mkdir goes
// through jail.root using a path relative to it. That is the fix for
// mkdirAllReporting's own escape: a plain os.Stat on a path through a
// tenant-planted "symlink-to-a-directory" reports IsDir=true and returns
// success without creating anything, and every later write under that
// "directory" then goes through the link. jail.root.Stat refuses to resolve
// a symlink that leaves the root instead of quietly following it.
//
// Review round 3, residual Critical: this is also the fix for an EXPLICIT
// directory header whose name is already occupied by a tenant-planted
// symlink. Calling this on the entry's own full path (not just its
// ancestors — see the TypeDir/mode.IsDir() branches below) means jail.root
// refuses at the Stat step, BEFORE any Mkdir is attempted: no swallowed
// EEXIST, no report, no chown of whatever the link actually points at. And
// if a narrow race wins between this Stat and the Mkdir a few lines down
// (jail.root.Mkdir then hits EEXIST even though Stat just said the name was
// free), that level still did not get created BY THIS CALL — same rule as
// mkdirAllReporting's: not reported, not chowned, extraction simply
// continues rather than erroring over what is, in the ordinary case, just
// two writers racing the tenant's own data.
func rootMkdirAllReporting(jail *rootJail, rel string, perm os.FileMode, onEntry func(ExtractedEntry) error) error {
	rel = filepath.Clean(rel)
	if info, err := jail.root.Stat(rel); err == nil {
		if !info.IsDir() {
			// ErrPathConflict, not a bare fmt.Errorf: this is the everyday
			// merge collision (the archive brings plugins/lang/, the owner
			// already has a FILE called plugins/lang), and without a sentinel
			// it fell through extractArchiveStatus's default to Internal and
			// out of internal/api's fileErr as "internal error" — whole-branch
			// review, 2026-09-07. rel is archive-derived text, so, exactly
			// like the ErrBadArchive branches, no mapper may echo it.
			return fmt.Errorf("%w: %s exists and is not a directory", ErrPathConflict, rel)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if parent := filepath.Dir(rel); parent != rel {
		if err := rootMkdirAllReporting(jail, parent, perm, onEntry); err != nil {
			return err
		}
	}
	if err := jail.root.Mkdir(rel, perm); err != nil {
		if os.IsExist(err) {
			return nil // raced: not created by this call, so not reported/chowned
		}
		return err
	}
	if onEntry == nil {
		return nil
	}
	return onEntry(ExtractedEntry{Path: filepath.Join(jail.root.Name(), rel), IsDir: true, RootRel: rel})
}

// untargz extracts our own backup archives with an effectively unlimited
// decompression cap: backups are produced by targz from the server's own
// disk-bounded /data, so a bomb cannot appear here without the host already
// being compromised. User-supplied archives go through ImportArchive, which
// passes the Manager's real cap.
func untargz(ctx context.Context, srcArchive, dst string) error {
	return untargzLimited(ctx, srcArchive, dst, math.MaxInt64, 0, nil, nil) // trusted restore: no caps, no entry reporting, no root jail
}

// untargzLimited opens srcArchive by name and delegates to
// untargzLimitedFromReader. This is the entry point for ImportArchive (via
// untargz) and every existing lower-level test: srcArchive there is a
// package-controlled staging/upload path, not something a live tenant races
// mid-call, so opening it by name here carries none of the risk explained on
// untargzLimitedFromReader.
func untargzLimited(ctx context.Context, srcArchive, dst string, limit int64, maxEntries int, onEntry func(ExtractedEntry) error, jail *rootJail) error {
	f, err := os.Open(srcArchive)
	if err != nil {
		return err
	}
	defer f.Close()
	return untargzLimitedFromReader(ctx, f, dst, limit, maxEntries, onEntry, jail)
}

// untarLimited is untargzLimited for a plain (uncompressed) tar — the staging
// import's opener, with the same no-jail, no-reporting shape.
func untarLimited(ctx context.Context, srcArchive, dst string, limit int64, maxEntries int) error {
	f, err := os.Open(srcArchive)
	if err != nil {
		return err
	}
	defer f.Close()
	return untarLimitedFromReader(ctx, f, dst, limit, maxEntries, nil, nil)
}

// archiveFormat is what sniffArchive recognised at the head of a user archive.
type archiveFormat int

const (
	formatUnknown archiveFormat = iota
	formatZip
	formatGzip
	formatTar // uncompressed tar, POSIX or GNU
)

// errUnsupportedArchive is the refusal for an archive sniffArchive does not
// recognise. It names the formats by what they are, not by file extension:
// the name was never what decided it.
var errUnsupportedArchive = fmt.Errorf("%w: unsupported archive format (expected zip, tar.gz or tar)", ErrBadArchive)

// sniffArchive identifies a user archive by its content, never its name, and
// leaves r at an unspecified offset — callers that go on reading r must seek
// back to the start. A tar has no magic at offset 0; its first header block
// carries "ustar" at offset 257 (POSIX/PAX "ustar\x00", GNU "ustar  \x00"),
// so up to one full 512-byte block is read. A pre-POSIX v7 tar carries no
// magic at all and is refused as unknown — only `tar --format=v7` or very old
// tools still write one.
func sniffArchive(r io.Reader) archiveFormat {
	var head [512]byte
	n, _ := io.ReadFull(r, head[:])
	switch {
	case n >= 4 && head[0] == 'P' && head[1] == 'K' && head[2] == 0x03 && head[3] == 0x04:
		return formatZip
	case n >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		return formatGzip
	case n >= 262 && string(head[257:262]) == "ustar":
		return formatTar
	}
	return formatUnknown
}

// untargzLimitedFromReader is untargzLimited's core, over an ALREADY-OPEN
// reader instead of a path. ExtractArchive calls this directly with the same
// *os.File its own root.Open resolved (review round 3, Important: srcArchive
// used to be re-opened by name here even after ExtractArchive had already
// resolved and sniffed it through root.Open — a tenant flipping the archive
// path to a symlink in the gap between the two opens got a file from outside
// their server root extracted into their own /data, bounded only by "must
// parse as gzip"). Jailing every entry through root is useless if the
// ARCHIVE ITSELF is re-resolved by name after the fact.
//
// It jails every entry under dst (zip-slip safe) and errors with ErrTooLarge
// once total decompressed bytes exceed limit. ctx is checked once per entry
// — same rationale as targz.
//
// onEntry, if non-nil, is called after each directory or file is created. An
// error from it aborts the extraction immediately: it signals a file this
// process could create but the eventual owner (the game process) could not
// take — e.g. a failed chown — and a file the tenant's server cannot
// overwrite is worse than one that is simply missing.
//
// jail is nil for every ImportArchive call: dst there is a staging directory
// this package just created and emptied, so the plain os.* calls below are
// safe as they are. ExtractArchive passes a non-nil jail because its dst is a
// LIVE, tenant-controlled directory — see rootJail's doc comment for the
// exact escape a plain os.Stat/os.OpenFile allows there.
func untargzLimitedFromReader(ctx context.Context, src io.Reader, dst string, limit int64, maxEntries int, onEntry func(ExtractedEntry) error, jail *rootJail) error {
	gz, err := gzip.NewReader(src)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	defer gz.Close()
	return untarLimitedFromReader(ctx, gz, dst, limit, maxEntries, onEntry, jail)
}

// untarLimitedFromReader is the tar walk behind untargzLimitedFromReader, over
// an uncompressed tar stream. It is reached directly for a plain tar upload:
// an archive a foreign host exported as .tar.gz can arrive without its gzip
// layer (2026-09-26, a customer's `backup-<uuid>.tar.gz` was a bare tar), and
// refusing it as "expected tar.gz" told them their .tar.gz was not one. Same
// jail, caps and entry reporting as the gzip path — only the decoder differs.
func untarLimitedFromReader(ctx context.Context, src io.Reader, dst string, limit int64, maxEntries int, onEntry func(ExtractedEntry) error, jail *rootJail) error {
	tr := tar.NewReader(src)
	var total int64
	var entries int
	for {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBadArchive, err)
		}
		entries++
		if maxEntries > 0 && entries > maxEntries {
			return fmt.Errorf("%w: archive has too many entries (>%d)", ErrTooLarge, maxEntries)
		}
		target := filepath.Join(dst, filepath.FromSlash(hdr.Name))
		// Lexical guard against ".." surviving in an entry NAME (classic
		// zip-slip via the archive's own headers). It is unrelated to symlink
		// safety — HasPrefix never dereferences anything — which is what jail
		// (below) is for when dst is a live, tenant-controlled directory.
		if target != dst && !strings.HasPrefix(target, dst+string(os.PathSeparator)) {
			return fmt.Errorf("%w: entry escapes data dir: %s", ErrBadArchive, hdr.Name)
		}
		var rel string
		if jail != nil {
			rel = filepath.Join(jail.rel, filepath.FromSlash(hdr.Name))
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			// One call handles the ENTIRE chain, ancestors and the entry's
			// own directory alike: a lone "a/b/c/" header (no separate "a/"
			// or "a/b/" headers of their own, legal per the tar format) gets
			// every undeclared ancestor reported the same way a file entry's
			// implicit ancestors are — and, since review round 3, the
			// entry's own directory is Stat-checked BEFORE any Mkdir is
			// attempted, so a lone header whose name is already a
			// tenant-planted symlink refuses at the Stat step instead of
			// falling through a swallowed Mkdir EEXIST into onEntry (and
			// from there into a chown that would follow the link).
			if jail != nil {
				if err := rootMkdirAllReporting(jail, rel, 0o755, onEntry); err != nil {
					return err
				}
			} else {
				if err := mkdirAllReporting(target, 0o755, onEntry); err != nil {
					return err
				}
			}
		case tar.TypeReg:
			if jail != nil {
				if err := rootMkdirAllReporting(jail, filepath.Dir(rel), 0o755, onEntry); err != nil {
					return err
				}
			} else {
				if err := mkdirAllReporting(filepath.Dir(target), 0o755, onEntry); err != nil {
					return err
				}
			}
			// Preserve the recorded mode. It was hardcoded to 0644, which silently
			// disarmed every executable under /data — modpack start scripts,
			// Forge/NeoForge installer helpers — and the failure only surfaced at
			// the NEXT start, far from the restore that caused it. Masked to
			// permission bits so a crafted archive cannot set setuid/sticky.
			var out *os.File
			if jail != nil {
				// root.OpenFile follows a symlink already sitting at rel only if
				// its target stays inside root — a pre-existing "config.yml ->
				// /etc/shadow" is refused instead of opened with O_TRUNC as root.
				out, err = jail.root.OpenFile(rel, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, entryMode(hdr.FileInfo().Mode()))
			} else {
				out, err = os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, entryMode(hdr.FileInfo().Mode()))
			}
			if err != nil {
				return err
			}
			before := total
			if cpErr := copyCapped(out, tr, &total, limit); cpErr != nil {
				_ = out.Close()
				// The file is already on disk, truncated — see reportAbortedFile.
				reportAbortedFile(onEntry, fileEntry(target, rel, total-before, jail))
				return classifyDecodeErr(cpErr)
			}
			_ = out.Close()
			if onEntry != nil {
				// Size is total-before, not hdr.Size: copyCapped can write less
				// than the header claims (torn source, or the ErrTooLarge sentinel
				// byte), and the customer-facing byte count must match the disk,
				// not the archive's word for it.
				if err := onEntry(fileEntry(target, rel, total-before, jail)); err != nil {
					return err
				}
			}
		default:
			// Reject anything that isn't a plain dir/file — symlinks, hardlinks,
			// devices, FIFOs. A symlink/hardlink entry could otherwise point a
			// later write at a host path outside the jail, or leave a dangling
			// link the tenant process could follow out of /data.
			return fmt.Errorf("%w: unsupported tar entry type %d: %s", ErrBadArchive, hdr.Typeflag, hdr.Name)
		}
	}
}

// unzipLimited extracts a zip into dst with the same jail as untargzLimited:
// every entry confined under dst, plain files/dirs only (symlinks, devices
// etc. rejected via the entry's mode bits), total decompressed bytes capped.
//
// onEntry has the same contract as untargzLimited's: called after each
// created directory/file, nil-safe, and an error from it aborts extraction.
//
// jail has the same contract as untargzLimited's: nil for every ImportArchive
// call (dst is a staging dir this package just created and emptied), non-nil
// for ExtractArchive (dst is a live, tenant-controlled directory).
//
// unzipLimited opens srcArchive by name and delegates to
// unzipLimitedFromReader — see untargzLimitedFromReader's doc comment for why
// ExtractArchive calls the *FromReader form directly instead (review round 3,
// Important: re-opening the archive by name after it had already been
// resolved and sniffed through root.Open left a TOCTOU window).
func unzipLimited(srcArchive, dst string, limit int64, maxEntries int, onEntry func(ExtractedEntry) error, jail *rootJail) error {
	zr, err := zip.OpenReader(srcArchive)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	defer zr.Close()
	return unzipLimitedFromReader(&zr.Reader, dst, limit, maxEntries, onEntry, jail)
}

// unzipLimitedFromReader is unzipLimited's core, over an already-opened
// *zip.Reader instead of a path.
func unzipLimitedFromReader(zr *zip.Reader, dst string, limit int64, maxEntries int, onEntry func(ExtractedEntry) error, jail *rootJail) error {
	if maxEntries > 0 && len(zr.File) > maxEntries {
		return fmt.Errorf("%w: archive has too many entries (%d > %d)", ErrTooLarge, len(zr.File), maxEntries)
	}
	var total int64
	for _, zf := range zr.File {
		target := filepath.Join(dst, filepath.FromSlash(zf.Name))
		// Lexical guard against ".." surviving in an entry NAME — see the
		// identical comment in untargzLimited; jail (below) covers symlinks.
		if target != dst && !strings.HasPrefix(target, dst+string(os.PathSeparator)) {
			return fmt.Errorf("%w: entry escapes data dir: %s", ErrBadArchive, zf.Name)
		}
		var rel string
		if jail != nil {
			rel = filepath.Join(jail.rel, filepath.FromSlash(zf.Name))
		}
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			// Same fix as untargzLimited's TypeDir branch: one call handles
			// undeclared ancestors AND the entry's own directory, Stat-first,
			// so a lone header whose name is already a tenant-planted
			// symlink refuses at the Stat step instead of a swallowed Mkdir
			// EEXIST reaching onEntry/chown (review round 3).
			if jail != nil {
				if err := rootMkdirAllReporting(jail, rel, 0o755, onEntry); err != nil {
					return err
				}
			} else {
				if err := mkdirAllReporting(target, 0o755, onEntry); err != nil {
					return err
				}
			}
		case mode.IsRegular():
			if jail != nil {
				if err := rootMkdirAllReporting(jail, filepath.Dir(rel), 0o755, onEntry); err != nil {
					return err
				}
			} else {
				if err := mkdirAllReporting(filepath.Dir(target), 0o755, onEntry); err != nil {
					return err
				}
			}
			rc, err := zf.Open()
			if err != nil {
				return fmt.Errorf("%w: %v", ErrBadArchive, err)
			}
			// Same as the tar branch: keep the recorded mode so an uploaded zip
			// does not silently strip the execute bit off its own start script.
			var out *os.File
			if jail != nil {
				// Same root-jailed open as the tar branch: a pre-existing
				// symlink at rel is only followed if its target stays inside
				// root.
				out, err = jail.root.OpenFile(rel, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, entryMode(mode))
			} else {
				out, err = os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, entryMode(mode))
			}
			if err != nil {
				_ = rc.Close()
				return err
			}
			before := total
			cpErr := copyCapped(out, rc, &total, limit)
			_ = rc.Close()
			_ = out.Close()
			if cpErr != nil {
				// The file is already on disk, truncated — see reportAbortedFile.
				reportAbortedFile(onEntry, fileEntry(target, rel, total-before, jail))
				return classifyDecodeErr(cpErr)
			}
			if onEntry != nil {
				// Same rationale as the tar branch: report bytes actually written,
				// not zf.UncompressedSize64's word for it.
				if err := onEntry(fileEntry(target, rel, total-before, jail)); err != nil {
					return err
				}
			}
		default:
			// Same rationale as the tar path: a symlink entry could point later
			// writes (or the tenant process) outside the jail.
			return fmt.Errorf("%w: unsupported zip entry mode %v: %s", ErrBadArchive, mode, zf.Name)
		}
	}
	return nil
}

// classifyDecodeErr wraps decoder-side stream errors (truncated or corrupt
// archive data) as ErrBadArchive so callers can attribute them to the client.
// Anything else — notably disk write errors — passes through unchanged and
// stays a host-side (500-class) failure.
func classifyDecodeErr(err error) error {
	var corrupt flate.CorruptInputError
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) ||
		errors.Is(err, tar.ErrHeader) || errors.Is(err, zip.ErrFormat) || errors.As(err, &corrupt) {
		return fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	return err
}

// fileEntry builds the ExtractedEntry for one extracted file. RootRel is set
// only when a jail is in play, because it is only meaningful relative to that
// jail's root — the same rule both extractors applied inline before the two
// call sites per branch (success and abort) made a shared builder worth it.
func fileEntry(target, rel string, size int64, jail *rootJail) ExtractedEntry {
	e := ExtractedEntry{Path: target, Size: size}
	if jail != nil {
		e.RootRel = rel
	}
	return e
}

// reportAbortedFile hands onEntry a file whose copy copyCapped stopped
// part-way — the byte cap tripping, or an I/O error on either side.
//
// It exists because that abort happens AFTER the destination was opened
// O_CREATE|O_TRUNC: whatever the owner had at that name is already gone and a
// truncated body is already sitting in its place. Returning without the
// callback — what both branches did until the whole-branch review of
// 2026-09-07 — left the single most consequential file of a failed extraction
// out of the partial-write counts the owner is shown, and root-owned besides
// (the callback is also ExtractArchive's chown seam), so the tenant's own
// server process could not even overwrite the wreckage.
//
// onEntry's own error is deliberately dropped rather than returned: the copy
// failure is the one that has to reach the caller, because it is what carries
// ErrTooLarge/ErrBadArchive and therefore decides what the customer is told.
// A chown that also failed on top of it changes nothing the owner can act on,
// and swapping it in would downgrade a named refusal to a bare "internal
// error".
func reportAbortedFile(onEntry func(ExtractedEntry) error, e ExtractedEntry) {
	if onEntry == nil {
		return
	}
	if err := onEntry(e); err != nil {
		log.Printf("backup: reporting truncated entry %s after an aborted copy: %v", e.Path, err)
	}
}

// copyCapped copies r to w, charging decompressed bytes against *total with
// ceiling limit. It reads one byte past the remaining budget so an over-limit
// stream is detected without draining the whole (possibly enormous) entry.
func copyCapped(w io.Writer, r io.Reader, total *int64, limit int64) error {
	budget := limit - *total
	if budget < math.MaxInt64 {
		budget++ // sentinel byte: hitting it means the entry exceeds the budget
	}
	n, err := io.Copy(w, io.LimitReader(r, budget))
	*total += n
	if *total > limit {
		return ErrTooLarge
	}
	return err
}

// ImportArchive replaces a server's /data with the contents of a user-supplied
// archive (zip, tar.gz or plain tar, sniffed by sniffArchive — file
// extensions are not trusted). Same jail as Restore: zip-slip-safe, plain files/dirs only.
// m.extractCap bounds total decompressed bytes — user uploads are untrusted
// (zip bombs), unlike our own backups.
//
// Staging-then-swap: the archive is extracted into a sibling staging dir
// first, and the live /data is wiped+replaced only after extraction fully
// succeeds. A truncated, corrupt, oversized, or jail-violating upload leaves
// the user's existing world untouched. The extraction jail (zip-slip prefix
// checks) is rooted at the STAGING dir, since that is where entries land.
//
// serverID is validated with validPathComponent before it ever reaches a
// filepath.Join — this function calls os.RemoveAll on paths built from it
// (staging AND, on success, dst itself), so an unvalidated "../elsewhere"
// serverID would delete a real directory outside dataRoot entirely (Task 3b,
// node-rebalance review, 2026-07-29: the sibling write path,
// ImportBackupArchive, already had this check; this read-and-destroy path
// did not, even though ImportServerData — which calls this — is now a
// server-move hot path).
func (m *Manager) ImportArchive(ctx context.Context, serverID, archivePath string) error {
	return m.importArchive(ctx, serverID, archivePath, m.extractCap, m.maxEntries)
}

// ImportNodeArchive is ImportArchive for a TRUSTED archive: the data-dir tarball
// another of our nodes streamed here during a server move (ImportServerData).
// Identical staging-then-swap, identical jail — only the byte/entry ceilings
// differ, because the upload caps are a defence against a customer-supplied
// zip bomb and this archive is not one. See nodeExtractCap.
func (m *Manager) ImportNodeArchive(ctx context.Context, serverID, archivePath string) error {
	return m.importArchive(ctx, serverID, archivePath, nodeExtractCap, nodeMaxEntries)
}

// StageArchive is the first half of ImportArchive, for a world import made in
// two phases (R-N4 B7b, ADR-0102): the user-supplied archive is extracted into
// the server's staging directory beside /data — validated by that extraction,
// under ImportArchive's caps and jail — and /data is not touched. The platform
// snapshots /data next, and only then CommitStaged swaps the staged files in;
// DiscardStaged drops them when the import does not go ahead. A failed
// extraction leaves no staging directory behind; a new one replaces whatever
// an earlier import left there.
func (m *Manager) StageArchive(ctx context.Context, serverID, archivePath string) error {
	return m.stageArchive(ctx, serverID, archivePath, m.extractCap, m.maxEntries)
}

// CommitStaged replaces the server's /data with the import StageArchive
// staged — ImportArchive's swap, on its own. ErrNoStagedImport when there is
// none: /data is then left as it is.
func (m *Manager) CommitStaged(_ context.Context, serverID string) error {
	if !validPathComponent(serverID) {
		return fmt.Errorf("%w: serverID=%q", ErrInvalidID, serverID)
	}
	fi, err := os.Stat(m.stagingDir(serverID))
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !fi.IsDir()) {
		return fmt.Errorf("%w for %s", ErrNoStagedImport, serverID)
	}
	if err != nil {
		return err
	}
	return m.swapStaged(serverID, true)
}

// DiscardStaged removes the server's staged import, if there is one.
func (m *Manager) DiscardStaged(_ context.Context, serverID string) error {
	if !validPathComponent(serverID) {
		return fmt.Errorf("%w: serverID=%q", ErrInvalidID, serverID)
	}
	return os.RemoveAll(m.stagingDir(serverID))
}

// stagingDir is where an import is extracted before it replaces
// <dataRoot>/<serverID>: a sibling on the same filesystem, so the swap is a
// rename. Deprovision removes it with the server (provision.serverDirs).
func (m *Manager) stagingDir(serverID string) string {
	return filepath.Join(m.dataRoot, serverID) + ".import"
}

// importArchive is the shared body of ImportArchive and ImportNodeArchive.
// limit/maxEntries come from the caller so the trust level is decided at the
// entry point and nowhere else — a single Manager serves both an untrusted
// upload and a trusted node transfer, so the ceiling cannot live on the struct.
func (m *Manager) importArchive(ctx context.Context, serverID, archivePath string, limit int64, maxEntries int) error {
	if err := m.stageArchive(ctx, serverID, archivePath, limit, maxEntries); err != nil {
		return err
	}
	return m.swapStaged(serverID, false)
}

// stageArchive extracts archivePath into the server's staging directory under
// the caller's ceilings (see importArchive), leaving /data alone.
func (m *Manager) stageArchive(ctx context.Context, serverID, archivePath string, limit int64, maxEntries int) error {
	if !validPathComponent(serverID) {
		return fmt.Errorf("%w: serverID=%q", ErrInvalidID, serverID)
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	format := sniffArchive(f)
	_ = f.Close()
	if format == formatUnknown {
		return errUnsupportedArchive
	}
	staging := m.stagingDir(serverID)
	// Clear leftovers from a previous crashed import, then extract into staging.
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return err
	}
	var exErr error
	switch format {
	case formatZip:
		exErr = unzipLimited(archivePath, staging, limit, maxEntries, nil, nil)
	case formatGzip:
		exErr = untargzLimited(ctx, archivePath, staging, limit, maxEntries, nil, nil)
	case formatTar:
		exErr = untarLimited(ctx, archivePath, staging, limit, maxEntries)
	}
	if exErr != nil {
		_ = os.RemoveAll(staging)
		return exErr
	}
	return nil
}

// swapStaged replaces <dataRoot>/<serverID> with its staging directory, which
// a successful extraction left there. Only now is the old world removed. A
// removal that fails part-way drops the staged files too — as a one-step
// import always did — unless keepStaged: a two-phase import keeps them, since
// they are the import and nothing else holds them.
func (m *Manager) swapStaged(serverID string, keepStaged bool) error {
	dst := filepath.Join(m.dataRoot, serverID)
	staging := m.stagingDir(serverID)
	// Read the target ownership BEFORE the swap: dst is what the game container
	// owns, and after the rename it is gone. Everything extracted here is
	// root-owned (this process runs as root in its container); itzg chowns its
	// mount at startup and hides that, Pumpkin does not — and its config seed is
	// skipped because the archive already contains pumpkin.toml, so the server
	// could not write its own world after a restore (audit 2026-08-27).
	uid, gid, haveOwner := ownerOfPath(dst)
	// Through the removeAll and rename seams, so a test can make either fail.
	if err := m.removeAll(dst); err != nil {
		if keepStaged {
			return fmt.Errorf("%w: %v", ErrSwapIncomplete, err)
		}
		_ = os.RemoveAll(staging)
		return err
	}
	if err := m.rename(staging, dst); err != nil {
		return fmt.Errorf("%w: %v", ErrSwapIncomplete, err)
	}
	if haveOwner {
		// Best-effort: the data is already in place. Failing here would trade
		// a fixable ownership annoyance for a lost world.
		_ = reownTree(dst, uid, gid)
	}
	return nil
}
