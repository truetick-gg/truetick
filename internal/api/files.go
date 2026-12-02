package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/files"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
)

// Customer-visible texts for file errors, single-sourced because the same
// wording has to come out whether the error was classified here (server on the
// control node) or on the agent node that holds the server.
const (
	notFoundText     = "not found"
	invalidPathText  = "invalid path"
	fileTooLargeText = "file too large"
	// quotaExceededText has two sources today, both genuine "your account
	// doesn't have the room" cases. (1) A node's fileOpStatus maps
	// files.ErrTooLarge — CopyPath/etc's local-copy cap — to FailedPrecondition
	// directly; this is the ONLY FailedPrecondition fileOpStatus itself
	// produces. (2) ExtractArchive (below) constructs this same
	// FailedPrecondition itself: once on its own pre-flight headroom check,
	// and again when the node's ResourceExhausted turns out to be quota-bound
	// rather than a fixed ceiling (extractArchiveErr's quotaBound parameter).
	// A FIXED ceiling refusal (too many entries, or an archive bigger than
	// the per-extract byte cap even with headroom to spare) is deliberately
	// NOT this text — see extractEntryCeilingText/extractByteCeilingText
	// below (review Critical 2, 2026-09-07: an earlier version told a
	// ceiling-bound customer to pay for a resize that could not fix
	// anything, because it folded every ResourceExhausted into this text
	// unconditionally).
	quotaExceededText = "not enough disk quota for this operation. Free space or resize the server, then retry"
	nodeUpdatingText  = "this node is updating, try again shortly"
	// files.ErrDestinationExists has TWO distinct triggers, so this text is
	// deliberately cause-neutral rather than naming either one specifically
	// (review, round 3 — an earlier version said "a folder is on one side of
	// this name", which was only true of the first trigger and became a
	// false claim once the second existed):
	//  1. The common case: a rename/copy destination already exists with an
	//     incompatible TYPE on either side (a file where the other side is a
	//     directory, or vice versa) — the one shape neither operation can
	//     ever resolve. Both files.Copy and files.Rename return this
	//     sentinel for that shape (Rename got its own pre-flight check in
	//     review round 2 — before that, Rename had no guard at all and a
	//     directory-involving collision surfaced as the OS's raw rename()
	//     error, unwrapped, landing on Internal below instead of here, while
	//     Copy for the identical shape already said AlreadyExists — two
	//     different answers for one mistake). Copy stops there — a plain
	//     file replacing a plain file is the only same-type collision it
	//     resolves in place. Rename goes one step further (whole-branch
	//     review, Important 4, narrowing round-2's guard back to what
	//     rename(2) actually refuses): dir onto an existing EMPTY dir is
	//     POSIX-legal and now succeeds again, same as it did before round 2's
	//     guard existed; a same-type collision the OS itself refuses — a
	//     non-empty destination directory, or a symlink pointing at one —
	//     still lands here, mapped from rename(2)'s own errno rather than
	//     from a pre-flight Stat. Which errnos count is decided in one
	//     place, isRenameDestinationCollisionErr (files/rename_unix.go);
	//     do not restate the set here, or this comment drifts the next
	//     time it widens — it already did once.
	//  2. The rare case: Copy's O_CREATE|O_EXCL branch (files.go's copyRoot)
	//     hits EEXIST because something raced into an absent destination
	//     between Copy's Stat and the actual attempt. Do NOT name the kind
	//     here: O_EXCL fires on EEXIST for anything already at that path, a
	//     directory included (verified on Linux — an existing directory
	//     gives EEXIST, not EISDIR), so the code cannot tell a raced-in file
	//     from a raced-in folder, and text asserting either one would be a
	//     claim we have not established.
	//  3. A PARENT segment of the path is a file, so the walk cannot create
	//     the directories under it (owner.go's mkdirAllOwned). Shared by
	//     Write, Create, WriteStream/upload, Rename, Copy and Mkdir, so all
	//     six answer this shape the same way — it used to be an unmapped
	//     raw error surfacing as Internal.
	// Trigger 3 is why the text below says "a file or folder is already
	// occupying this path" rather than "the destination already exists":
	// on that path the DESTINATION does not exist at all, a parent does, and
	// naming the destination would be a false statement about which object
	// is in the way. Keep the wording true of all three triggers, or split
	// the sentinel — do not narrow the text to the trigger you happen to be
	// reading about.
	// The panel's own live pre-flight refusal (lib/useFileMutations.ts's
	// dirCollisionError) only ever covers trigger 1 — it reads a listing
	// snapshot and cannot see a race — and that snapshot can also simply be
	// STALE (a filter, a delayed reload) even for trigger 1. This text is
	// the answer for whichever of those gets past the live guard, not
	// something reached only by a caller that skips it outright.
	destinationExistsText = "a file or folder is already occupying this path. Nothing was changed. Remove it first, or choose a different name, then retry."

	// ExtractArchive-specific texts. These are NOT added to remoteFileErrText:
	// that map is keyed by gRPC code alone, and ExtractArchive shares
	// InvalidArgument (bad archive) and ResourceExhausted (too-large) with
	// other meanings that map already carries for the other file RPCs — see
	// extractArchiveErr, which intercepts these BEFORE ever calling fileErr
	// (review Critical 1: "fix both legs where you already branch on the
	// node's status code, not by touching the shared remoteFileErrText map").
	badArchiveText = "the uploaded archive is corrupt, contains something we can't extract (like a symlink), or isn't a zip, tar.gz or tar file"
	// extractEntryCeilingText/extractByteCeilingText: backup.ErrTooLarge's two
	// producers are FIXED per-operation limits, unrelated to the account's
	// disk quota — freeing space or resizing the server changes neither
	// number. Naming them here, distinctly from quotaExceededText, is
	// Critical 2's fix.
	extractEntryCeilingText = "this archive has more entries than a single extract can handle (over 200,000). Split it into smaller archives and extract them one at a time"
	extractByteCeilingText  = "this archive is larger than a single extract can handle (over 2 GiB decompressed). Split it into smaller archives and extract them one at a time"
	// extractAccountBusyText/extractGlobalBusyText split ImportLimiter's two
	// refusal reasons ("account" vs "global") the same way main.go's three
	// existing ImportLimiter call sites already do (review Important 4) — a
	// single "an extract is already running for your account" text would be a
	// false statement about this account when the refusal was actually the
	// process-wide cap.
	extractAccountBusyText = "an extract is already running for your account"
	extractGlobalBusyText  = "too many concurrent extracts, try again shortly"
	// extractPathConflictText names backup.ErrPathConflict: the archive needs
	// a folder at a name this server already holds as a plain file. Its own
	// wording rather than badArchiveText's, because the archive is fine —
	// telling this owner it is "corrupt … or isn't a zip, tar.gz or tar" would put
	// a second false claim on top of the "internal error" this replaces
	// (whole-branch review, 2026-09-07). It deliberately does NOT name the
	// colliding path: that string is archive-derived, and no branch here
	// echoes archive-controlled text.
	extractPathConflictText = "the archive needs a folder where this server already has a file of the same name. Rename or delete that file, then extract again"
)

