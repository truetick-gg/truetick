package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"mchost/internal/obs"
	"mchost/internal/rcon"
)

// rconCredentials is what this node dials its own servers' RCON with (api-01):
// the node key and the data root that holds the salt of each RCON port
// assignment — together they give every container's own password — plus the
// node-wide dataPlane.rconPassword for containers created before per-server
// passwords. rcon.DialServer tries the latter only when a server rejects the
// derived password, or when its port has no salt. DataRoot is the one
// newProvisionConfig hands the provisioner, so both ends read the same salts.
func (c config) rconCredentials() rcon.Credentials {
	return rcon.Credentials{Key: c.DataPlane.rconKey, DataRoot: c.DataPlane.DataRoot, Legacy: c.DataPlane.RconPassword}
}

// loadRconKey loads this node's RCON key into cfg, creating it on first start at
// <dataRoot>/.rcon/key (rcon.KeyPath) — beside the data it protects, on the
// host bind mount, so it survives redeploys. main() calls it once, for the two
// modes that provision containers and dial them (control and agent); edge and
// frontproxy return before it.
//
// A DAMAGED key file (rcon.ErrKeyDamaged: it exists but holds no key — a stray
// or hostile write, a hand edit) is moved aside to key.damaged-<UTC time> and
// replaced with a new key, loudly: an ALERT log line, and a Sentry event where
// SENTRY_DSN is set.
// Failing the start instead would, on the control node, take the API, the panel
// and billing down for the sake of one feature, and would hand anyone who can
// get the platform to overwrite that file a way to keep the control plane down
// after the next deploy. The new key costs RCON (console, live stats, save-all
// before a stop or a backup) to the servers already running on this node until
// each one's next start recreates it with its new password — the runbook's
// manual recovery (docs/ops/deploy.md §rcon-per-server), done at once. Any
// other error means the key could not be read at all, which says nothing about
// the key itself, so it still fails the start.
//
// A MISSING key where port salts exist costs exactly the same, so it is just as
// loud (delta review, rcon-key-missing-silent): the key is created as on a
// fresh node, and an ALERT names how many salts it orphans. A fresh node has
// none and stays quiet. The key goes missing by hand, or when .rcon is restored
// or copied without it (only the port-* files, say); either way the runbook's
// restart wave has to follow. A copy that skips dot entries (`cp -a data/* …`)
// loses the whole .rcon, salts included, so it looks like a fresh node and
// gives no ALERT (docs/ops/deploy.md §rcon-per-server covers that case).
//
// A <dataRoot>/.rcon that is not this node's RCON state dir (rcon.ErrStateDir:
// a server's data dir, a symlink, a directory another user owns) FAILS the
// start, with an ALERT (delta review, rcon-dir-precheck). Unlike a damaged key
// there is no safe way on: a key read from or written to such a directory is
// one its owner can read or replace, and starting without a key would put
// every server of the node back on the shared legacy password at its next
// start. The Sentry event is best effort here — main exits on the returned
// error before the deferred flush — so the log line and the crash-looping
// service are what an operator can rely on.
func loadRconKey(cfg *config) error {
	path := rcon.KeyPath(cfg.DataPlane.DataRoot)
	_, statErr := os.Lstat(path)
	key, err := rcon.LoadOrCreateKey(path)
	if errors.Is(err, rcon.ErrKeyDamaged) {
		aside := path + ".damaged-" + time.Now().UTC().Format("20060102T150405Z")
		if rerr := os.Rename(path, aside); rerr != nil {
			return fmt.Errorf("%w; moving it aside failed: %v", err, rerr)
		}
		rconAlert(fmt.Errorf("rcon key replaced with a new one: %w; the damaged file is kept at %s; servers already running on this node have no platform RCON (console, live stats, save-all) until each one's next start", err, aside))
		key, err = rcon.LoadOrCreateKey(path)
	}
	if errors.Is(err, rcon.ErrStateDir) {
		rconAlert(fmt.Errorf("rcon state dir refused, this process will not start: %w", err))
		return err
	}
	if err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) {
		if n := rcon.SaltCount(cfg.DataPlane.DataRoot); n > 0 {
			rconAlert(fmt.Errorf("rcon key was missing and has been recreated; %d port salts exist, so servers already running on this node have no platform RCON (console, live stats, save-all) until each one's next start", n))
		}
	}
	cfg.DataPlane.rconKey = key
	return nil
}

// rconAlert reports a node RCON key event an operator has to act on: an
// "ALERT " log line — the runbook names each one — and a Sentry event where
// SENTRY_DSN is set.
func rconAlert(err error) {
	log.Printf("ALERT %v", err)
	obs.Capture(err)
}
