package provision

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"mchost/internal/files"
	"mchost/internal/obs"
)

// OrphansDir is the directory a fresh create moves a leftover into, one in
// each root it guards: <dataRoot>/.orphans/<id>-<UTC yyyymmddTHHMMSSZ> for a
// data dir, <backupRoot>/.orphans/<id>-<...> for a backup dir. The free-tier
// reaper sets the backup it keeps aside into the backup root's one too, as
// <id>-reaped-<...> (DeprovisionKeepBackup).
//
// The leading dot keeps it out of every server's reach: files.ValidateServerID
// refuses a dot-prefixed id (and CreateServer requires a DNS label), so no
// server id maps onto it; and the node scripts that walk the root with a
// "$ROOT"/*/ glob (deploy/backup-offsite*.sh, deploy/fix-data-ownership.sh)
// skip dot entries. The offsite mirrors then look into the BACKUP root's
// .orphans on purpose, once per entry, to R2 orphans/<name>: a reaped free
// server's kept backup lands here at the reap, and its owner was promised an
// offsite copy. Its mode is orphansDirMode's.
const OrphansDir = ".orphans"

// orphansDirMode is the mode of OrphansDir in a root of this kind ("data" or
// "backup", planOrphanMove's kind). In the data root, 0700: what lands in it
// is another tenant's world, and nothing off the node reads it. In the backup
// root, 0755 — the mode of the per-id backup dirs beside it, whose archives
// taken on the node are 0644 (a move's arrive 0600 and stay so, see
// docs/ops/deploy.md §orphans) — because the offsite mirrors read it as the
// box's user, not root
// (deploy/backup-offsite*.sh run from that user's crontab on every box). At
// 0700 they could not list it: every reaped backup the reap email promises is
// kept off-box would have stayed off R2, paging ".orphans(unreadable)" nightly.
func orphansDirMode(kind string) fs.FileMode {
	if kind == "backup" {
		return 0o755
	}
	return 0o700
}

// orphanStampLayout is the UTC time suffix of a moved-aside leftover's name.
const orphanStampLayout = "20060102T150405Z"

// maxOrphanNameTries bounds the -2, -3, … suffixes orphanDest tries when the
// timestamped name is already taken (same id, same second). Reaching it means
// something is wrong with the directory or the clock, not that the create
// should overwrite anything.
const maxOrphanNameTries = 100

// ErrFreshPathNotDir: a fresh create found something other than a plain
// directory where it needs one — the new server's data or backup path, or
// .orphans. It is left in place for an operator and the create is refused.
var ErrFreshPathNotDir = errors.New("fresh provision: not a plain directory")

// errReapPathNotDir is ErrFreshPathNotDir for the reaper's set-aside
// (setAsideReapedBackup): the kept backup path, or .orphans, is not a plain
// directory, so the kept backup stays where it is.
var errReapPathNotDir = errors.New("reap: not a plain directory")

// aside says who is moving a leftover into OrphansDir, for the name it gets
// and the words its errors and ALERTs use: a fresh create claiming the id
// (freshAside), or the free-tier reaper setting aside the backup it keeps
// (reapAside).
type aside struct {
	op      string // prefix of a plain error
	refusal string // what an unfit path refuses, formatted with the id
	notDir  error  // what an unfit path's error wraps
	tag     string // between the id and the stamp in the name: <id><tag>-<stamp>
}

var (
	freshAside = aside{op: "fresh provision", refusal: "fresh create of %s refused", notDir: ErrFreshPathNotDir}
	reapAside  = aside{op: "reap", refusal: "the kept backup of %s was not set aside", notDir: errReapPathNotDir, tag: "-reaped"}
)

