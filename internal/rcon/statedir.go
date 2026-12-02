package rcon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrStateDir is returned when <dataRoot>/.rcon — where the node key and the
// port salts live — exists but is not this node's RCON state directory: a
// symlink, not a directory, not private to this process's user, or holding
// something this package never writes. The node key is then neither read from
// it nor written to it (delta review, rcon-dir-precheck).
//
// The case this exists for: a server whose id is ".rcon", created through the
// raw API before files.ValidateServerID refused a leading dot, has
// <dataRoot>/.rcon as its /data. Its tenant owns that directory once itzg
// chowns it on first boot, so they could replace the key and the salts with
// values they chose and then compute every per-server password on the node.
var ErrStateDir = errors.New("rcon: not this node's RCON state dir")

// stateMarker names the file that marks a directory as this node's RCON state
// directory. It is written when the directory is created (or adopted, below),
// so a later start can tell the directory from one somebody else made without
// listing it every time.
const stateMarker = "mchost-rcon-state"

// stateMarkerContent is what the marker says to whoever finds it.
const stateMarkerContent = "This directory is the node's RCON state: the node key and the RCON port salts\n" +
	"(internal/rcon). Keep it root-owned, mode 0700. See docs/ops/deploy.md, section rcon-per-server.\n"

// prepareStateDir checks that dir is this node's RCON state directory before
// anything is written to it, read from it as the node key, or removed from it:
//
//   - it must be a real directory, not a symlink (whoever placed a symlink
//     chose where the key would land);
//   - on Unix it must belong to this process's user and be closed to group and
//     others (the directory is made 0700; Provision makes every server's data
//     dir 0755, and itzg hands it to the game uid on first boot);
//   - it must carry the marker. A directory without one — just created here,
//     or written before the marker existed — is adopted, and marked, only if
//     everything in it is something this package writes (isStateEntry): a
//     server's data dir holds server.properties, a world, and so on.
//
// With create, a missing dir is made (0700) and then marked; without, a missing
// dir is returned as an error wrapping os.ErrNotExist.
func prepareStateDir(dir string, create bool) error {
	fi, err := os.Lstat(dir)
	if create && errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	refuse := func(why string) error {
		return fmt.Errorf("%w: %s %s; refusing to keep the node RCON key or salts there (docs/ops/deploy.md §rcon-per-server)", ErrStateDir, dir, why)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return refuse("is a symlink")
	}
	if !fi.IsDir() {
		return refuse("is not a directory")
	}
	if why := notPrivate(fi); why != "" {
		return refuse(why)
	}
	marker := filepath.Join(dir, stateMarker)
	mi, err := os.Lstat(marker)
	if err == nil {
		if !mi.Mode().IsRegular() {
			return refuse("has a " + stateMarker + " that is not a regular file")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !isStateEntry(e.Name()) {
			return refuse(fmt.Sprintf("holds %q, which the RCON state never has (a server's data dir?)", e.Name()))
		}
	}
	return writeMarker(marker)
}

// isStateEntry reports whether name is something this package puts in the
// state directory: the key, a damaged key moved aside (cmd/controlplane's
// loadRconKey), a port salt, the marker, or the temp file installFile writes
// before renaming or linking it into place (left behind only by a crash).
func isStateEntry(name string) bool {
	switch {
	case name == "key", name == stateMarker, strings.HasPrefix(name, "key.damaged-"):
		return true
	case strings.HasPrefix(name, "port-"):
		_, err := strconv.Atoi(strings.TrimPrefix(name, "port-"))
		return err == nil
	case strings.HasPrefix(name, ".key-"), strings.HasPrefix(name, ".port-"):
		return true
	}
	return false
}

// writeMarker creates the marker, unless a racing process already has.
func writeMarker(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, werr := f.WriteString(stateMarkerContent)
	return errors.Join(werr, f.Close())
}