// remoteFileErrText is OUR text for a gRPC code forwarded by the node that
// holds the server. Keyed by code and nothing else: the node's own message is
// never reused — see the comment on that case in fileErr.
var remoteFileErrText = map[codes.Code]string{
	codes.NotFound:           notFoundText,
	codes.InvalidArgument:    invalidPathText,
	codes.FailedPrecondition: quotaExceededText,
	codes.AlreadyExists:      destinationExistsText,
}

// fileErr maps a files-package error to a gRPC status: invalid path and too
// large are caller errors (InvalidArgument), a missing file is NotFound,
// anything else is Internal. A status forwarded by the node that holds the
// server keeps its code and gets our message.
func (s *Service) fileErr(err error) error {
	switch {
	case errors.Is(err, files.ErrInvalidPath):
		return status.Error(codes.InvalidArgument, invalidPathText)
	case errors.Is(err, files.ErrTooLarge):
		return status.Error(codes.InvalidArgument, fileTooLargeText)
	case errors.Is(err, files.ErrDestinationExists):
		return status.Error(codes.AlreadyExists, destinationExistsText)
	case errors.Is(err, os.ErrNotExist):
		return status.Error(codes.NotFound, notFoundText)
	// A node move is in flight: cluster.Router refuses every data-mutating
	// operation for the span between the transfer snapshot and the node_id
	// flip, because a write that lands on the source is deleted by the move's
	// own cleanup (whole-branch review, IMPORTANT 3). Honest and actionable —
	// a generic "internal error" is neither.
	case errors.Is(err, lifecycle.ErrServerMoving):
		return status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingBusyText)
	case status.Code(err) == codes.Unimplemented:
		// An agent older than this RPC. Say so — a generic internal error sends
		// the owner to support for something that resolves itself on the next
		// agent rollout.
		return status.Error(codes.FailedPrecondition, nodeUpdatingText)

	// Whatever is left may be a gRPC status forwarded by the agent node that
	// holds this server: clustersvc.fileOpStatus already classified it there.
	// Pass the CODE through, so one API call answers the same way regardless of
	// which region the server sits in. Without this, a missing path was NotFound
	// for a server on the control node and "internal error" for the same request
	// against an agent node — which is where most of the fleet lives.
	//
	// The MESSAGE is deliberately NOT passed through. The node builds it from
	// the raw store error, and an os error carries the data plane's absolute
	// host path (/srv/mchost/data/<id>/plugins/...). Handing a tenant our disk
	// layout is a leak, so we substitute our own canonical text and log the
	// original — the detail belongs on our side of the wall, not in the reply.
	//
	// Ordering: this case sits last before default on purpose, and that is what
	// makes it safe. Every sentinel above is a LOCAL error carrying no gRPC
	// status, so status.Code reports Unknown for it, which is absent from the
	// map — a local os.ErrNotExist cannot start taking this path. The one real
	// collision would be lifecycle.ErrServerMoving, which is a FailedPrecondition
	// too; but cluster.Router raises it locally (router.go:121, wrapped with %w)
	// before any RPC leaves the box, so errors.Is matches it two cases earlier
	// and it keeps its specific busy text instead of the generic quota one.
	case remoteFileErrText[status.Code(err)] != "":
		code := status.Code(err)
		log.Printf("files: node returned %v: %v", code, err)
		return status.Error(code, remoteFileErrText[code])

	default:
		log.Printf("files: %v", err)
		return status.Error(codes.Internal, "internal error")
	}
}

