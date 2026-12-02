package files

import (
	"errors"
	"os"
	"strings"
)

// Ownership of what this package creates.
//
// The control-plane and agent processes run as root inside their containers,
// while a server's data dir is bind-mounted into the game container, which runs
// as its own uid (1000 for itzg images, 2613 for Pumpkin). So every directory
// and file this package creates lands owned by root unless we hand it back —
// and a root-owned DIRECTORY under /data is silently fatal: the game container
// can still read our files, but it can no longer create anything inside that
// directory. Incident 2026-07-29 (titanevents): the first mod upload created
// /data/mods, so every later Modrinth install by the game container died with
// AccessDeniedException on "<jar>.download". The server would not boot, and the
// owner could not fix it from the panel either, because the fix went through
// the same blocked path.
//
// The rule below is therefore: everything we create is handed to whoever owns
// the server's data dir, and a pre-existing entry we touch is repaired if it is
// root-owned (i.e. our own leftover from before this fix).
//
// Seams: tests swap these to exercise the ownership contract on any OS —
// os.Chown does not exist on Windows dev boxes, and a test process cannot chown
// to a foreign uid even on Unix.
var (
	ownerOf = defaultOwnerOf
	chownAt = func(r *os.Root, name string, uid, gid int) error { return r.Chown(name, uid, gid) }
)

// jailOwn is the uid/gid every entry under a server's data dir must carry,
// read once per operation from the jail root itself. have is false when
// ownership cannot be determined (non-Unix) or when the data dir is itself
// root-owned — in both cases this package behaves exactly as it did before
// ownership enforcement existed.
type jailOwn struct {
	uid  int
	gid  int
	have bool
}

// jailOwner reads the target ownership from the jail root ("."), which itzg
// chowns to the game uid on every boot.
func jailOwner(root *os.Root) jailOwn {
	uid, gid, ok := ownerOf(root, ".")
	if !ok || (uid == 0 && gid == 0) {
		return jailOwn{}
	}
	return jailOwn{uid: uid, gid: gid, have: true}
}

// adopt hands an entry we just created to the game uid. It is a no-op when the
// entry already carries the right owner (the common case on a dev box, where
// this process is not root).
func (o jailOwn) adopt(root *os.Root, name string) error {
	if !o.have {
		return nil
	}
	if uid, gid, ok := ownerOf(root, name); ok && uid == o.uid && gid == o.gid {
		return nil
	}
	return chownAt(root, name, o.uid, o.gid)
}

// repair fixes a PRE-EXISTING entry, but only when it is root-owned — that can
// only be a leftover from this package writing as root before the fix. An entry
// owned by any other uid is left alone: a Pumpkin tree (2613) or anything the
// game itself created is not ours to reassign.
func (o jailOwn) repair(root *os.Root, name string) error {
	if !o.have {
		return nil
	}
	uid, _, ok := ownerOf(root, name)
	if !ok || uid != 0 {
		return nil
	}
	return chownAt(root, name, o.uid, o.gid)
}

// mkdirAllOwned is os.Root.MkdirAll plus ownership: each component it creates is
// adopted, and each component that already existed is repaired if root-owned.
// rel must be a CleanRel result (slash-separated, no "." or ".." components).
func mkdirAllOwned(root *os.Root, rel string, o jailOwn) error {
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		err := root.Mkdir(cur, 0o755)
		switch {
		case err == nil:
			if err := o.adopt(root, cur); err != nil {
				return err
			}
		case errors.Is(err, os.ErrExist):
			// A non-directory sitting where a directory must be is a real,
			// caller-facing collision — never a silent success, as it was
			// with MkdirAll — and (re-review Minor 5) the SAME shape Mkdir's
			// own final-component check already answers with
			// ErrDestinationExists (files.go): a file blocking the LAST path
			// segment ("mkdir afile.txt") and a file blocking an EARLIER one
			// ("mkdir afile.txt/sub", handled here since every component but
			// the last one is a PARENT walked by this function) are the
			// identical mistake and must not get two different answers — an
			// earlier version of this line returned the raw, unmapped os
			// error instead, which internal/api's fileErr has no case for
			// and falls through to Internal/500.
			if fi, serr := root.Stat(cur); serr == nil && !fi.IsDir() {
				return ErrDestinationExists
			}
			if err := o.repair(root, cur); err != nil {
				return err
			}
		default:
			return err
		}
	}
	return nil
}

// mkdirParentsOwned creates the parent directories of rel, if any. Mirrors the
// "if i := strings.LastIndexByte(rel, '/'); i > 0" guard the write paths used
// before ownership enforcement.
func mkdirParentsOwned(root *os.Root, rel string, o jailOwn) error {
	i := strings.LastIndexByte(rel, '/')
	if i <= 0 {
		return nil
	}
	return mkdirAllOwned(root, rel[:i], o)
}
