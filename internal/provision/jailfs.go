package provision

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// jail confines every file operation on a server's data dir to that directory
// via os.OpenRoot (Go 1.25+). os.Root's resolver (openat with O_NOFOLLOW on each
// component) refuses any path component that is a symlink escaping the root and
// returns "path escapes from parent", so a tenant who plants a symlink inside
// their own bind-mounted /data — the game container runs as uid 1000 with /data
// writable, and a custom jar runs arbitrary code there — can no longer redirect
// the root-owned writes, reads and chowns this package performs on FIXED paths
// at every start and wake (B01: server.properties, .mchost-patches, install
// manifests; B02: the Geyser and perf-preset seeds, level.dat and its backup,
// the voice chat config, the network render's paper-global.yml / velocity.toml
// / wiring receipt, and a proxy's forwarding.secret) out of <dataRoot>/<id>
// into another tenant's dir or the
// control-plane/agent filesystem (docker.sock, .env.prod, other tenants'
// worlds). This is the same primitive internal/files and internal/backup already
// jail with; see the sec-01 / rest:sec-01 findings. A symlink that resolves
// WITHIN the root is still followed (so a tenant's own in-dir link keeps
// working); only escapes are refused.
//
// The seed writers still hand what they create to the game uid (root-owned
// files/dirs under /data brick the game container's own writes — the 2026-07-20
// elmsmp and 2026-07-29 titanevents incidents), but the handoff now goes
// through root.Lchown, which neither follows the final component nor resolves
// outside the root — closing the residual chown-through-symlink escape
// internal/backup found in its own review round 3.
type jail struct {
	root *os.Root
}

// Ownership seams for the jail, mirroring internal/files/owner.go and
// internal/backup/ownership.go: os.Root.Chown/Lchown do not exist on Windows
// dev boxes and a test process cannot chown to a foreign uid even on Unix, so
// tests swap these to exercise the ownership contract on any OS.
var (
	jailOwnerOf = defaultJailOwnerOf
	jailLchown  = func(root *os.Root, name string, uid, gid int) error { return root.Lchown(name, uid, gid) }
)

// jailOwner is the uid/gid every entry the jail creates must carry, read once
// per operation. have is false when ownership cannot be determined (non-Unix)
// or when the data dir is itself root-owned — in both cases the jail behaves
// exactly as the pre-ownership-enforcement code did (no chown attempted), as the
// pre-jail path-based writers did through statOwner's own ok=false.
type jailOwner struct {
	uid  int
	gid  int
	have bool
}

// openJail opens dataDir as an os.Root. The data dir itself is created outside
// the jail (Provision's os.MkdirAll) — it is the root, and a root cannot create
// itself. A missing dataDir surfaces as an os.ErrNotExist-wrapping error, which
// read-only callers (ReadLevelName, ReadInstalled) treat as "nothing here".
func openJail(dataDir string) (*jail, error) {
	r, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	return &jail{root: r}, nil
}

func (j *jail) close() {
	if j != nil && j.root != nil {
		_ = j.root.Close()
	}
}

// ownerOf reads the target ownership from a jailed name (".", an existing file,
// …). 0:0 collapses to have=false: a root-owned data dir means itzg has not yet
// stamped the game uid onto it (brand-new server), where a chown is a harmless
// no-op — the same guard internal/files uses.
func (j *jail) ownerOf(name string) jailOwner {
	uid, gid, ok := jailOwnerOf(j.root, name)
	if !ok || (uid == 0 && gid == 0) {
		return jailOwner{}
	}
	return jailOwner{uid: uid, gid: gid, have: true}
}

// maxJailReadBytes is the default cap on a jailed read (readFile).
// server.properties, the install manifests, the voice chat config, the network
// render's files and forwarding.secret are all far under it; the cap stops a
// tenant from making a root-owned read pull an arbitrarily large (or, via a
// sparse file, effectively infinite) file into memory and OOM the
// control-plane/agent process that serves every other tenant on the node.
// level.dat is the exception: hardcore.go reads it with readFileMax at its own
// cap, levelnbt.MaxLevelDatBytes (16 MiB), because readFile would refuse a
// legitimate 1-16 MiB level.dat.
const maxJailReadBytes = 1 << 20 // 1 MiB

// readFile reads a jailed file. A path component that is a symlink escaping the
// root (absolute target, or ../ out of the data dir) is refused by os.Root's
// resolver with a non-ErrNotExist error, so a tenant cannot redirect the read to
// a platform secret or another tenant's file.
//
// It also refuses anything a tenant could weaponise into a DoS on the root-owned
// reader — all of the package's jailed readers depend on it (B02 routed
// forwarding.secret, the voice chat config and the network render through
// here):
//   - O_NONBLOCK so opening a FIFO the tenant planted returns immediately
//     instead of blocking the read (and PreStart, which holds the per-server
//     lock) forever waiting for a writer;
//   - a regular-file check so a FIFO/device/directory is rejected, not read;
//   - a size cap, checked off Stat and re-checked with a LimitReader, so an
//     oversized or sparse file is never pulled wholesale into memory.
//
// The cap is maxJailReadBytes; readFileMax takes it per call.
func (j *jail) readFile(rel string) ([]byte, error) {
	return j.readFileMax(rel, maxJailReadBytes)
}