// checkServerID applies the API's own server-id rule (files.ValidateServerID)
// on the node, for the operations here that rename or remove directories by id
// — a fresh create's claim, a move target's Clear: exactly one clean path
// component; no leading dot, since the platform keeps its own state beside the
// data under dot names (.rcon's node key, .sftp, .tmp, .orphans itself); and
// none of the undotted residents of the data root — na-1 keeps the live
// cluster CA and certificates in <dataRoot>/cluster. Before this the node
// checked the first two only, so an id "cluster" that got this far would have
// moved the CA dir aside (orphan-guard review, M-6). One list, in one place:
// files.ValidateServerID is also what the API checks at create.
func checkServerID(op, id string) error {
	if err := files.ValidateServerID(id); err != nil {
		return fmt.Errorf("%s: %q is not a server id: %w", op, id, err)
	}
	return nil
}

// orphanAlert reports an event an operator has to look at: an "ALERT " log
// line (docs/ops/deploy.md names each one) and a Sentry event where SENTRY_DSN
// is set — the same shape as cmd/controlplane's rconAlert.
func orphanAlert(err error) {
	log.Printf("ALERT %v", err)
	obs.Capture(err)
}

// claimFreshDirs makes a server's two directories on this node safe for a
// server that is being created (ProvisionFresh): <dataRoot>/<id>, which its
// container mounts as /data, and <backupRoot>/<id>, whose archives the backup
// sweep adopts into that server's backup list (api.AdoptOrphanBackups) — a
// leftover there would hand the new owner the previous one's restore points,
// restorable and downloadable. A failed move leaves such a backup dir on its
// target; so does the free-tier reaper when it could not set the backup it
// keeps aside (DeprovisionKeepBackup), or on a node that predates that. Moving
// the files is only half of it on an agent node, which also keeps an
// in-memory index of the backups taken there that the sweep lists: that index
// is dropped by the caller, not here (clustersvc.NodeServer.Provision on a
// fresh create, and every deprovision — BackupOps.ForgetServer).
//
// The id is checked first (checkServerID): it names directories this function
// may rename. The API refuses a bad id long before this (files.ValidateServerID,
// api.ValidLabel); this is the backstop on the node.
//
// Then both roots are checked (planOrphanMove) before anything is renamed
// (orphanMove.apply): a refusal on the backup side must not follow a data dir
// already moved aside — the create is refused, so nothing may have moved
// (orphan-guard review, M-1). Only a root changing between the check and the
// rename — someone else writing there at that instant — can still stop the
// second rename after the first.
func (p *Provisioner) claimFreshDirs(id string) error {
	if err := checkServerID("fresh provision", id); err != nil {
		return err
	}
	now := p.now().UTC()
	type guarded struct{ root, kind string }
	roots := []guarded{{p.cfg.DataRoot, "data"}}
	if p.cfg.BackupRoot != "" {
		roots = append(roots, guarded{p.cfg.BackupRoot, "backup"})
	}
	var moves []*orphanMove
	defer func() {
		for _, m := range moves {
			m.r.Close()
		}
	}()
	for _, g := range roots {
		m, err := planOrphanMove(freshAside, g.root, g.kind, id, now)
		if err != nil {
			return err
		}
		if m != nil {
			moves = append(moves, m)
		}
	}
	for _, m := range moves {
		if err := m.apply(); err != nil {
			return err
		}
		orphanAlert(fmt.Errorf("orphan %s dir moved aside: %s -> %s", m.kind, m.id, filepath.Join(m.root, m.dst)))
	}
	return nil
}