// ensureServer verifies the caller owns the server, mapping a missing or
// cross-tenant id to NotFound (defense-in-depth behind the trusted gateway).
func (s *Service) ensureServer(ctx context.Context, id string) error {
	_, err := s.ownServer(ctx, id)
	return err
}

// GetServerBuild reports the jar the server actually runs, plus whether a newer
// one exists. Both numbers are evidence, not decoration: installed_build is read
// from itzg's manifest on the node's disk, and latest_build only appears when
// the vendor answered us.
func (s *Service) GetServerBuild(ctx context.Context, r *pb.GetServerBuildRequest) (*pb.GetServerBuildResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	info, err := s.router.GetServerBuild(ctx, srv)
	if err != nil {
		log.Printf("GetServerBuild: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.GetServerBuildResponse{InstalledBuild: info.Build}
	// latest_build stays "" when the vendor did not answer, and update_available
	// is only ever true when BOTH numbers are real. An unknown latest must never
	// render as "up to date": that is a claim we cannot back with anything.
	if s.buildProbe != nil {
		if latest, ok := s.buildProbe.Latest(ctx, srv.Type, srv.Version); ok {
			out.LatestBuild = latest
			// Strictly newer only, compared numerically (both are PAPER build
			// numbers upstream: paperManifest.Build/paperBuild.ID are ints).
			// mcbuilds caches for 30 minutes and serves last-good of any age on
			// vendor error, so it can lag an install that already pulled a
			// newer jar straight from the vendor — a plain != would then
			// advertise that downgrade as an "update available" (Task 5 review
			// Finding 2).
			li, errL := strconv.Atoi(latest)
			ii, errI := strconv.Atoi(info.Build)
			out.UpdateAvailable = errL == nil && errI == nil && li > ii
		}
	}
	return out, nil
}

func (s *Service) ListFiles(ctx context.Context, r *pb.ListFilesRequest) (*pb.ListFilesResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	es, err := s.router.ListFiles(ctx, r.Id, r.Path)
	if err != nil {
		return nil, s.fileErr(err)
	}
	out := &pb.ListFilesResponse{}
	for _, e := range es {
		out.Entries = append(out.Entries, &pb.FileEntry{
			Name:    e.Name,
			IsDir:   e.IsDir,
			Size:    e.Size,
			ModTime: unixModTime(e.ModTime),
		})
	}
	return out, nil
}

// unixModTime renders a mod time for the wire, where the contract is "0 means
// unknown, anything else is a positive instant". The domain test is t.Unix() <= 0,
// not t.IsZero(): the zero Time is only the commonest unknown (its Unix() is
// -62135596800, which a panel would render as year 1), and cluster.timeFromUnix
// on the receiving side already reads EVERY sec <= 0 as unknown. Testing only
// IsZero here would let a pre-1970 stamp render as a real date on a control-node
// server and as "—" on an agent-node one — the same file, two answers.
func unixModTime(t time.Time) int64 {
	if sec := t.Unix(); sec > 0 {
		return sec
	}
	return 0
}

// StatPath measures a file or subtree so the caller can state the scope of a
// destructive action before taking it. truncated means the node's measurement
// is incomplete — its walk hit the entry bound, or some subdirectory could not
// be read — so the counts are a lower bound on what is there. The caller must
// say "more than N", never an exact total, and must not name the cap as the
// reason: the flag does not distinguish the two.
func (s *Service) StatPath(ctx context.Context, r *pb.StatPathRequest) (*pb.StatPathResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	res, err := s.router.StatPath(ctx, r.Id, r.Path)
	if err != nil {
		return nil, s.fileErr(err)
	}
	return &pb.StatPathResponse{
		Files:     res.Files,
		Dirs:      res.Dirs,
		Bytes:     res.Bytes,
		Truncated: res.Truncated,
	}, nil
}

func (s *Service) ReadFile(ctx context.Context, r *pb.ReadFileRequest) (*pb.ReadFileResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	b, trunc, err := s.router.ReadFile(ctx, r.Id, r.Path)
	if err != nil {
		return nil, s.fileErr(err)
	}
	return &pb.ReadFileResponse{Content: b, Truncated: trunc}, nil
}

func (s *Service) WriteFile(ctx context.Context, r *pb.WriteFileRequest) (*pb.WriteFileResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	if err := s.router.WriteFile(ctx, r.Id, r.Path, r.Content); err != nil {
		return nil, s.fileErr(err)
	}
	// The one file mutation that wrote no audit row (CreateFile, DeleteFile,
	// RenamePath, Mkdir all do); the AI assistant edits configs through here,
	// and its edits must be as visible in the Audit tab as a person's (ADR-0099).
	s.recordAuditDetached(ctx, r.Id, "file.write", r.Path)
	return &pb.WriteFileResponse{}, nil
}

// CreateFile is WriteFile's exclusive-create twin (S2b-2c): it refuses with
// AlreadyExists (destinationExistsText — the same wording rename/copy already
// use for their own collisions, not a new claim) instead of silently
// overwriting when path is already occupied. This is the server-side half of
// the panel's "New File" collision guard: the panel's own live refusal reads
// a listing snapshot that can be stale, a race, or bypassed entirely by a
// direct API caller — this RPC is the backstop for all three.
func (s *Service) CreateFile(ctx context.Context, r *pb.CreateFileRequest) (*pb.CreateFileResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	// Reject an oversized create BEFORE it ever reaches the router. Without
	// this, files.ErrTooLarge from an AGENT node crosses the cluster hop as
	// clustersvc.fileOpStatus's FailedPrecondition ("exceeds disk quota") —
	// CreateFile is the first content-carrying write routed through
	// fileOpStatus rather than a bare Internal wrap, so it is the first RPC
	// where that mapping (built for the real disk-quota FailedPrecondition
	// paths) also fires for the fixed 32 MiB files.WriteCap, which has
	// nothing to do with quota. That would tell the owner to free disk or
	// resize a server that may be nearly empty, and — since Create on a
	// CONTROL-node server hits fileErr's own ErrTooLarge case directly
	// (InvalidArgument, fileTooLargeText) — give two different answers to
	// the identical request depending only on which node the server happens
	// to live on (review finding, S2b-2c Task 2).
	if len(r.Content) > files.WriteCap {
		return nil, status.Error(codes.InvalidArgument, fileTooLargeText)
	}
	if err := s.router.CreateFile(ctx, r.Id, r.Path, r.Content); err != nil {
		return nil, s.fileErr(err)
	}
	s.recordAuditDetached(ctx, r.Id, "file.create", r.Path)
	return &pb.CreateFileResponse{}, nil
}

// Мутации файлов попадают в историю сервера: удаление рекурсивно и необратимо
// (files.Delete = RemoveAll), а до появления кнопки удаления папки в панели
// (2026-08-13) единственный след оставался в логах ноды. Читающие RPC
// (ListFiles/ReadFile/StatPath) не пишутся: они ничего не меняют, а поток от
// открытого файл-менеджера утопил бы таймлайн.
func (s *Service) DeleteFile(ctx context.Context, r *pb.DeleteFileRequest) (*pb.DeleteFileResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	if err := s.router.DeleteFile(ctx, r.Id, r.Path); err != nil {
		return nil, s.fileErr(err)
	}
	// Detached, not plain recordAudit: the delete has already happened and cannot
	// be undone. cluster.localNode.DeleteFile does not forward ctx to
	// files.Delete, so a recursive RemoveAll of a large world/ runs to completion
	// and returns nil even after the panel's fetch aborted on its timeout — on
	// the raw ctx the pgx Exec fails instantly and the swallowed error leaves
	// exactly the slowest, costliest deletions untraced. Same for the three
	// mutations below.
	s.recordAuditDetached(ctx, r.Id, "file.delete", r.Path)
	return &pb.DeleteFileResponse{}, nil
}

func (s *Service) RenamePath(ctx context.Context, r *pb.RenamePathRequest) (*pb.RenamePathResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	if err := s.router.RenamePath(ctx, r.Id, r.From, r.To); err != nil {
		return nil, s.fileErr(err)
	}
	s.recordAuditDetached(ctx, r.Id, "file.rename", r.From+" -> "+r.To)
	return &pb.RenamePathResponse{}, nil
}

func (s *Service) Mkdir(ctx context.Context, r *pb.MkdirRequest) (*pb.MkdirResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	if err := s.router.Mkdir(ctx, r.Id, r.Path); err != nil {
		return nil, s.fileErr(err)
	}
	s.recordAuditDetached(ctx, r.Id, "file.mkdir", r.Path)
	return &pb.MkdirResponse{}, nil
}

func (s *Service) CopyPath(ctx context.Context, r *pb.CopyPathRequest) (*pb.CopyPathResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	// Effective quota (MB): admin override wins, else per-RAM-tier or global default.
	// Mirrors the toPB logic at service.go:492.
	quotaMB := srv.DiskQuotaMB
	if quotaMB <= 0 {
		quotaMB = s.diskTiers.DiskForRAM(srv.RamMB, s.globalDiskMB)
	}
	var usageMB int64
	if srv.DiskUsageMB != nil {
		usageMB = *srv.DiskUsageMB
	}
	headroomMB := quotaMB - usageMB
	if headroomMB <= 0 {
		return nil, status.Error(codes.FailedPrecondition, "no free disk quota for a copy")
	}
	copied, err := s.router.CopyPath(ctx, r.Id, r.From, r.To, headroomMB<<20)
	if err != nil {
		if errors.Is(err, files.ErrTooLarge) || status.Code(err) == codes.FailedPrecondition {
			return nil, status.Error(codes.FailedPrecondition, "copy exceeds available disk quota")
		}
		return nil, s.fileErr(err)
	}
	s.recordAuditDetached(ctx, r.Id, "file.copy", r.From+" -> "+r.To)
	return &pb.CopyPathResponse{Copied: copied}, nil
}

// ExtractArchive lays out an already-uploaded archive into a folder next to
// it. Quota is computed exactly as CopyPath computes it above: admin override
// wins, else the per-RAM-tier or global default, minus recorded usage.
//
// One extract in flight per account: the operation loads the owning node's
// disk and CPU, and every other tenant on that node shares both.
func (s *Service) ExtractArchive(ctx context.Context, r *pb.ExtractArchiveRequest) (*pb.ExtractArchiveResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	quotaMB := srv.DiskQuotaMB
	if quotaMB <= 0 {
		quotaMB = s.diskTiers.DiskForRAM(srv.RamMB, s.globalDiskMB)
	}
	var usageMB int64
	if srv.DiskUsageMB != nil {
		usageMB = *srv.DiskUsageMB
	}
	headroomMB := quotaMB - usageMB
	if headroomMB <= 0 {
		return nil, status.Error(codes.FailedPrecondition, quotaExceededText)
	}
	capBytes := headroomMB << 20
	// quotaBound records which number actually binds. If the account's
	// headroom is MORE generous than the fixed per-extract ceiling, capBytes
	// gets clamped down to that ceiling below, and a too-large refusal from
	// the node is then NOT this account's fault — freeing space or resizing
	// changes nothing, since the account already has more than enough room.
	// Only when headroom itself is the smaller number (quotaBound=true, the
	// value sent to the node IS the account's real headroom) is a too-large
	// refusal a genuine quota problem. extractArchiveErr uses this to decide
	// between quotaExceededText and the ceiling texts (review Critical 2).
	quotaBound := capBytes < backup.DefaultExtractCap
	if !quotaBound {
		capBytes = backup.DefaultExtractCap
	}
	if s.extractLimiter != nil {
		ok, reason := s.extractLimiter.Acquire(srv.AccountID)
		if !ok {
			// Split "your account" from "the whole fleet" the same way
			// main.go's three sibling ImportLimiter call sites do (review
			// Important 4) — discarding the reason would tell an account with
			// nothing running that ITS OWN extract is still in flight,
			// whenever the refusal was actually the process-wide cap.
			if reason == "account" {
				return nil, status.Error(codes.Unavailable, extractAccountBusyText)
			}
			return nil, status.Error(codes.Unavailable, extractGlobalBusyText)
		}
		defer s.extractLimiter.Release(srv.AccountID)
	}
	res, err := s.router.ExtractArchive(ctx, r.Id, r.Path, r.Dest, capBytes, backup.DefaultMaxEntries)
	if err != nil {
		return nil, s.extractArchiveErr(ctx, r, err, res, quotaBound)
	}
	s.recordAuditDetached(ctx, r.Id, "file.extract", r.Path+" -> "+extractAuditDest(r.Dest))
	return &pb.ExtractArchiveResponse{Files: res.Files, Dirs: res.Dirs, Bytes: res.Bytes}, nil
}

// extractAuditDest renders the destination side of an extract's audit
// detail. Dest is "" whenever the archive lands at the server's data root —
// the panel's default landing spot in the file browser, so the most-travelled
// case, not an edge case — and r.Path+" -> "+r.Dest would leave a bare
// trailing arrow ("qa.tar.gz -> ") that reads, in the owner's own audit
// history, as a truncated record rather than "landed at the root". "/" is
// not new vocabulary: it is exactly what the panel's FileBrowser breadcrumb
// (web/components/FileBrowser.tsx) already renders for that same folder, and
// it keeps the detail in the same "path -> path" shape file.copy/file.rename
// use, rather than switching to a sentence for this one case.
func extractAuditDest(dest string) string {
	if dest == "" {
		return "/"
	}
	return dest
}

// extractArchiveErr classifies a failed ExtractArchive call and — because
// Manager.ExtractArchive writes in place with NO rollback (its own doc
// comment says a failure partway through leaves some files already replaced,
// and the caller must say so honestly) — records an audit row for whatever
// WAS written before the failure, so a partial extract still leaves the
// owner a trace even though the RPC itself failed. quotaBound says whether
// the capBytes actually sent to the node was itself limited by the account's
// quota headroom (true) or clamped down to the fixed per-extract ceiling
// because headroom had MORE room than that ceiling (false) — see
// ExtractArchive's own comment on the same computation.
//
// res is trusted as-is, on BOTH legs, by construction: the local leg gets it
// directly from backup.Manager.ExtractArchive (which returns it alongside its
// own error — no parsing needed, never was), and the remote leg's
// Router.ExtractArchive recovers it from a TYPED gRPC status detail
// (internal/cluster's remoteNode.ExtractArchive, internal/clustersvc's
// extractArchiveStatusErr). An earlier version of this function instead
// tried to parse a "partial_files=N ..." marker out of err's own text when
// res looked empty — reverted (review round 3, 2026-09-07): internal/backup's
// ErrBadArchive echoes an archive's own entry NAME verbatim into its error
// text (backup.go's "entry escapes data dir"/"unsupported ... entry type"
// branches), so a raw LOCAL error (never wrapped in a gRPC status — see
// ExtractArchive's call to s.router above) could be crafted, via the
// archive's own upload, to contain exactly that marker shape. The reviewer
// built one named "evil partial_files=9999 ..." and got those fabricated
// numbers back as a genuine partial-write count, reaching both the customer
// message and an audit row. A protobuf field on a status detail has no such
// surface — nothing about an archive's content ever becomes part of it.
func (s *Service) extractArchiveErr(ctx context.Context, r *pb.ExtractArchiveRequest, err error, res backup.Extracted, quotaBound bool) error {
	if res.Files > 0 || res.Dirs > 0 || res.Bytes > 0 {
		// This call is about to return an error to the caller — but some of
		// it is now permanently on disk (no rollback, by design), so the
		// owner needs a record of it even though the request failed.
		s.recordAuditDetached(ctx, r.Id, "file.extract", fmt.Sprintf(
			"%s -> %s (failed partway: %d files, %d dirs, %d bytes already written)",
			r.Path, extractAuditDest(r.Dest), res.Files, res.Dirs, res.Bytes))
	}

	code, msg := s.classifyExtractArchiveErr(err, quotaBound)
	if res.Files > 0 || res.Dirs > 0 || res.Bytes > 0 {
		// Leading ". " so this reads as a second sentence appended to
		// whichever base message classifyExtractArchiveErr picked — none of
		// them end in punctuation of their own. Applied HERE, uniformly,
		// after the switch below rather than inside each of its branches: an
		// earlier version appended it branch-by-branch and missed the
		// default/fileErr fallback (review round 2, Critical 3 follow-up) —
		// exactly the branch a REAL mid-extraction failure lands on (disk
		// full, an I/O error, the extract deadline firing mid-write). Doing
		// it once, after classification, makes that class of miss
		// impossible: every branch gets it automatically, forever.
		msg += fmt.Sprintf(". %d file(s) and %d folder(s) (%d bytes) were already written to the server before this failure and were NOT rolled back.",
			res.Files, res.Dirs, res.Bytes)
	}
	return status.Error(code, msg)
}

// classifyExtractArchiveErr maps a failed ExtractArchive call to its
// customer-facing (code, base message) — WITHOUT the partial-write sentence,
// which extractArchiveErr (above) appends uniformly afterward regardless of
// which branch below fires.
func (s *Service) classifyExtractArchiveErr(err error, quotaBound bool) (codes.Code, string) {
	switch {
	// Both legs of a corrupt/unsupported archive: the LOCAL sentinel a server
	// on the control node returns raw (errors.Is), and the REMOTE status a
	// node returns over gRPC with the same InvalidArgument code but its own
	// text (status.Code + message check — errors.Is cannot see through a
	// gRPC boundary). Before this fix the local leg matched no case in
	// fileErr at all and fell through to a generic "internal error" — the
	// exact lie v2026.09.06-2 removed from the upload path, reintroduced here
	// (review Critical 1).
	case errors.Is(err, backup.ErrBadArchive) ||
		(status.Code(err) == codes.InvalidArgument && strings.Contains(err.Error(), "bad archive")):
		return codes.InvalidArgument, badArchiveText
	// Both legs of the everyday merge collision: the archive brings a folder
	// where this server already has a plain file of that name. The LOCAL
	// sentinel (backup.ErrPathConflict) and the REMOTE status the node builds
	// for it (FailedPrecondition + its own fixed "path conflict" text, which
	// this codebase writes — never archive-controlled, so the substring check
	// is safe here in the same way the "too many entries" one below is).
	//
	// Both legs answered this WRONGLY before the whole-branch review of
	// 2026-09-07, and the remote leg worse than the local one: with no case of
	// its own, the local error fell through to fileErr's "internal error",
	// while the node's FailedPrecondition landed on fileErr's shared
	// remoteFileErrText mapping for that code — quotaExceededText — which told
	// an owner whose only problem was a colliding filename to free space or
	// pay for a resize.
	case errors.Is(err, backup.ErrPathConflict) ||
		(status.Code(err) == codes.FailedPrecondition && strings.Contains(err.Error(), "path conflict")):
		return codes.FailedPrecondition, extractPathConflictText
	case errors.Is(err, backup.ErrInvalidID):
		// Local-leg-only sentinel: a serverID this deep in the call chain
		// came from ownServer's own lookup, never from the tenant, so this is
		// defensive rather than a real customer path — same code and text as
		// files.ErrInvalidPath's InvalidArgument below.
		return codes.InvalidArgument, invalidPathText
	// Both legs of "too large": the LOCAL sentinel and the REMOTE
	// ResourceExhausted code. backup.ErrTooLarge conflates two producers —
	// the fixed 200_000-entry ceiling and the decompressed-byte cap — that
	// the design spec's error table (docs/superpowers/specs/
	// 2026-09-07-extract-archive-design.md, "Отказы") answers differently:
	// both ceilings are 400 InvalidArgument ("больше 2 ГиБ ... или 200 000
	// записей"), while a genuine quota shortfall keeps the existing
	// FailedPrecondition/quotaExceededText. An entry-count ceiling has
	// NOTHING to do with disk space, so it is ALWAYS a ceiling, never quota,
	// regardless of quotaBound (review Critical 2). The "too many entries"
	// substring is safe to check here: it is a fixed string this codebase
	// writes itself (backup.go), never archive-controlled — unlike
	// ErrBadArchive's text above, which is why that branch does NOT do
	// anything similar with its own message content.
	case errors.Is(err, backup.ErrTooLarge) || status.Code(err) == codes.ResourceExhausted:
		if strings.Contains(err.Error(), "too many entries") {
			return codes.InvalidArgument, extractEntryCeilingText
		}
		if quotaBound {
			return codes.FailedPrecondition, quotaExceededText
		}
		return codes.InvalidArgument, extractByteCeilingText
	// The node the router tried to reach is down/unreachable. The design
	// spec's error table calls for 503 here specifically — fileErr's shared
	// fallback would otherwise report this as a generic Internal, the same
	// as every other unclassified file-RPC error.
	case status.Code(err) == codes.Unavailable:
		return codes.Unavailable, "the node holding this server is temporarily unavailable. Try again shortly"
	default:
		// Anything else goes through fileErr, which is where the "never echo
		// the node's raw error text" rule lives (absolute host paths hide in
		// backup's own error strings) — this method must not shortcut that by
		// wrapping err itself. fileErr always returns a *status.Status-backed
		// error, so status.Code/status.Convert on its result are exact, not
		// approximations.
		fe := s.fileErr(err)
		return status.Code(fe), status.Convert(fe).Message()
	}
}
