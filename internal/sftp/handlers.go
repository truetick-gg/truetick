package sftp

import (
	"errors"
	"io"
	"os"
	"strings"

	"github.com/pkg/sftp"

	"mchost/internal/files"
)

// Ownership seam. Every entry the SFTP daemon creates (OpenFile with
// O_CREATE, MkdirAll) is written by the daemon's own process uid — root, same
// as the control-plane/agent containers — while the game container runs as
// its own uid (e.g. 1000). Left alone, a customer's SFTP upload lands
// root-owned and silently breaks the server the moment anything needs to
// write into that path — e.g. a plugin's own dependency downloader (same
// root cause as incident server-properties-root-owner, 2026-07-20, one
// directory deeper). Tests swap these to exercise the contract without
// needing real chown privilege: os.Chown to a foreign uid requires
// CAP_CHOWN, which an ordinary test process — and Windows entirely — doesn't
// have.
var (
	rootStatOwner = defaultRootStatOwner
	rootChown     = defaultRootChown
)

func defaultRootStatOwner(root *os.Root, name string) (uid, gid int, ok bool) {
	fi, err := root.Stat(name)
	if err != nil {
		return 0, 0, false
	}
	return statOwnerInfo(fi)
}

func defaultRootChown(root *os.Root, name string, uid, gid int) error {
	return root.Chown(name, uid, gid)
}

// rootHandler implements the pkg/sftp request-server interfaces over a single
// *os.Root jailed to one server's data dir. Every request path is validated by
// files.CleanRel before it reaches the root, and the root (os.OpenRoot) refuses
// any traversal/symlink escape at the kernel level as a second layer.
type rootHandler struct {
	root               *os.Root
	ownerUID, ownerGID int
	ownerOK            bool
}

// newHandlers builds the sftp.Handlers set backed by root. The jail root's
// own owner is captured once here (it doesn't change over a session) as the
// reference ownership every new file/dir this session creates gets handed
// back to.
func newHandlers(root *os.Root) sftp.Handlers {
	h := &rootHandler{root: root}
	h.ownerUID, h.ownerGID, h.ownerOK = rootStatOwner(root, ".")
	return sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h}
}

// rel converts an SFTP request path ("/world/a.txt", "/") to a jail-relative
// path validated by files.CleanRel ("." for the root).
func (h *rootHandler) rel(p string) (string, error) {
	return files.CleanRel(strings.TrimPrefix(p, "/"))
}

// reconcileOwner chowns rel and every ancestor directory under it, top-down,
// to the jail root's own owner. ownerOK is false off Unix (Windows dev) or
// when the data dir itself carries no Unix ownership info — reconcileOwner
// is then a deliberate no-op, matching the platform gap in
// internal/provision. A failed chown is returned to the caller so it can
// abort the operation: silently leaving a root-owned entry behind is the
// same failure mode as incident 2026-07-20, just discovered later by a
// plugin instead of by itzg's set-properties.
func (h *rootHandler) reconcileOwner(rel string) error {
	if !h.ownerOK || rel == "." {
		return nil
	}
	cur := ""
	for part := range strings.SplitSeq(rel, "/") {
		if cur == "" {
			cur = part
		} else {
			cur = cur + "/" + part
		}
		if err := rootChown(h.root, cur, h.ownerUID, h.ownerGID); err != nil {
			return err
		}
	}
	return nil
}

func (h *rootHandler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	rel, err := h.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	return h.root.OpenFile(rel, os.O_RDONLY, 0)
}

func (h *rootHandler) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	rel, err := h.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	if rel == "." {
		return nil, os.ErrInvalid
	}
	// Create parent dirs so an upload into a new folder works. Ownership on
	// the parent chain is reconciled together with rel below (reconcileOwner
	// walks every ancestor), so this only needs to create them.
	if i := strings.LastIndexByte(rel, '/'); i > 0 {
		if err := h.root.MkdirAll(rel[:i], 0o755); err != nil {
			return nil, err
		}
	}
	f, err := h.root.OpenFile(rel, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	if err := h.reconcileOwner(rel); err != nil {
		_ = f.Close()
		_ = h.root.Remove(rel)
		return nil, err
	}
	return f, nil
}

func (h *rootHandler) Filecmd(r *sftp.Request) error {
	rel, err := h.rel(r.Filepath)
	if err != nil {
		return err
	}
	switch r.Method {
	case "Setstat":
		return nil // chmod/size attrs are out of scope; accept silently
	case "Mkdir":
		if rel == "." {
			return os.ErrExist
		}
		if err := h.root.MkdirAll(rel, 0o755); err != nil {
			return err
		}
		if err := h.reconcileOwner(rel); err != nil {
			_ = h.root.Remove(rel) // best-effort: rel is empty, just created
			return err
		}
		return nil
	case "Remove", "Rmdir":
		if rel == "." {
			return os.ErrInvalid
		}
		return h.root.Remove(rel)
	case "Rename":
		trel, terr := h.rel(r.Target)
		if terr != nil {
			return terr
		}
		if rel == "." || trel == "." {
			return os.ErrInvalid
		}
		if i := strings.LastIndexByte(trel, '/'); i > 0 {
			parent := trel[:i]
			if err := h.root.MkdirAll(parent, 0o755); err != nil {
				return err
			}
			if err := h.reconcileOwner(parent); err != nil {
				return err
			}
		}
		return h.root.Rename(rel, trel)
	case "Symlink", "Link":
		return errors.New("symlinks are not permitted")
	default:
		return sftp.ErrSSHFxOpUnsupported
	}
}

// listerat adapts a slice of FileInfo to sftp.ListerAt.
type listerat []os.FileInfo

func (l listerat) ListAt(f []os.FileInfo, off int64) (int, error) {
	if off >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(f, l[off:])
	if n < len(f) {
		return n, io.EOF
	}
	return n, nil
}

func (h *rootHandler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	rel, err := h.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case "List":
		d, err := h.root.Open(rel)
		if err != nil {
			return nil, err
		}
		defer d.Close()
		des, err := d.ReadDir(-1)
		if err != nil {
			return nil, err
		}
		out := make([]os.FileInfo, 0, len(des))
		for _, de := range des {
			info, err := de.Info()
			if err != nil {
				continue
			}
			out = append(out, info)
		}
		return listerat(out), nil
	case "Stat":
		info, err := h.root.Stat(rel)
		if err != nil {
			return nil, err
		}
		return listerat([]os.FileInfo{info}), nil
	case "Readlink":
		return nil, errors.New("symlinks are not permitted")
	default:
		return nil, sftp.ErrSSHFxOpUnsupported
	}
}
