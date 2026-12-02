package backup

import (
	"io/fs"
	"log"
	"os"
	"path/filepath"
)

// chownPath is a seam: os.Chown does not exist on Windows dev boxes, and a test
// process cannot chown to a foreign uid even on Unix. Same pattern as
// internal/files/owner.go.
//
// This is the seam for chowning an ABSOLUTE path outside any jail — the
// staging-dir restore path (ImportArchive, via reownTree) and Restore, both
// of which chown a tree this package just created and emptied itself, so
// following symlinks is not a concern there (nothing under it can already be
// a tenant-planted one). ExtractArchive does NOT use this: see lchownRoot.
var chownPath = func(path string, uid, gid int) error { return os.Chown(path, uid, gid) }

// lchownRoot is chownPath's counterpart for a JAILED chown: it routes through
// an *os.Root on a name relative to it, via Lchown rather than Chown.
//
// ExtractArchive chowns entries inside a LIVE, tenant-controlled directory,
// where chownPath's os.Chown on an absolute path is exactly the residual
// escape review round 3 found: os.Chown follows symlinks, so a tenant-planted
// "plugins/evil -> /anything" — combined with the explicit-directory branch
// treating a refused (EEXIST'd) Mkdir as success — chowned an arbitrary
// out-of-root path as root, no race required. root.Lchown neither follows
// the final path component nor resolves outside root, closing both halves at
// once. Package-level var so tests can swap it, same as chownPath/ownerOfPath.
var lchownRoot = func(root *os.Root, name string, uid, gid int) error {
	return root.Lchown(name, uid, gid)
}

// ownerOfPath reports the uid/gid of path. Returns ok=false where the platform
// does not model it (Windows) or the information is unavailable.
var ownerOfPath = defaultOwnerOfPath

// reownTree hands an entire restored tree back to the uid/gid that owns the
// server's data dir.
//
// Why it is needed: the control-plane and agent run as root inside their
// containers, so everything this package writes lands root-owned — and after a
// restore that is the whole tree. itzg images hide this by chowning their mount
// at startup. Pumpkin never does, and its config seed is skipped when
// pumpkin.toml already exists, which it does because the archive contained it.
// The result was a restore that reported success and a server that could not
// write its own world at the next start (audit 2026-08-27).
//
// uid/gid < 0 means "unknown" and is a no-op — the same choice
// internal/files makes: changing nothing beats guessing a uid and locking the
// tenant out of their own files.
//
// Best-effort by design: the data is already in place and correct by the time
// this runs. Failing the restore over a uid would trade a fixable annoyance for
// a lost world.
func reownTree(root string, uid, gid int) error {
	if uid < 0 || gid < 0 {
		return nil
	}
	failures := 0
	err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if cerr := chownPath(p, uid, gid); cerr != nil {
			failures++
		}
		return nil
	})
	if err != nil {
		log.Printf("backup: reown %s: walk failed: %v (data is in place; ownership may need a manual fix)", root, err)
		return nil
	}
	if failures > 0 {
		log.Printf("backup: reown %s: %d entries could not be chowned to %d:%d — "+
			"a non-itzg core (e.g. Pumpkin) may not be able to write its world", root, failures, uid, gid)
	}
	return nil
}
