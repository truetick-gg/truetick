// Package files provides path-jailed, size-capped file access to a server's data dir.
//
// Jailing is enforced by the OS kernel via os.OpenRoot (Go 1.24+): every file
// operation goes through an *os.Root opened on <root>/<serverID>. The kernel
// refuses any path component that escapes the root, including via symlinks
// created inside the tree (e.g. by the tenant's own server process writing to
// its bind-mounted /data). Lexical checks on the package boundary reject a
// malicious serverID and traversal paths before the OS is ever touched.
package files

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	DefaultReadCap = 8 << 20  // 8 MiB — default inline read cap (configurable per node)
	WriteCap       = 32 << 20 // 32 MiB — larger writes are rejected
)

var (
	ErrInvalidPath      = errors.New("invalid path")
	ErrTooLarge         = errors.New("file too large")
	ErrIncompleteUpload = errors.New("upload incomplete: byte count does not match declared size")
	// ErrDestinationExists is returned by both Copy and Rename when the
	// destination already exists in a shape neither can resolve — see each
	// function's own doc comment for exactly which shape that is for it (the
	// two are NOT identical: Copy refuses every directory-involving
	// collision, Rename only a type mismatch — Rename's own doc explains
	// why). For Copy: a directory source gets this the moment
	// root.Mkdir(dst, 0o755) reports EEXIST, and a fresh file gets it the
	// moment its O_CREATE|O_EXCL open does — both BEFORE a single byte is
	// copied, so nothing is ever attempted-then-rolled-back for either (see
	// the comment on Copy/copyRoot for why the original rollback was unsafe,
	// and why a second round made the refusal race-safe too).
	ErrDestinationExists = errors.New("destination already exists")
)

// FileEntry is one directory entry. ModTime is the entry's last modification
// time; a zero value means the node could not determine it (the panel renders
// that as "—" rather than inventing a date).
type FileEntry struct {
	Name    string
	IsDir   bool
	Size    int64
	ModTime time.Time
}

// FileStore serves files under <root>/<serverID>, jailed to that subtree.
type FileStore struct {
	root    string
	readCap int64
}

// New returns a FileStore with the default inline read cap (DefaultReadCap).
func New(root string) *FileStore { return &FileStore{root: root, readCap: DefaultReadCap} }

// NewWithReadCap returns a FileStore whose inline Read cap is readCap bytes.
// A non-positive readCap falls back to DefaultReadCap.
func NewWithReadCap(root string, readCap int64) *FileStore {
	if readCap <= 0 {
		readCap = DefaultReadCap
	}
	return &FileStore{root: root, readCap: readCap}
}

// dataRootResidents are undotted directories the platform itself keeps in the
// data root. na-1 holds the live cluster CA and certificates in
// <dataRoot>/cluster (docs/ops/fleet.md: "untracked, load-bearing"), and
// Provision's MkdirAll takes an existing directory as-is — a tenant server named
// "cluster" placed there would mount them as its /data. Lower-case; the check
// folds case. The node applies the same list through ValidateServerID before a
// fresh create moves a directory aside or a move clears its target
// (provision.checkServerID) — a "cluster" id there would move or delete the CA.
var dataRootResidents = map[string]bool{"cluster": true}