// setAsideReapedBackup takes the backup the free-tier reaper keeps out of its
// id's path, on the node that holds it: <backupRoot>/<id> moves, whole, to
// <backupRoot>/.orphans/<id>-reaped-<UTC stamp> (-2, -3, … when taken) —
// DeprovisionKeepBackup's last step. Kept at <backupRoot>/<id>, it was
// mirrored to R2 worlds/<id> every night for good, and once the id was
// created again on another node the two nodes wrote that one key: the reaped
// owner's world overwrote the new owner's off-box copy, and an offsite restore
// of the new server would have restored the old one. From .orphans the mirror
// uploads it once, to orphans/<name> (deploy/backup-offsite*.sh), and a later
// create of the id on this node finds nothing under it.
//
// Nothing there, or an empty directory, is nothing to keep, and left as it is.
// Anything but a plain directory stays in place with an ALERT (planOrphanMove),
// like a fresh create's refusal. The same os.Root rules apply, so the rename
// cannot be walked out of the backup root. A reap is routine, so a successful
// set-aside is logged, not alerted.
func (p *Provisioner) setAsideReapedBackup(id string) error {
	if p.cfg.BackupRoot == "" {
		return nil
	}
	if err := checkServerID(reapAside.op, id); err != nil {
		return err
	}
	m, err := planOrphanMove(reapAside, p.cfg.BackupRoot, "backup", id, p.now().UTC())
	if err != nil || m == nil {
		return err
	}
	defer m.r.Close()
	if err := m.apply(); err != nil {
		return err
	}
	log.Printf("deprovision %s: the kept backup dir is set aside: %s -> %s (the offsite mirror uploads it once, to orphans/%s.tar.gz.gpg)",
		id, filepath.Join(m.root, m.id), filepath.Join(m.root, m.dst), filepath.Base(m.dst))
	return nil
}

// orphanMove is one leftover moved aside: planned by planOrphanMove, carried
// out by apply — for a fresh create once every root has been checked.
type orphanMove struct {
	r          *os.Root // open on root; the caller closes it
	a          aside
	root, kind string
	id         string
	dst        string // root-relative, under OrphansDir
}

// planOrphanMove checks <root>/<id> — the server's kind ("data" or "backup")
// dir — and says what moving it out of the id's path takes, changing nothing
// on disk (a says for whom: a fresh create, or the reaper — see aside):
//
//   - nothing there, or an empty directory: nothing (nil) — there is nothing
//     of anyone's in it;
//   - a directory with anything in it: a move, whole, to
//     <root>/.orphans/<id><a.tag>-<stamp> (-2, -3, … when that name is taken —
//     an earlier leftover is never overwritten or merged into), which apply
//     carries out;
//   - anything else — a symlink, a file, a junction: refused with an ALERT,
//     and left where it is. Moving it aside and building a fresh directory
//     over it would bury the one thing an operator needs to look at.
//
// Every step goes through an os.Root on <root>, so neither the stat, the
// emptiness check nor the rename can be walked out of <root> by a symlink.
// Same filesystem, so the rename is instant whatever the leftover's size.
func planOrphanMove(a aside, root, kind, id string, now time.Time) (*orphanMove, error) {
	r, err := os.OpenRoot(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // no root yet, so nothing in it (Provision's MkdirAll creates the data root)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: open %s: %w", a.op, root, err)
	}
	keep := false
	defer func() {
		if !keep {
			r.Close()
		}
	}()
	path := filepath.Join(root, id)
	fi, err := r.Lstat(id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: stat %s: %w", a.op, path, err)
	}
	if fi.Mode().Type() != fs.ModeDir {
		err := fmt.Errorf("%w: %s: %s is %s — left in place for an operator", a.notDir, fmt.Sprintf(a.refusal, id), path, describeEntry(fi.Mode()))
		orphanAlert(err)
		return nil, err
	}
	empty, err := dirIsEmpty(r, id)
	if err != nil {
		return nil, fmt.Errorf("%s: read %s: %w", a.op, path, err)
	}
	if empty {
		return nil, nil
	}
	dst, err := orphanDest(a, r, root, id, now)
	if err != nil {
		return nil, err
	}
	keep = true
	return &orphanMove{r: r, a: a, root: root, kind: kind, id: id, dst: dst}, nil
}

