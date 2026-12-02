package provision

import (
	"bytes"
	"errors"
	"os"
	"strings"

	"mchost/internal/mcver"
	"mchost/internal/store"
)

// server.properties is otherwise written by us only where an invariant
// demands it (all ordinary properties flow through itzg env).
// accepts-transfers is one such case: WE never emit an env for it, and the
// server rewrites the file with the vanilla default (false) on every run, so
// a seed-once write would be reverted by the first boot. Enforce-each-boot
// (Provision + EnsureCurrent → lifecycle PreStart) is the only semantics that
// survives; the flag therefore can never drift while a server sleeps. Limbo's
// Transfer landing depends on it (spec 2026-07-14-wake-limbo-design §5).
//
// Correction (whole-branch review I1, 2026-08-17): this comment used to say
// "itzg has no env for it". That is no longer true of the image we run —
// itzg/minecraft-server:latest ships files/property-definitions.json with
// {"accepts-transfers": {"env": "ACCEPTS_TRANSFERS"}} (opened directly,
// 2026-08-17). The technique still works, but for a narrower reason: itzg's
// in-container pass only touches a property whose env var is actually SET
// (mc-image-helper SetPropertiesCommand: `if (envValue != null)`), and we set
// none for this key. Anything else copying this technique must check that
// same condition for ITS key — writeBackendNetworkConfig's online-mode does
// have an env we emit, which is why the network case is forced in BuildEnv
// instead (see networkOwnsOnlineMode).

// Legacy ownership seam. Every writer and reader in a server's data dir goes
// through the jail (jailfs.go), which owns its own root.Lchown seam
// (jailLchown/jailOwnerOf): B01/B02 migrated the seed writers and removed the
// path-based statOwner/chownToDataOwner/atomicWriteOwned, and B03 moved the
// Pumpkin writers onto the jail as well (they use only chownSupported below).
// chownFile — os.Chown, which FOLLOWS a symlink — must not gain a caller on a
// data-dir path. Ownership matters because a file we write as root (in the
// control-plane and agent containers) must be handed to the game uid or the
// game container cannot rewrite it. Tests swap these to exercise the ownership
// contract on any OS: os.Chown is unavailable on Windows, and a test process
// cannot chown to a foreign uid anyway.
var (
	chownFile = os.Chown
	// chownSupported gates callers that chown to a FIXED uid/gid (e.g.
	// writePumpkinConfigSeed's 2613:2613) rather than one read from disk. The
	// jailed writers already no-op on non-Unix through jailOwnerOf's ok=false;
	// a fixed-uid caller has no such natural gate and must check this before
	// ever chowning (the jail's Lchown for Pumpkin — pumpkinOwner), or it
	// hard-fails on Windows dev boxes with "not supported by windows".
	chownSupported = defaultChownSupported
)

// acceptsTransfersEligible reports whether srv's server.properties should
// have accepts-transfers enforced: Paper-family or vanilla, at or above the
// MC 1.20.5+ Transfer-packet floor. Empty Type (store defaults new servers to
// "PAPER") is not covered here and stays ineligible — fail-closed.
func acceptsTransfersEligible(srv store.Server) bool {
	switch strings.ToUpper(srv.Type) {
	case "PAPER", "PURPUR", "VANILLA":
	default:
		return false
	}
	return mcver.AtLeast(srv.Version, 1, 20, 5)
}

// writeAcceptsTransfers enforces accepts-transfers=true in dataDir's
// server.properties for eligible servers, preserving every other line
// byte-for-byte. No-op for ineligible servers (the file is never created or
// touched for them).
//
// This runs on every wake (Provision + EnsureCurrent → lifecycle PreStart),
// so it must be both a no-op when nothing changed and safe to interrupt: a
// deploy restart can SIGKILL an in-flight wake at any point, and a
// truncate-then-write (os.WriteFile on an existing path) caught mid-write
// would leave a truncated/empty server.properties, destroying any edits the
// owner made via SFTP/file-manager. Skipping the write entirely when the
// content already matches avoids that window on the (overwhelmingly common)
// steady-state boot; when a write IS needed, it goes through a same-dir
// temp-file-plus-rename so the target path only ever sees the old bytes or
// the fully-written new bytes, never a partial write.
func writeAcceptsTransfers(srv store.Server, dataDir string) error {
	if !acceptsTransfersEligible(srv) {
		return nil
	}
	// Every read and write goes through the jail (os.OpenRoot): a tenant who
	// symlinks server.properties (or the old predictable server.properties.tmp)
	// out of their data dir can no longer steer our root-owned read/write/chown
	// to a platform secret or another tenant's file (finding sec-01).
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()

	var orig []byte
	var lines []string
	if b, err := j.readFile("server.properties"); err == nil {
		orig = b
		lines = strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out := make([]string, 0, len(lines)+1)
	replaced := false
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "accepts-transfers=") {
			if replaced {
				continue
			}
			ln = "accepts-transfers=true"
			replaced = true
		}
		out = append(out, ln)
	}
	if !replaced {
		out = append(out, "accepts-transfers=true")
	}
	content := []byte(strings.Join(out, "\n") + "\n")
	if orig != nil && bytes.Equal(content, orig) {
		return nil
	}
	// rename swaps the inode, so the replacement carries OUR uid unless we hand
	// it back first. Inherit from the file being replaced; for a fresh file the
	// data dir decides (itzg owns it as the game uid). A failed chown aborts the
	// write rather than publishing a file the game server cannot write to —
	// that failure mode is silent for days and then bricks a boot (incident
	// 2026-07-20, elmsmp).
	owner := "server.properties"
	if orig == nil {
		owner = "."
	}
	return j.writeOwnedAtomic("server.properties", content, 0o644, j.ownerOf(owner))
}