// readFileMax is readFile with a caller-chosen size cap, for a file whose
// legitimate size exceeds the 1 MiB default — level.dat, capped at
// levelnbt.MaxLevelDatBytes (see maxJailReadBytes).
func (j *jail) readFileMax(rel string, limit int64) ([]byte, error) {
	f, err := j.root.OpenFile(rel, os.O_RDONLY|jailOpenNonblock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("jail: %s is not a regular file (mode %s)", rel, fi.Mode())
	}
	if fi.Size() > limit {
		return nil, fmt.Errorf("jail: %s is %d bytes, over the %d-byte cap", rel, fi.Size(), limit)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("jail: %s grew past the %d-byte cap while reading", rel, limit)
	}
	return b, nil
}

// exists reports whether a jailed name resolves to something, refusing symlink
// escapes (os.Root returns "path escapes from parent"). Any error other than
// "not found" is returned rather than folded into false.
func (j *jail) exists(rel string) (bool, error) {
	if _, err := j.root.Stat(rel); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// mkdirAllOwned creates rel and any missing parents through the root, handing
// each component it creates to the game uid and repairing a pre-existing
// component only when it is root-owned (our own leftover from before ownership
// enforcement — the titanevents class). rel is slash-separated and must not
// contain "." or ".." components.
func (j *jail) mkdirAllOwned(rel string, o jailOwner) error {
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		if part == "" {
			continue
		}
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		err := j.root.Mkdir(cur, 0o755)
		switch {
		case err == nil:
			if err := o.adopt(j, cur); err != nil {
				return err
			}
		case errors.Is(err, os.ErrExist):
			if err := o.repair(j, cur); err != nil {
				return err
			}
		default:
			return err
		}
	}
	return nil
}

// adopt hands an entry the jail just created to the game uid, a no-op when it
// already carries the right owner or when ownership is unknown.
func (o jailOwner) adopt(j *jail, name string) error {
	if !o.have {
		return nil
	}
	if uid, gid, ok := jailOwnerOf(j.root, name); ok && uid == o.uid && gid == o.gid {
		return nil
	}
	return jailLchown(j.root, name, o.uid, o.gid)
}

// repair fixes a PRE-EXISTING entry only when it is root-owned — that can only
// be a leftover from this package writing as root before the fix. An entry
// owned by any other uid is left alone.
func (o jailOwner) repair(j *jail, name string) error {
	if !o.have {
		return nil
	}
	uid, _, ok := jailOwnerOf(j.root, name)
	if !ok || uid != 0 {
		return nil
	}
	return jailLchown(j.root, name, o.uid, o.gid)
}

// writeOwnedAtomic writes content to rel through the root via a same-dir temp
// file plus rename, so a SIGKILL mid-write (a deploy restart can kill an
// in-flight wake at any point) never leaves a partial file, and hands the
// replacement to the game uid before the rename swaps the inode in. A failed
// chown aborts the write rather than publish a file the game container cannot
// write to (silent for days, then bricks a boot — incident 2026-07-20).
//
// The temp name is UNPREDICTABLE (crypto-random middle) and created with
// O_CREATE|O_EXCL through the root: a tenant cannot pre-plant it as a symlink to
// steer the write (the pre-jail predictable "<file>.tmp" was exactly that
// escape), and O_EXCL means we never write through an existing entry. os.Root
// also refuses a symlink component that escapes the root, so even a guessed name
// cannot redirect the write outside the data dir. The name keeps rel as its
// prefix so the temp always lands in the same directory as rel, and ends in
// ".tmp" so a leftover from a killed write still reads as a temp file.
func (j *jail) writeOwnedAtomic(rel string, content []byte, perm os.FileMode, o jailOwner) error {
	tmp := rel + ".mchost-" + randToken() + ".tmp"
	f, err := j.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = j.root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = j.root.Remove(tmp)
		return err
	}
	if o.have {
		if err := jailLchown(j.root, tmp, o.uid, o.gid); err != nil {
			_ = j.root.Remove(tmp)
			return err
		}
	}
	if err := j.root.Rename(tmp, rel); err != nil {
		_ = j.root.Remove(tmp)
		return err
	}
	return nil
}

