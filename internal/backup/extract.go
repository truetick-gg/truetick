package backup

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mchost/internal/files"
)

// Extracted is what an extraction actually put on disk. The numbers go
// straight into the message the owner sees, so they are counted from what was
// actually written, not from what the archive's headers claimed.
//
// This struct travels between the node and the control plane as a TYPED gRPC
// status detail (clusterv1.ExtractArchiveResp, attached via status.WithDetails
// in internal/clustersvc's extractArchiveStatus) on a failed ExtractArchive
// call, never as text. A text channel was tried first and reverted (review
// round 3, 2026-09-07): this package's own ErrBadArchive wraps the archive's
// OWN entry names verbatim in the "entry escapes data dir"/"unsupported ...
// entry type" branches below, so an attacker who controls the archive
// controls substrings of that error's text — a crafted entry named to look
// like a count marker got parsed back out as a genuine partial-write count,
// reaching a customer message AND an audit row with fabricated numbers. A
// protobuf field on a status detail cannot be forged by naming a tar entry;
// nothing about the archive's content ever becomes part of the detail's wire
// encoding.
type Extracted struct {
	Files int64
	Dirs  int64
	Bytes int64
}

// ExtractArchive lays out an archive that ALREADY lives under
// <dataRoot>/<serverID> into destRel next to it, merging with whatever is
// already there: a name that collides is overwritten, everything else is left
// alone. That is what distinguishes it from ImportArchive, which replaces the
// whole /data.
//
// Writes land in place, no staging: staging would need twice the space
// INSIDE the tenant's own quota, and the tenants who hit that quota are
// exactly the ones migrating in from another host. So a failure partway
// through leaves some files already replaced — the caller is expected to say
// that to the owner honestly, not pretend it was all-or-nothing.
func (m *Manager) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (Extracted, error) {
	var out Extracted
	if !validPathComponent(serverID) {
		return out, fmt.Errorf("%w: serverID=%q", ErrInvalidID, serverID)
	}
	archiveClean, err := files.CleanRel(archiveRel)
	if err != nil {
		return out, err
	}
	destClean, err := files.CleanRel(destRel)
	if err != nil {
		return out, err
	}
	// The ceiling belongs to the Manager, not the caller. Both extractors
	// treat maxEntries == 0 as "unlimited", so an RPC caller that forgets to
	// pass one would silently disable the inode-bomb guard; a caller-supplied
	// value on EITHER side of the Manager's own cap would let the same
	// archive behave differently depending on who happened to call this
	// (review ruling, round 2 — and round 3 for maxEntries specifically: the
	// non-positive-only check let a caller pass e.g. 10_000_000 and run 50x
	// the Manager's ceiling). The RPC task passes values down; the ceiling
	// stays here.
	if capBytes <= 0 || capBytes > m.extractCap {
		capBytes = m.extractCap
	}
	if maxEntries <= 0 || maxEntries > m.maxEntries {
		maxEntries = m.maxEntries
	}

	serverRoot := filepath.Join(m.dataRoot, serverID)
	archivePath := filepath.Join(serverRoot, filepath.FromSlash(archiveClean))
	destPath := serverRoot
	if destClean != "." {
		destPath = filepath.Join(serverRoot, filepath.FromSlash(destClean))
	}
	// Lexical belt-and-braces on top of CleanRel: catches a residual escape
	// CleanRel's slash-space cleaning could still miss as a literal string
	// (e.g. a Windows-style "a\..\..\etc" surviving the join). It is NOT the
	// jail — HasPrefix never dereferences anything, so a symlink the tenant
	// planted inside their own bind-mounted /data (they have SFTP and their
	// own server process) passes this check while resolving outside
	// serverRoot. os.Root below is the real defense: the same primitive
	// internal/files.FileStore already uses for exactly this threat.
	for _, p := range []string{archivePath, destPath} {
		if p != serverRoot && !strings.HasPrefix(p, serverRoot+string(os.PathSeparator)) {
			return out, fmt.Errorf("%w: %s", files.ErrInvalidPath, p)
		}
	}

	// The kernel-enforced jail. serverRoot itself is provision-created — not
	// something a tenant can turn into a symlink from inside their own /data —
	// so opening Root here, once, at this trusted base, and routing every
	// further resolution and write through it is safe.
	//
	// This matters specifically because ExtractArchive extracts into a LIVE
	// directory the tenant controls, which the extractors were never written
	// for (they were built for ImportArchive's freshly-created, empty staging
	// dir). Without this: a pre-existing "plugins/evil -> /" symlink would
	// pass the lexical check above, stat as a directory, and become the
	// extractor's dst; a pre-existing "config.yml -> /etc/shadow" would be
	// opened with O_TRUNC as root (review round 2 — a reviewer demonstrated
	// the first escape with a real directory junction). root.Stat/root.Mkdir/
	// root.OpenFile refuse any resolution — including through a symlink —
	// that would leave serverRoot.
	root, err := os.OpenRoot(serverRoot)
	if err != nil {
		return out, err
	}
	defer root.Close()

	st, err := root.Stat(destClean)
	if err != nil {
		return out, err // os.ErrNotExist → NotFound above (also how an escaping symlink now fails)
	}
	if !st.IsDir() {
		return out, fmt.Errorf("%w: destination is not a directory", files.ErrInvalidPath)
	}

	// Resolved and opened through root exactly once. Review round 3,
	// Important: this used to be re-opened by its RAW PATH after this point
	// (archivePath, below, passed straight to the extractor) — a tenant
	// flipping the archive path to a symlink in the gap between this open
	// and that re-open got a file from outside their server root extracted
	// into their own /data, bounded only by "must parse as gzip/zip", which
	// still includes another tenant's archive under the same dataRoot.
	// af is handed to the extractor directly below instead: the archive is
	// never resolved by name a second time.
	af, err := root.Open(archiveClean)
	if err != nil {
		return out, err
	}
	defer af.Close()
	afi, err := af.Stat()
	if err != nil {
		return out, err
	}
	if !afi.Mode().IsRegular() {
		return out, fmt.Errorf("%w: not a regular file", ErrBadArchive)
	}
	format := sniffArchive(af)
	if _, err := af.Seek(0, io.SeekStart); err != nil {
		return out, err
	}

	uid, gid, haveOwner := ownerOfPath(serverRoot)
	onEntry := func(e ExtractedEntry) error {
		if e.IsDir {
			out.Dirs++
		} else {
			out.Files++
			out.Bytes += e.Size
		}
		if !haveOwner || uid < 0 || gid < 0 {
			return nil
		}
		// A chown failure aborts the extraction: a file the game server
		// cannot overwrite is worse than one that is simply missing
		// (audit 2026-08-27).
		//
		// Always through lchownRoot, on e.RootRel (root-relative — every
		// entry ExtractArchive's extractors report carries one, since jail
		// is always non-nil here), never chownPath on the absolute e.Path:
		// os.Chown (what chownPath calls) follows symlinks, so a tenant-
		// planted symlink standing in for a directory or file the jail
		// itself refused to create would otherwise get chowned on the
		// far side of the link — outside the server's root, as root
		// (residual Critical, review round 3). root.Lchown does neither.
		return lchownRoot(root, e.RootRel, uid, gid)
	}

	jail := &rootJail{root: root, rel: destClean}
	switch format {
	case formatZip:
		zr, zerr := zip.NewReader(af, afi.Size())
		if zerr != nil {
			return out, fmt.Errorf("%w: %v", ErrBadArchive, zerr)
		}
		err = unzipLimitedFromReader(zr, destPath, capBytes, maxEntries, onEntry, jail)
	case formatGzip:
		err = untargzLimitedFromReader(ctx, af, destPath, capBytes, maxEntries, onEntry, jail)
	case formatTar:
		err = untarLimitedFromReader(ctx, af, destPath, capBytes, maxEntries, onEntry, jail)
	default:
		return out, errUnsupportedArchive
	}
	if err != nil {
		return out, err // counts are handed back as accumulated: some files are already on disk
	}
	return out, nil
}