// ValidateServerID rejects any serverID that could escape s.root OR collide
// with the control-plane's own state.
//
// serverID originates from a client-supplied server id and is therefore
// untrusted. We require it to be a single, already-clean path component with no
// separators, no NUL, and no traversal — so filepath.Join(s.root, serverID)
// cannot leave s.root. Exported so callers that persist a server id (e.g. the
// api layer at create time) can reject traversal before the id ever reaches the
// provision/backup layers that join it onto a host path.
//
// It also refuses a leading dot. Server data dirs are not the only thing under
// the data root: the control-plane keeps its own state there too, in dot-prefixed
// siblings — the RCON node key and the RCON port-assignment salts in
// <dataRoot>/.rcon (internal/rcon.KeyPath/SaltPath, api-01), the SFTP host key at
// <dataRoot>/.sftp/host_ed25519, the cluster temp dir <dataRoot>/.tmp. A server
// whose id were ".rcon"/".sftp"/".tmp" would bind-mount that directory in as its
// own /data — handing a tenant the node's RCON key or SFTP host key.
//
// This function is the gate that keeps such an id out, not a backstop behind a
// stricter one. The first-party clients only ever send DNS labels (the panel's
// and the SDK's/MCP's parseLabel), and rename checks internal/api.ValidLabel,
// but CreateServer checks nothing stricter than this plus lower-case: a create
// through the raw REST API reaches the node with whatever passes here. So the
// dot rule has to live here — and it is what lets internal/rcon keep its state
// beside the data it protects. A leading-dot id created through the raw API
// before this rule existed would now lose file-manager and SFTP access while
// its container still mounts <dataRoot>/.<x>.
//
// Not everything the platform keeps there is dot-prefixed, so the few undotted
// residents are refused by name (dataRootResidents).
func ValidateServerID(serverID string) error {
	if serverID == "" || serverID == "." || serverID == ".." {
		return ErrInvalidPath
	}
	if strings.HasPrefix(serverID, ".") {
		return ErrInvalidPath
	}
	if dataRootResidents[strings.ToLower(serverID)] {
		return ErrInvalidPath
	}
	if strings.ContainsAny(serverID, `/\`+"\x00") {
		return ErrInvalidPath
	}
	if filepath.Clean(serverID) != serverID {
		return ErrInvalidPath
	}
	return nil
}

// CleanRel validates and normalises a path relative to the jail root.
//
// It rejects absolute paths, control characters, and any "." or ".." traversal
// lexically — returning ErrInvalidPath — so callers get our sentinel (which the
// api layer maps to a 400) rather than a raw OS error for traversal attempts.
// The OS root is the real defence; this is a fast, predictable boundary check.
// The returned path is relative and slash-cleaned, ready to hand to *os.Root
// methods.
//
// An empty path means "the root directory itself" and resolves to ".".
func CleanRel(p string) (string, error) {
	// No control character (NUL, newline, CR, tab, …) belongs in a file name; one
	// appearing here always means a UI passed something that is not a path. The
	// panel's "New Folder" prompt takes a NAME but sends it as a PATH, so a
	// pasted Skript body became a directory tree on prod (firsmp, 2026-07-27:
	// scripts/hazelffa.sk/ turned into a directory whose child was named after
	// the script body, and the owner's script silently did not exist).
	// DEL (0x7f) is included; it is never part of a UTF-8 multi-byte sequence,
	// so a byte-wise scan is safe for unicode names.
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return "", ErrInvalidPath
		}
	}
	// Reject OS-absolute paths (covers "C:\..", "\\?\..", and leading "/" / "\").
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return "", ErrInvalidPath
	}
	// Work in slash space so the result is portable and the ".." check below is
	// OS-independent. Clean the path on its own (NOT anchored to "/", which would
	// silently collapse a leading ".." instead of exposing it) so any attempt to
	// traverse above the jail leaves a visible ".." that we reject.
	rel := path.Clean(filepath.ToSlash(p))
	if rel == "" {
		rel = "."
	}
	// No "." or ".." may remain as a path component (a leading ".." here means
	// the path tried to escape; an interior one would have been collapsed by
	// Clean, so its presence still signals a malformed input).
	for _, part := range strings.Split(rel, "/") {
		if part == ".." || part == "" {
			return "", ErrInvalidPath
		}
	}
	return rel, nil
}

// openRoot opens the OS-jailed root for serverID. The base must be a real
// directory (provision creates <root>/<serverID>); if it is missing, OpenRoot
// returns an os.ErrNotExist-wrapping error, which we surface unchanged so the
// api layer can map it to NotFound.
func (s *FileStore) openRoot(serverID string) (*os.Root, error) {
	if err := ValidateServerID(serverID); err != nil {
		return nil, err
	}
	return os.OpenRoot(filepath.Join(s.root, serverID))
}

func (s *FileStore) List(serverID, path string) ([]FileEntry, error) {
	rel, err := CleanRel(path)
	if err != nil {
		return nil, err
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	des, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]FileEntry, 0, len(des))
	for _, de := range des {
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, FileEntry{Name: de.Name(), IsDir: de.IsDir(), Size: info.Size(), ModTime: info.ModTime()})
	}
	return out, nil
}

func (s *FileStore) Read(serverID, path string) ([]byte, bool, error) {
	rel, err := CleanRel(path)
	if err != nil {
		return nil, false, err
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()

	// OpenFile does NOT follow a final symlink that escapes the root (the root
	// refuses it), and we open before stat-ing to avoid a TOCTOU window.
	f, err := root.OpenFile(rel, os.O_RDONLY, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	// Reject anything that isn't a plain regular file: dirs, symlinks, FIFOs,
	// sockets, and device files all have a non-zero type bit.
	if info.Mode()&os.ModeType != 0 {
		return nil, false, ErrInvalidPath
	}

	// Bound the read by the configured cap regardless of the stat'd size, so a
	// file that grows between Stat and read (TOCTOU) can never exceed the cap.
	lr := io.LimitReader(f, s.readCap+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, false, err
	}
	if int64(len(b)) > s.readCap {
		return nil, true, nil // too large to return inline
	}
	return b, false, nil
}

func (s *FileStore) Write(serverID, path string, content []byte) error {
	if len(content) > WriteCap {
		return ErrTooLarge
	}
	rel, err := CleanRel(path)
	if err != nil {
		return err
	}
	if rel == "." {
		return ErrInvalidPath // can't write the jail root itself
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return err
	}
	defer root.Close()

	// rel is slash-cleaned; its parent is everything before the last slash.
	// Directories we create are handed to the game uid (see owner.go).
	own := jailOwner(root)
	if err := mkdirParentsOwned(root, rel, own); err != nil {
		return err
	}
	// O_NOFOLLOW-style safety is provided by the root: a symlink at rel that
	// points outside the jail is refused rather than followed.
	if err := root.WriteFile(rel, content, 0o644); err != nil {
		return err
	}
	// An overwrite keeps the existing inode (and owner), so adopt is a no-op
	// there; a freshly created file would otherwise stay root-owned.
	return own.adopt(root, rel)
}

// Create writes content to a NEW file at path, refusing if anything already
// occupies it. It is Write's twin with one difference: Write opens with
// O_CREATE|O_WRONLY|O_TRUNC (silently overwriting whatever is there), while
// Create opens with O_CREATE|O_EXCL|O_WRONLY, so the open itself is the
// authority on whether the path was free — no separate Stat-then-create gap
// for a race to slip through. Everything else mirrors Write: the CleanRel
// jail check, the WriteCap size limit, parent-directory creation, and
// ownership adoption (without which the file lands root-owned and the game
// container can never overwrite it — incident elmsmp, 2026-07-20).
//
// This is the server-side guard for the panel's "New File" action. This
// slice's own doc originally claimed Create was the only one of the file
// manager's four name-collision inputs (Create/Rename/Copy/Mkdir) with a
// live client-side refusal but no server-side one — whole-branch review I1
// found that FALSE: Mkdir had the identical gap (mkdirAllOwned's
// repair-and-continue on os.ErrExist, meant for PARENT path components,
// applied to the final component too — see Mkdir's own doc comment below),
// closed in the same review round. Before either fix, a stale listing
// snapshot let Create silently truncate an existing file, or Mkdir silently
// no-op onto an existing folder, and either way the panel still reported
// success.
//
// EEXIST from O_EXCL means the path is taken by EITHER a file or a
// directory (established against a real Linux kernel, S2b-2b — not
// inferred), so Create cannot and does not claim which. Both map to the same
// ErrDestinationExists that Copy and Rename already use for their own
// unresolvable collisions.
func (s *FileStore) Create(serverID, path string, content []byte) error {
	if len(content) > WriteCap {
		return ErrTooLarge
	}
	rel, err := CleanRel(path)
	if err != nil {
		return err
	}
	if rel == "." {
		return ErrInvalidPath // can't create the jail root itself
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return err
	}
	defer root.Close()

	own := jailOwner(root)
	if err := mkdirParentsOwned(root, rel, own); err != nil {
		return err
	}
	// O_EXCL makes the open itself the authority on whether rel was free;
	// O_NOFOLLOW-style safety is provided by the root as with every other
	// operation here.
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrDestinationExists
		}
		return err
	}
	_, writeErr := f.Write(content)
	closeErr := f.Close()
	// In PRODUCTION (the control-plane and agent containers run as root —
	// owner.go's own module comment), this call created rel, so it is always
	// freshly root-owned before this — unlike Write's overwrite case,
	// adopt's ownership-CHECK short-circuit (jailOwn.adopt's "already
	// uid/gid o.uid/o.gid" branch, owner.go) cannot fire there, since a file
	// this call just created cannot already carry the target (non-root)
	// owner without a chown happening first. That absolute does NOT hold in
	// general, though (re-review Minor 2, correcting an earlier version of
	// this comment that overclaimed it did): whenever this PROCESS's own
	// euid already equals the jail's target owner — owner.go's adopt itself
	// documents this as "the common case on a dev box, where this process
	// is not root" — a file it just created already carries that owner with
	// no chown ever performed, and the short-circuit fires legitimately.
	// adopt can also be a no-op for the OTHER reason it returns nil
	// immediately — !o.have (non-Unix, or a root-owned data dir, owner.go's
	// jailOwner) — which has nothing to do with whether rel is fresh; that
	// path is a deliberate no-op everywhere in this package, Create
	// included.
	adoptErr := writeErr
	if adoptErr == nil {
		adoptErr = closeErr
	}
	if adoptErr == nil {
		adoptErr = own.adopt(root, rel)
	}
	if adoptErr != nil {
		// The O_EXCL open succeeding a moment ago IS the proof this call
		// created rel — the same authorship reasoning copyRoot uses for its
		// own created-vs-toExisted split (see copyRoot's doc comment) — so
		// removing it here can never delete something that was already
		// there. Without this, a failed write/close/adopt leaves the file
		// behind (root-owned, if adopt was the failure — the elmsmp
		// hazard, 2026-07-20, twice over), and every later identical Create
		// gets a permanent, misleading ErrDestinationExists for a path the
		// caller was just told never got created.
		_ = root.Remove(rel)
		return adoptErr
	}
	return nil
}

// randHex returns 8 random hex bytes for temporary file names.
func randHex() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// WriteStream streams r into <root>/<serverID>/<path>, jailed via os.Root,
// stopping at capBytes (ErrTooLarge if exceeded). Parent dirs are created.
// Unlike Write (which buffers a []byte), this never holds the whole upload in
// memory — used for binary jar uploads.
//
// expectedSize, when positive, is the byte count the client declared for the
// upload; if the bytes actually written don't match, the write is rejected
// with ErrIncompleteUpload (a silently truncated stream would otherwise commit
// a corrupt file). expectedSize <= 0 means unknown and skips the check.
//
// The write is atomic: data is first streamed into a sibling temp file
// ("<target>.part-<rand>", inside the same jailed dir), and only renamed into
// place on success. A partial file from an overflow, a mid-stream read error,
// or a declared-size mismatch is removed so a corrupt jar never lands in
// plugins/, and a concurrent reader of the target path never sees a
// half-written file.
func (s *FileStore) WriteStream(serverID, path string, r io.Reader, capBytes, expectedSize int64) (int64, error) {
	rel, err := CleanRel(path)
	if err != nil {
		return 0, err
	}
	if rel == "." {
		return 0, ErrInvalidPath // can't write the jail root itself
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return 0, err
	}
	defer root.Close()

	// Ensure parent directory exists, owned by the game uid (see owner.go).
	own := jailOwner(root)
	if err := mkdirParentsOwned(root, rel, own); err != nil {
		return 0, err
	}

	// Derive the part-file path: sibling to the target, inside the same dir.
	// Using the parent dir prefix keeps it in the same directory (same fs) so
	// the rename is atomic on POSIX and cheap on Windows (same volume).
	partRel := rel + ".part-" + randHex()

	f, err := root.Create(partRel)
	if err != nil {
		return 0, err
	}
	// Hand the part file over BEFORE it is published: the target path then
	// never exists root-owned, and a chown that cannot succeed fails the upload
	// instead of replacing a good file with one the game container can no
	// longer overwrite (incident 2026-07-20, elmsmp).
	if err := own.adopt(root, partRel); err != nil {
		f.Close()
		_ = root.Remove(partRel)
		return 0, err
	}

	// Copy at most capBytes+1 to detect overflow. On any error, remove the part
	// file and return the error; the target path is never touched.
	n, copyErr := io.Copy(f, io.LimitReader(r, capBytes+1))
	closeErr := f.Close()
	if copyErr == nil && n > capBytes {
		copyErr = ErrTooLarge
	}
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = root.Remove(partRel)
		return 0, copyErr
	}

	// Integrity gate: when the client declared a size, the stored bytes must
	// match it exactly. A cleanly-truncated stream (early EOF from a dropped
	// connection or proxy) otherwise reads as success and commits a corrupt
	// file. expectedSize <= 0 means unknown → skip (backward-compatible).
	if expectedSize > 0 && n != expectedSize {
		_ = root.Remove(partRel)
		return 0, ErrIncompleteUpload
	}

	// Success: atomically rename the part file into the target position.
	if err := root.Rename(partRel, rel); err != nil {
		_ = root.Remove(partRel)
		return 0, err
	}
	return n, nil
}

// rootFile couples an open file to the *os.Root it was opened under, so closing
// the reader releases both the file handle and the jail root.
type rootFile struct {
	f    *os.File
	root *os.Root
}

func (r *rootFile) Read(p []byte) (int, error) { return r.f.Read(p) }
func (r *rootFile) Close() error {
	err := r.f.Close()
	r.root.Close()
	return err
}

// Open returns a streaming reader for a regular file under the jail, plus its
// size. Unlike Read it imposes no size cap (used for download). The caller MUST
// Close the returned ReadCloser, which releases the file and the jail root.
// Mirrors Read's jail and non-regular-file rejection.
func (s *FileStore) Open(serverID, path string) (io.ReadCloser, int64, error) {
	rel, err := CleanRel(path)
	if err != nil {
		return nil, 0, err
	}
	if rel == "." {
		return nil, 0, ErrInvalidPath // can't download the jail root itself
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return nil, 0, err
	}
	f, err := root.OpenFile(rel, os.O_RDONLY, 0)
	if err != nil {
		root.Close()
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		root.Close()
		return nil, 0, err
	}
	if info.Mode()&os.ModeType != 0 {
		f.Close()
		root.Close()
		return nil, 0, ErrInvalidPath
	}
	return &rootFile{f: f, root: root}, info.Size(), nil
}

// Rename moves/renames a file or directory within the jail. The destination's
// parent directories are created first (so a move into a new folder works). Both
// paths are validated against the jail; neither may be the jail root itself.
//
// If to already exists, Rename pre-refuses with ErrDestinationExists ONLY
// when the two sides are different TYPES (a file where the other side is a
// directory, or vice versa) — the one shape neither Rename nor Copy can ever
// resolve. A same-type collision is left to root.Rename itself to decide: a
// file replacing a file always succeeds (the OS's own atomic overwrite), and
// a directory replacing an EXISTING EMPTY directory also succeeds —
// POSIX-legal, and load-bearing here because this is a PUBLIC-scoped call
// (ScopeFilesWrite — api-token clients, the CLI, MCP all reach it): a deploy
// script that pre-creates a target folder and renames into it has to keep
// working. Only a directory replacing a NON-EMPTY directory still comes
// back refused — via root.Rename's own ENOTEMPTY/EEXIST (which errno a
// given filesystem returns for this varies, per rename(2)'s own man page)
// or ENOTDIR/EISDIR (reachable when this function's Stat-based pre-check,
// which FOLLOWS symlinks, disagreed with what the raw rename() syscall sees
// — e.g. a destination that is a symlink to a directory), mapped back to
// ErrDestinationExists (isRenameDestinationCollisionErr, rename_unix.go)
// rather than surfacing as the OS's raw, unmapped error (Internal).
//
// That narrower guard is the result of three review rounds finding three
// different defects in it, in order:
//
//   - Before ANY guard existed, a directory-involving collision reached the
//     OS's raw rename() error unwrapped, which fileErr's default maps to
//     Internal ("internal error"), while Copy for the identical shape
//     already returned ErrDestinationExists -> AlreadyExists — same
//     mistake, two different answers (review, round 2). The fix pre-refused
//     the WHOLE "a directory on either side" shape up front, matching Copy.
//   - Round 3 found that fix's own comment overclaiming a stale Stat as
//     harmless: unlike Copy, Rename does not need race-safe authorship
//     tracking (root.Rename is a single atomic syscall, no separate
//     creation-then-maybe-cleanup step for a race to exploit — that class of
//     bug structurally does not apply here) — but a race in the gap between
//     the Stat and root.Rename is NOT always a refusal on Linux: a FILE
//     racing into a destination the Stat believed absent is replaced
//     atomically by rename(2), no error at all, and the same was already
//     true of an EMPTY directory racing in. So a raced-in file or empty
//     directory the owner never agreed to lose COULD already be silently
//     replaced here — the same exposure any rename onto a stale listing has
//     always had, not something either round's guard introduced or closed.
//     The asymmetry this leaves standing: Copy REFUSES a raced-in
//     destination (ErrDestinationExists, nothing touched — see copyRoot),
//     Rename REPLACES one.
//   - Whole-branch review (Important 4) then found round 2's guard had
//     over-corrected in the OTHER direction: pre-refusing dir-onto-EMPTY-dir
//     too, which worked before round 2 ever existed and silently stopped,
//     with no deprecation, breaking the public-API-client shape above.
//     Narrowed to the type-mismatch-only pre-check this comment now leads
//     with; a later re-review (Important B) then widened the OS-error
//     mapping itself from ENOTEMPTY alone to the full set documented above,
//     closing the EEXIST-filesystem and symlink-destination gaps that
//     narrowing had newly exposed to an unmapped Internal.
//
// The panel (lib/useFileMutations.ts's dirCollisionError) stays MORE
// conservative than this API now is — it refuses every directory-involving
// collision from its own listing snapshot, including the now-legal
// empty-dir case, because it has no cheap way to tell empty from non-empty
// off a listing snapshot — a deliberate asymmetry, not an oversight: this is
// the honest answer for whichever client reaches it directly, the panel's
// live guard is a friendlier upfront refusal for the one client (the
// browser) that also gets a retry path if it's wrong.
func (s *FileStore) Rename(serverID, from, to string) error {
	fromRel, err := CleanRel(from)
	if err != nil {
		return err
	}
	toRel, err := CleanRel(to)
	if err != nil {
		return err
	}
	if fromRel == "." || toRel == "." {
		return ErrInvalidPath // never rename to/from the jail root
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return err
	}
	defer root.Close()

	fromInfo, err := root.Stat(fromRel)
	if err != nil {
		return err
	}
	// Pre-refuse ONLY a type mismatch (file vs. dir) — the shape neither
	// rename(2) nor copyRoot can ever resolve. A same-type collision
	// (file/file, already allowed; dir/dir, see the comment above) is left
	// to root.Rename to decide.
	if toInfo, toErr := root.Stat(toRel); toErr == nil && fromInfo.IsDir() != toInfo.IsDir() {
		return ErrDestinationExists
	}

	own := jailOwner(root)
	if err := mkdirParentsOwned(root, toRel, own); err != nil {
		return err
	}
	if err := root.Rename(fromRel, toRel); err != nil {
		if isRenameDestinationCollisionErr(err) {
			return ErrDestinationExists
		}
		return err
	}
	// The moved entry keeps its own owner; repair it if an upload from before
	// ownership enforcement left it root-owned.
	return own.repair(root, toRel)
}

// Mkdir creates a directory (and any missing parents) within the jail,
// refusing if the FINAL component already exists (whole-branch review, I1).
//
// This used to delegate the entire path — final component included — to
// mkdirAllOwned, whose repair-and-continue on os.ErrExist exists so PARENT
// components already on disk don't block creating one more folder under
// them (the ordinary case: "a/b" when "a" already exists). Applied to the
// component actually being created, that same repair-and-nil turned "New
// Folder" onto a stale listing into a silent no-op that still reported
// "Created X" — the exact false claim S2b-2c's CreateFile RPC exists to stop
// Create from making, just via the sibling call this review found sharing
// the same gap — and, for a final component occupied by a FILE rather than a
// directory, mkdirAllOwned's own IsDir() check refused it but with the raw,
// unmapped os.ErrExist rather than a sentinel fileErr (internal/api) knows
// how to answer specifically.
//
// The fix below splits the walk: mkdirParentsOwned keeps mkdirAllOwned's
// idempotent repair-and-continue for every PARENT component (unchanged —
// that behavior is correct and still needed), and the final component is
// created with a direct root.Mkdir whose own os.ErrExist maps to
// ErrDestinationExists — the same sentinel Create/Rename/Copy already use
// for their own unresolvable collisions — regardless of whether a file or a
// directory already occupies the name (root.Mkdir returns EEXIST for
// either).
func (s *FileStore) Mkdir(serverID, path string) error {
	rel, err := CleanRel(path)
	if err != nil {
		return err
	}
	if rel == "." {
		return ErrInvalidPath // the jail root already exists
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return err
	}
	defer root.Close()

	own := jailOwner(root)
	if err := mkdirParentsOwned(root, rel, own); err != nil {
		return err
	}
	if err := root.Mkdir(rel, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			// re-review Important 1: the pre-I1 code (mkdirAllOwned's own
			// os.ErrExist branch) healed a root-owned leftover directory via
			// repair before reporting success — that healing is this
			// package's only self-recovery for the elmsmp-class hazard
			// (2026-07-20: a root-owned directory blocks the game container
			// from creating anything inside it). Dropping straight to
			// ErrDestinationExists here would tell the owner "nothing was
			// changed" about a directory this very code path may have left
			// broken. repair is a no-op unless rel is actually root-owned,
			// so it can never touch anything the tenant's own server
			// process created.
			//
			// If repair itself fails, surface THAT error instead of
			// ErrDestinationExists — the real, actionable problem (e.g. a
			// permission issue that will recur on every retry), not a false
			// claim that the collision is fine as-is. Matches the pre-I1
			// behavior, which propagated repair's error the same way.
			if rerr := own.repair(root, rel); rerr != nil {
				return rerr
			}
			return ErrDestinationExists
		}
		return err
	}
	if err := own.adopt(root, rel); err != nil {
		// root.Mkdir succeeding a moment ago IS the proof this call created
		// rel — the same authorship reasoning Create's own O_EXCL open gives
		// it (see Create's doc comment above) — so removing it here can
		// never delete something that was already there. Without this, a
		// failed adopt leaves a freshly created, root-owned directory behind
		// with no way to heal it (worse than Create's own version of this
		// bug: the pre-I1 Mkdir at least self-healed on the NEXT attempt via
		// repair, above; this path didn't even do that).
		_ = root.Remove(rel)
		return err
	}
	return nil
}

// Copy recursively copies the file or directory at from to to, within the jail.
// It is bounded by maxBytes: if the running total of copied file bytes would
// exceed maxBytes the copy aborts, the partial destination is removed, and
// ErrTooLarge is returned. Both paths are validated against the jail; to may not
// be the jail root, equal from, or live inside from (which would recurse
// forever). Returns the number of bytes copied.
//
// If to already exists, Copy only proceeds when the collision is a plain file
// replacing a plain file; any collision involving a directory on either side
// returns ErrDestinationExists without touching the destination. This used to
// be attempted and rolled back instead: copyTree's first action for a
// directory source was root.Mkdir(dst, 0o755), which fails immediately
// (EEXIST) when dst already exists — nothing has been copied at that point —
// but the error path then ran root.RemoveAll(toRel) unconditionally under the
// assumption that copyTree must have created whatever is sitting at toRel.
// That assumption was false exactly when toRel pre-existed: the "cleanup"
// deleted the caller's own pre-existing destination and everything under it,
// before ever attempting the copy (review finding, S2b-2b Task 2, 2026-08-13).
//
// The fix below went through two rounds. The first checked toExisted with a
// Stat immediately before the copy and gated cleanup on that snapshot — safe
// against the ORIGINAL bug, but not against a race: the tenant's own server
// process writes into this same bind-mounted /data tree, so a directory (or
// file) can appear at toRel in the gap between that Stat and the copy attempt
// itself. Stat says absent, Mkdir/Create then fails EEXIST because something
// really is there now, and a cleanup still gated on the STALE "absent"
// snapshot deletes it anyway — the original defect through a smaller door
// (round-2 review finding). So cleanup safety no longer comes from a Stat at
// all: it comes from copyRoot's own creation syscall succeeding or failing —
// Mkdir and O_CREATE|O_EXCL are each atomic and exclusive with respect to a
// concurrent creator, so their own result is the only trustworthy answer to
// "did THIS call create toRel." toExisted (still Stat-derived) survives only
// as an UPFRONT hint for which semantics to use — refuse fast when a
// directory is obviously already in the way, and choose truncate-in-place vs.
// exclusive-create for a file destination — never as the basis for whether a
// failure may delete what is sitting at toRel.
func (s *FileStore) Copy(serverID, from, to string, maxBytes int64) (int64, error) {
	fromRel, err := CleanRel(from)
	if err != nil {
		return 0, err
	}
	toRel, err := CleanRel(to)
	if err != nil {
		return 0, err
	}
	if fromRel == "." || toRel == "." {
		return 0, ErrInvalidPath
	}
	// Reject copying a directory into itself or a descendant of itself.
	if toRel == fromRel || strings.HasPrefix(toRel, fromRel+"/") {
		return 0, ErrInvalidPath
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return 0, err
	}
	defer root.Close()

	// Ensure the destination's parent exists.
	own := jailOwner(root)
	if err := mkdirParentsOwned(root, toRel, own); err != nil {
		return 0, err
	}

	fromInfo, err := root.Stat(fromRel)
	if err != nil {
		return 0, err
	}
	// This Stat is a hint, not a guarantee — see the comment above. A cheap,
	// friendly early refusal for the common (non-racing) case; copyRoot below
	// re-derives the truth from the creation syscall regardless of what this
	// says.
	toInfo, toErr := root.Stat(toRel)
	toExisted := toErr == nil
	if toExisted && (fromInfo.IsDir() || toInfo.IsDir()) {
		return 0, ErrDestinationExists
	}

	var copied int64
	created, err := copyRoot(root, fromRel, toRel, fromInfo, toExisted, maxBytes, &copied, own)
	if err != nil {
		// created is proof from the creation syscall itself, not an inference
		// from the Stat above — see the comment on Copy for why that
		// distinction is the whole fix.
		if created {
			_ = root.RemoveAll(toRel)
		}
		return 0, err
	}
	return copied, nil
}

// copyRoot performs the copy's TOP-LEVEL creation at dst and reports whether
// THIS call is the one that created it. toExisted is Copy's Stat-based belief
// about whether dst already existed — it only ever selects WHICH semantics to
// use (truncate an existing file vs. exclusively create a new one); it is
// never trusted for whether a later failure may delete dst, because it can be
// stale (see Copy's comment). The returned created is instead exactly "the
// creation syscall — root.Mkdir, or an O_CREATE|O_EXCL open — reported
// success," which cannot be stale: both are atomic with respect to a
// concurrent creator, so a success is proof of authorship and an EEXIST is
// proof of its absence, regardless of what any earlier Stat believed.
func copyRoot(root *os.Root, src, dst string, srcInfo os.FileInfo, toExisted bool, maxBytes int64, copied *int64, own jailOwn) (created bool, err error) {
	if srcInfo.IsDir() {
		// toExisted is always false here — Copy already refused any collision
		// where a directory source met a pre-existing destination. Mkdir is
		// the ground truth regardless: it fails atomically the instant
		// something is already at dst, so success here — even if a race
		// slipped past the Stat above — is proof this call made dst.
		if err := root.Mkdir(dst, 0o755); err != nil {
			if errors.Is(err, os.ErrExist) {
				return false, ErrDestinationExists
			}
			return false, err
		}
		if err := own.adopt(root, dst); err != nil {
			return true, err
		}
		d, err := root.Open(src)
		if err != nil {
			return true, err
		}
		ents, err := d.ReadDir(-1)
		d.Close()
		if err != nil {
			return true, err
		}
		// Every child is created fresh under a dst we just proved we made
		// ourselves a moment ago — copyTree's own unconditional Mkdir/Create
		// is safe here the same way it always was, because nothing else can
		// have a path INTO a directory that did not exist until this call
		// created it.
		for _, e := range ents {
			if err := copyTree(root, src+"/"+e.Name(), dst+"/"+e.Name(), maxBytes, copied, own); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	if srcInfo.Mode()&os.ModeType != 0 {
		return false, nil // skip non-regular files (symlinks/devices/etc.)
	}
	*copied += srcInfo.Size()
	if *copied > maxBytes {
		return false, ErrTooLarge
	}
	srcF, err := root.OpenFile(src, os.O_RDONLY, 0)
	if err != nil {
		return false, err
	}
	defer srcF.Close()

	// toExisted true: the one collision Copy allows — a file replacing a
	// file. Truncate the destination we already know is there; this call did
	// NOT create it, so created stays false and a later failure must never
	// delete it.
	//
	// The FAILURE WINDOW itself is not new: O_TRUNC has always truncated the
	// destination the instant it opens, before a single byte of the new
	// content lands. What a failure LEAVES BEHIND changed with the round-1
	// fix, though, and the old wording here blurred the two together — say
	// which is which. Before round 1, any post-truncate failure hit the
	// (then-unconditional) RemoveAll and the destination was DELETED
	// entirely, same as the directory case. Now that this call correctly
	// knows it did not create the destination, RemoveAll never runs on this
	// path, and the residue is instead a TRUNCATED, partial file rather than
	// nothing — an improvement (something survives) but neither restores the
	// pre-copy content. WriteStream (this same file, ~line 305: writes to a
	// sibling "<target>.part-<rand>" and renames into place only on success)
	// already carries the real fix for this class of problem, and is a
	// genuinely available pattern here, not a heavy one — applying it is
	// deliberately deferred because it changes Copy's write path for every
	// collision, not just the directory-collision data loss these two review
	// rounds targeted.
	//
	// toExisted false: believed absent. O_EXCL makes the OPEN ITSELF the
	// authority on whether that is still true — EEXIST here means something
	// landed at dst in the race window since the Stat, and this call must
	// not touch it, overwrite it, or (on a later failure) delete it.
	flag := os.O_RDWR | os.O_CREATE
	if toExisted {
		flag |= os.O_TRUNC
	} else {
		flag |= os.O_EXCL
	}
	dstF, err := root.OpenFile(dst, flag, 0o666)
	if err != nil {
		if !toExisted && errors.Is(err, os.ErrExist) {
			return false, ErrDestinationExists
		}
		return false, err
	}
	createdHere := !toExisted
	if err := own.adopt(root, dst); err != nil {
		dstF.Close()
		return createdHere, err
	}
	if _, err := io.Copy(dstF, srcF); err != nil {
		dstF.Close()
		return createdHere, err
	}
	return createdHere, dstF.Close()
}

// copyTree copies src→dst under root, accumulating bytes into *copied and
// aborting with ErrTooLarge once it would exceed maxBytes. Non-regular,
// non-directory entries (symlinks/devices) are skipped — the jail refuses to
// follow them and we never reproduce them. Used only for children beneath a
// destination copyRoot has already proven it created — see copyRoot's own
// comment for why unconditional Mkdir/Create is safe there.
func copyTree(root *os.Root, src, dst string, maxBytes int64, copied *int64, own jailOwn) error {
	info, err := root.Stat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := root.Mkdir(dst, 0o755); err != nil {
			return err
		}
		if err := own.adopt(root, dst); err != nil {
			return err
		}
		d, err := root.Open(src)
		if err != nil {
			return err
		}
		ents, err := d.ReadDir(-1)
		d.Close()
		if err != nil {
			return err
		}
		for _, e := range ents {
			if err := copyTree(root, src+"/"+e.Name(), dst+"/"+e.Name(), maxBytes, copied, own); err != nil {
				return err
			}
		}
		return nil
	}
	if info.Mode()&os.ModeType != 0 {
		return nil // skip non-regular files (symlinks/devices/etc.)
	}
	*copied += info.Size()
	if *copied > maxBytes {
		return ErrTooLarge
	}
	srcF, err := root.OpenFile(src, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer srcF.Close()
	dstF, err := root.Create(dst)
	if err != nil {
		return err
	}
	if err := own.adopt(root, dst); err != nil {
		dstF.Close()
		return err
	}
	if _, err := io.Copy(dstF, srcF); err != nil {
		dstF.Close()
		return err
	}
	return dstF.Close()
}

func (s *FileStore) Delete(serverID, path string) error {
	rel, err := CleanRel(path)
	if err != nil {
		return err
	}
	if rel == "." {
		return ErrInvalidPath // never delete the jail root
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return err
	}
	defer root.Close()

	// RemoveAll on the root resolves every component inside the jail and will
	// not traverse a symlink out of it, so we never recursively delete host
	// files the way an unjailed os.RemoveAll(p) could.
	return root.RemoveAll(rel)
}

// DefaultStatMaxEntries bounds a recursive Stat walk. A server's data dir can
// hold a region-file tree with hundreds of thousands of entries; a walk with no
// bound would hold an RPC open for minutes and hand the caller a number it
// waited on rather than one it can act on.
const DefaultStatMaxEntries = 100_000

// StatResult is the measured content of a subtree. Truncated means THIS
// MEASUREMENT IS INCOMPLETE — either the walk hit its entry bound and stopped,
// or some subdirectory could not be read at all (permissions, or a directory
// deleted while a live server rewrote it). Either way Files/Dirs/Bytes describe
// WHAT WAS VISITED, not the whole subtree, and the caller must say "more than
// N", never an exact total it did not finish counting.
type StatResult struct {
	Files     int64
	Dirs      int64
	Bytes     int64
	Truncated bool
}

// Stat recursively measures the file or directory at path within the jail,
// visiting at most maxEntries entries (maxEntries <= 0 uses
// DefaultStatMaxEntries). A regular file counts as one file plus its size; a
// directory counts itself in Dirs (the root of the walk excepted) and recurses.
//
// Symlinks encountered during the walk are never followed and never counted:
// resolving one would double-count bytes that live elsewhere in the tree.
// Devices, FIFOs and sockets are skipped for the same reason — they are not
// content the owner can act on. A symlink passed as the path argument is a
// different thing: it resolves like it does for every other file operation
// (List/Read/Open), so long as the jail still contains the target.
func (s *FileStore) Stat(serverID, path string, maxEntries int) (StatResult, error) {
	if maxEntries <= 0 {
		maxEntries = DefaultStatMaxEntries
	}
	rel, err := CleanRel(path)
	if err != nil {
		return StatResult{}, err
	}
	root, err := s.openRoot(serverID)
	if err != nil {
		return StatResult{}, err
	}
	defer root.Close()

	info, err := root.Stat(rel)
	if err != nil {
		return StatResult{}, err
	}
	if !info.IsDir() {
		if info.Mode()&os.ModeType != 0 {
			return StatResult{}, ErrInvalidPath
		}
		return StatResult{Files: 1, Bytes: info.Size()}, nil
	}
	var res StatResult
	statWalk(root, rel, maxEntries, &res)
	return res, nil
}

// statWalk accumulates dir's contents into res, stopping once res has visited
// maxEntries entries (setting res.Truncated). Errors on individual entries are
// skipped rather than failing the whole measurement: a single unreadable file
// must not turn a usable count into no count at all.
//
// A whole directory we cannot open or read is not the same as one entry: it
// hides an unknown amount of the tree, so it sets res.Truncated and the caller
// falls back to "more than N". Returning silently would hand an owner an
// exact-looking count right before a recursive delete.
func statWalk(root *os.Root, dir string, maxEntries int, res *StatResult) {
	if res.Truncated {
		return
	}
	d, err := root.Open(dir)
	if err != nil {
		res.Truncated = true
		return
	}
	des, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		res.Truncated = true
		return
	}
	for _, de := range des {
		if res.Files+res.Dirs >= int64(maxEntries) {
			res.Truncated = true
			return
		}
		// DirEntry.Type() comes from the directory read itself (lstat
		// semantics), so a symlink is identified without ever resolving it.
		if de.Type()&os.ModeSymlink != 0 {
			continue
		}
		child := dir + "/" + de.Name()
		if dir == "." {
			child = de.Name()
		}
		if de.IsDir() {
			res.Dirs++
			statWalk(root, child, maxEntries, res)
			if res.Truncated {
				return
			}
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeType != 0 {
			continue // device, FIFO, socket — not a file the owner can act on
		}
		res.Files++
		res.Bytes += info.Size()
	}
}