// apply moves the planned leftover aside, creating OrphansDir first when it is
// missing, with orphansDirMode for the root it is in. Saying where it went is
// the caller's: a fresh create ALERTs, the reaper logs.
func (m *orphanMove) apply() error {
	mode := orphansDirMode(m.kind)
	if err := m.r.Mkdir(OrphansDir, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s: create %s: %w", m.a.op, filepath.Join(m.root, OrphansDir), err)
	}
	if _, err := orphansDirMissing(m.a, m.r, m.root, m.id); err != nil {
		return err
	}
	// Set, not only created with: the umask may take bits Mkdir was given, and
	// a backup root's .orphans an earlier build made 0700 is still unreadable
	// to the offsite mirror (orphansDirMode). orphansDirMissing has just
	// checked it is a plain directory, not a link out of the root.
	if err := m.r.Chmod(OrphansDir, mode); err != nil {
		return fmt.Errorf("%s: chmod %s: %w", m.a.op, filepath.Join(m.root, OrphansDir), err)
	}
	if err := m.r.Rename(m.id, m.dst); err != nil {
		return fmt.Errorf("%s: move %s aside to %s: %w", m.a.op, filepath.Join(m.root, m.id), filepath.Join(m.root, m.dst), err)
	}
	return nil
}

// orphansDirMissing reports whether <root>/OrphansDir does not exist yet. One
// that exists must be a plain directory — anything else there refuses the
// move (with an ALERT), since a leftover moved "into" a symlink or a file
// could land anywhere.
func orphansDirMissing(a aside, r *os.Root, root, id string) (bool, error) {
	fi, err := r.Lstat(OrphansDir)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s: stat %s: %w", a.op, filepath.Join(root, OrphansDir), err)
	}
	if fi.Mode().Type() != fs.ModeDir {
		err := fmt.Errorf("%w: %s: %s is %s, so the leftover at %s cannot be moved aside — fix it by hand", a.notDir, fmt.Sprintf(a.refusal, id), filepath.Join(root, OrphansDir), describeEntry(fi.Mode()), filepath.Join(root, id))
		orphanAlert(err)
		return false, err
	}
	return false, nil
}

// orphanDest returns the root-relative name the leftover id will move to: a
// free name under OrphansDir (orphansDirMissing's rules apply),
// <id><a.tag>-<stamp>[-n]. It creates nothing: apply makes OrphansDir when it
// is missing, and then every name in it is free.
func orphanDest(a aside, r *os.Root, root, id string, now time.Time) (string, error) {
	missing, err := orphansDirMissing(a, r, root, id)
	if err != nil {
		return "", err
	}
	base := id + a.tag + "-" + now.Format(orphanStampLayout)
	if missing {
		return filepath.Join(OrphansDir, base), nil
	}
	for n := 1; n <= maxOrphanNameTries; n++ {
		name := base
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}
		rel := filepath.Join(OrphansDir, name)
		_, err := r.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			return rel, nil
		}
		if err != nil {
			return "", fmt.Errorf("%s: stat %s: %w", a.op, filepath.Join(root, rel), err)
		}
	}
	return "", fmt.Errorf("%s: no free name for %s under %s after %d tries", a.op, base, filepath.Join(root, OrphansDir), maxOrphanNameTries)
}

// removeUnder removes <root>/<name> and everything in it through an os.Root on
// root, so a symlink swapped in at name cannot aim the delete outside root. A
// missing root or entry is nothing to remove. ProvisionFresh uses it to take
// back the data dir of a create that failed after the claim.
func removeUnder(root, name string) error {
	r, err := os.OpenRoot(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer r.Close()
	return r.RemoveAll(name)
}

// dirIsEmpty reports whether the directory name (relative to r) has no entries.
// It reads at most one.
func dirIsEmpty(r *os.Root, name string) (bool, error) {
	f, err := r.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if _, err := f.ReadDir(1); err != nil {
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

// describeEntry names a non-directory entry for an operator-facing message.
func describeEntry(m fs.FileMode) string {
	switch {
	case m&fs.ModeSymlink != 0:
		return "a symlink"
	case m.IsRegular():
		return "a regular file"
	default:
		return fmt.Sprintf("not a plain directory (mode %v)", m)
	}
}