// writeOwnedTrunc writes fixed content to rel through the root (O_CREATE|O_TRUNC)
// and hands it to the game uid. Used for the itzg proxy-protocol patch, whose
// payload is a constant and which is re-emitted on every wake — a symlink at rel
// that escapes the root is refused by os.Root's resolver, and a same-dir atomic
// dance buys nothing for a one-line fixed file (this mirrors the pre-jail
// os.WriteFile here, minus the symlink-follow).
//
// Like readFile it refuses what a tenant could weaponise into a wedge (B01 fix
// round 2): O_NONBLOCK so opening a FIFO planted at rel fails at once (ENXIO,
// no reader) instead of blocking — during PreStart the game container is
// stopped, so no reader ever comes, and the hang would hold the per-server lock
// with the server already counted as starting — plus a regular-file check, so
// a FIFO that does have a reader attached is still never written into.
func (j *jail) writeOwnedTrunc(rel string, content []byte, perm os.FileMode, o jailOwner) error {
	f, err := j.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|jailOpenNonblock, perm)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return fmt.Errorf("jail: %s is not a regular file (mode %s)", rel, fi.Mode())
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if o.have {
		if err := jailLchown(j.root, rel, o.uid, o.gid); err != nil {
			return err
		}
	}
	return nil
}

// createOwned creates rel as a NEW regular file through the root and hands it to
// the game uid. O_CREATE|O_EXCL is what makes it safe on a tenant-writable path:
// an entry already at rel — a file, a FIFO, or a symlink, dangling or not —
// fails the open with EEXIST instead of being followed or written into, so the
// write can only ever land in a file this call made. Anything that fails after
// the create removes that file again: a seed-once caller would otherwise take a
// half-written or still root-owned seed for the owner's own file on every later
// start and never repair it.
func (j *jail) createOwned(rel string, content []byte, perm os.FileMode, o jailOwner) error {
	f, err := j.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = j.root.Remove(rel)
		return err
	}
	if err := f.Close(); err != nil {
		_ = j.root.Remove(rel)
		return err
	}
	if o.have {
		if err := jailLchown(j.root, rel, o.uid, o.gid); err != nil {
			_ = j.root.Remove(rel)
			return err
		}
	}
	return nil
}

// seedOwned writes a seed-once file: content lands at rel only when nothing is
// there yet. An existing entry belongs to the server's owner and is left alone —
// that is how the seed writers (Geyser, perf preset) promise never to overwrite,
// or resurrect, the owner's config. Missing parent directories are created
// through the root and handed to the game uid (mkdirAllOwned); the file itself
// comes from createOwned, never written through an existing entry.
//
// "Nothing there" is decided by the root's own resolver: a symlink at rel or on
// a parent that escapes the data dir is an error, never "not found". The
// pre-jail os.Stat reported a DANGLING link as not found, and the seed was then
// written straight through it (rest:sec-01's secondary vector). A dangling link
// that stays inside the jail is not an escape; it fails the O_EXCL create with
// EEXIST, which is taken the seed-once way: something is there, leave it.
func (j *jail) seedOwned(rel string, content []byte, perm os.FileMode, o jailOwner) error {
	exists, err := j.exists(rel)
	if err != nil || exists {
		return err
	}
	if dir := path.Dir(rel); dir != "." {
		if err := j.mkdirAllOwned(dir, o); err != nil {
			return err
		}
	}
	if err := j.createOwned(rel, content, perm, o); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// writeOwnedFresh replaces rel with a brand-new regular file: whatever entry is
// at rel is unlinked first — never followed, never written into, whether it is a
// stale copy of ours or a symlink or FIFO a tenant planted on the name — and the
// new file comes from createOwned. For a file whose NAME is ours and whose
// content need not be swapped in atomically: hardcore's level.dat_mchost.bak,
// which the pre-jail os.WriteFile wrote through any link planted on that name.
func (j *jail) writeOwnedFresh(rel string, content []byte, perm os.FileMode, o jailOwner) error {
	if err := j.root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return j.createOwned(rel, content, perm, o)
}

// inheritOwner is the ownership a replacement written to rel must carry: the
// replaced file's own owner when there was one, the data dir's owner (itzg
// stamps the game uid on /data at first boot) for a brand-new file.
func (j *jail) inheritOwner(rel string, existed bool) jailOwner {
	if existed {
		return j.ownerOf(rel)
	}
	return j.ownerOf(".")
}

// singlePathSegment reports whether name is one plain path element — not empty,
// not "." or "..", no separator of either OS — so joining it onto a directory
// can only name a child of that directory. For a name that picks WHICH root to
// open (a proxy's server id), where the jail cannot help yet.
func singlePathSegment(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// randToken returns an unguessable hex token for temp-file names. crypto/rand
// effectively never fails; if it does, the O_EXCL create below simply errors on
// a collision rather than reusing a predictable name.
func randToken() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "x"
	}
	return hex.EncodeToString(b[:])
}
