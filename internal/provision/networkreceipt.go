package provision

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
)

// networkWiringReceiptName is the file the wiring render leaves in a server's
// data dir to record that IT — not the owner — put the Velocity wiring into
// that server's config, so the detach path can take back exactly what it gave
// and nothing else.
//
// Why a file of our own instead of the marker comments this arc shipped with
// (spec §3.3, "Поправка 2026-08-18"): the markers do not survive. Paper
// re-serialises config/paper-global.yml from its own object graph on every
// load and drops our comments (measured on DEV: zero markers in the file
// before a detach, block otherwise intact), and Velocity's night-config does
// the same to velocity.toml whenever an autosave or a config-version migration
// rewrites it. Ownership keyed on a comment is therefore ownership that
// evaporates on the first boot, and the detach became a silent no-op.
//
// Why not "the structural anchor alone is proof", i.e. treat any
// proxies.velocity branch as ours: that branch is not rare, it is universal.
// Paper seeds it into every paper-global.yml it writes (enabled:false,
// online-mode:true, an empty secret — see testdata/paper-global-live.yml), and we
// publish a guide (web/content/guides/external-velocity-proxy.md) telling
// owners to fill it in by hand with an EXTERNAL proxy's secret for a server
// that is in no network of ours. Those servers take the unwire path on every
// start, so "any branch is ours" would delete a documented, shipped
// configuration on every restart. The structural anchor is how the block is
// LOCATED (identically to the render, so the two cannot drift); the receipt is
// how ownership is PROVEN.
//
// It lives inside the data dir on purpose. The dir is the unit that gets
// backed up and restored, so a restore brings the receipt and the wiring it
// describes back together rather than resurrecting one without the other. The
// name is dot-prefixed to stay out of the way, and the file explains itself to
// whoever finds it in the file manager.
const networkWiringReceiptName = ".mchost-network-wiring.json"

// networkWiringReceiptNote is written into every receipt: whoever opens this
// file in the panel's file manager gets the answer without having to ask
// support (and the honest consequence of deleting it).
//
// It used to say the receipt is removed "when it leaves" the network (fix wave
// 2, M6). It is not: removal happens on the unwire, which hangs off the
// PRE-START step, so it lands on the next start after leaving — for a sleeping
// metered backend that can be days away, or never until something wakes it. A
// note describing a moment that has already passed is worse than no note: the
// owner reads a still-present file as proof the detach did not work.
const networkWiringReceiptNote = "Written by truetick when this server joined a server network. " +
	"It records which wiring we added to your config so that leaving the network takes back exactly that and nothing else. " +
	"It is removed the next time the server starts after it leaves a network, so on a sleeping server it can outlive the membership it describes. " +
	"Deleting it leaves the Velocity forwarding block in place for you to clean up by hand."

// networkWiringReceipt is the record itself. No secret is stored — only a
// fingerprint of the one we wrote, which is enough to tell "the block on disk
// is still the one we rendered" from "the owner has re-pointed it at a proxy
// of their own" without putting a second copy of a credential on disk.
type networkWiringReceipt struct {
	Note string `json:"note"`
	// NetworkID / ProxyID are diagnostics for whoever is reading a box: which
	// network this server was wired into, and through which proxy.
	NetworkID string `json:"network_id,omitempty"`
	ProxyID   string `json:"proxy_id,omitempty"`
	// SecretSHA256 fingerprints the forwarding secret written into the backend's
	// proxies.velocity branch. Empty on a proxy's own receipt (it has no such
	// block) and on a receipt we could not read back.
	SecretSHA256 string `json:"secret_sha256,omitempty"`
	// Members are the [servers] keys the proxy render wrote — the same names
	// isOwnedTOMLLine reconciles by, so the unwire can find them with the
	// markers gone.
	Members []string `json:"members,omitempty"`
}

// secretFingerprint is the one-way form of a forwarding secret we keep. sha256
// because it is what the standard library gives us for free and the comparison
// only has to be stable, not cryptographically agile.
func secretFingerprint(secret []byte) string {
	sum := sha256.Sum256(secret)
	return hex.EncodeToString(sum[:])
}

// readNetworkWiringReceipt returns the receipt in dataDir and whether one is
// there at all.
//
// A receipt that is there but unusable — unparsable, or unreadable for any
// reason other than "not there" — still answers the ownership question, because
// nothing but this render writes that filename. It comes back as present with
// empty fields (no fingerprint, no member names), which makes the caller fall
// back to the structural anchor alone. Failing the server's start over a
// bookkeeping file would be the wrong trade; so would forgetting wiring we know
// we performed.
//
// The read goes through the jail (os.OpenRoot, jailfs.go), like every access to
// the receipt: it sits in the tenant's own data dir, and the pre-jail
// os.ReadFile followed a symlink planted on it out of that dir, or parked on a
// FIFO (sec-01). Either is now one more "there but unusable" receipt.
func readNetworkWiringReceipt(dataDir string) (networkWiringReceipt, bool) {
	j, err := openJail(dataDir)
	if err != nil {
		return networkWiringReceipt{}, !errors.Is(err, os.ErrNotExist)
	}
	defer j.close()
	b, err := j.readFile(networkWiringReceiptName)
	if err != nil {
		return networkWiringReceipt{}, !errors.Is(err, os.ErrNotExist)
	}
	var r networkWiringReceipt
	if err := json.Unmarshal(b, &r); err != nil {
		return networkWiringReceipt{}, true
	}
	return r, true
}

// writeNetworkWiringReceipt records r in dataDir, skipping the write when the
// file already says exactly this (the same "no needless rewrite" contract every
// other writer in this package keeps — a receipt rewritten on every wake would
// be noise in the owner's file listing and in every backup diff).
//
// Written BEFORE the wiring it describes, not after: a crash between the two
// leaves a receipt for wiring that is not there (harmless — the unwire finds
// nothing of ours to cut and drops the receipt), never wiring with no receipt
// (which is the silent-no-op detach this whole mechanism exists to remove).
func writeNetworkWiringReceipt(dataDir string, r networkWiringReceipt) error {
	r.Note = networkWiringReceiptNote
	content, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	content = append(content, '\n')

	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()
	orig, err := j.readFile(networkWiringReceiptName)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if orig != nil && bytes.Equal(orig, content) {
		return nil
	}
	return j.writeOwnedAtomic(networkWiringReceiptName, content, 0o644, j.inheritOwner(networkWiringReceiptName, orig != nil))
}

// removeNetworkWiringReceipt drops the receipt once the wiring it recorded is
// off the disk. Idempotent: a receipt that is already gone — or a data dir
// that is — is the state we want. The unlink goes through the jail too; it
// removes whatever entry holds our name (a planted symlink or FIFO included)
// without following it.
func removeNetworkWiringReceipt(dataDir string) error {
	j, err := openJail(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer j.close()
	if err := j.root.Remove(networkWiringReceiptName); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
