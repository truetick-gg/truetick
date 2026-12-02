package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// extractRouter wraps fakeRouter and overrides ExtractArchive so tests can
// observe the args ExtractArchive (files.go) passed down and control what the
// node reports back — same pattern as filesRouter's CopyPath override above.
type extractRouter struct {
	fakeRouter
	called     bool
	archiveRel string
	destRel    string
	capBytes   int64
	maxEntries int
	result     backup.Extracted
	err        error
}

func (f *extractRouter) ExtractArchive(_ context.Context, _ string, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	f.called = true
	f.archiveRel = archiveRel
	f.destRel = destRel
	f.capBytes = capBytes
	f.maxEntries = maxEntries
	return f.result, f.err
}

// extractSvc builds a Service wired for ExtractArchive tests: disk tiers set
// (so the RAM-tier fallback resolves the same way CopyPath's tests exercise
// it) and an audit store attached so RecordsAudit can inspect what landed.
func extractSvc(fc *fakeCache, fr *extractRouter, as AuditStore) *Service {
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 4096, DiskMB: 15360}}, 10240)
	if as != nil {
		svc.SetAuditStore(as)
	}
	return svc
}

// TestExtractArchivePassesQuotaHeadroomAsCap: a 100MB quota with 90MB already
// used leaves 10MB of headroom. That headroom — not backup.DefaultExtractCap
// (2GiB) — must be what reaches the router: 100MB of archive on a node shared
// with other tenants is not the same bet as 2GiB, and the anti-oversell
// invariant is exactly this number reaching the node right, not just "some
// cap short of infinite".
func TestExtractArchivePassesQuotaHeadroomAsCap(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{result: backup.Extracted{Files: 2, Dirs: 1, Bytes: 99}}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 90)
	ctx := ownerCtx("acct-1")

	resp, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "up/a.tar.gz", Dest: "world"})
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if !fr.called {
		t.Fatal("router.ExtractArchive was not called")
	}
	// Every argument the router received, not just the cap — a swapped
	// path/dest or an unbounded maxEntries would pass a test that only checks
	// capBytes (review Important 5).
	if fr.archiveRel != "up/a.tar.gz" {
		t.Fatalf("archiveRel = %q, want the request's Path", fr.archiveRel)
	}
	if fr.destRel != "world" {
		t.Fatalf("destRel = %q, want the request's Dest", fr.destRel)
	}
	if fr.maxEntries != backup.DefaultMaxEntries {
		t.Fatalf("maxEntries = %d, want backup.DefaultMaxEntries (%d) — 0 reads as \"unlimited\" to the Manager", fr.maxEntries, backup.DefaultMaxEntries)
	}
	wantCap := int64(10 << 20)
	if fr.capBytes != wantCap {
		t.Fatalf("capBytes = %d, want %d (headroom, not backup.DefaultExtractCap=%d)", fr.capBytes, wantCap, backup.DefaultExtractCap)
	}
	// The response mapping — Files/Dirs/Bytes are what the panel will show
	// the owner (review Important 7).
	if resp.Files != 2 || resp.Dirs != 1 || resp.Bytes != 99 {
		t.Fatalf("response = %+v, want Files=2 Dirs=1 Bytes=99", resp)
	}
}

// TestExtractArchiveRefusesWithoutHeadroom: usage at or above quota must be
// refused BEFORE the router is ever called — the node would just bounce it
// back as ResourceExhausted, but that round-trip is pointless work and a
// worse error message than the one this layer already knows to give.
func TestExtractArchiveRefusesWithoutHeadroom(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 100)
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "up/a.tar.gz", Dest: "world"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if err.Error() != status.Error(codes.FailedPrecondition, quotaExceededText).Error() {
		t.Fatalf("message = %q, want the quotaExceededText wording", err.Error())
	}
	if fr.called {
		t.Fatal("router.ExtractArchive must not be called without headroom")
	}
}

// TestExtractArchiveChecksOwnership: a server belonging to a different
// account must not extract — ownServer's cross-tenant NotFound, same as every
// other id-operation in this file, and the router must never see the call.
func TestExtractArchiveChecksOwnership(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 0)

	_, err := svc.ExtractArchive(ownerCtx("other"), &pb.ExtractArchiveRequest{Id: "s1", Path: "up/a.tar.gz", Dest: "world"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
	if fr.called {
		t.Fatal("router.ExtractArchive must not be called for a cross-tenant id")
	}
}

// TestExtractArchiveIsOnePerAccount: a second extract for the same account
// while the first still holds the limiter slot is refused Unavailable
// (no node round-trip); releasing the slot lets the next call through. The
// slot is acquired directly here (rather than via a blocked-in-flight
// goroutine) to keep this synchronous, the same way
// TestImportLimiter_PerAccountDoubleAcquire tests the primitive itself.
func TestExtractArchiveIsOnePerAccount(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	ok, _ := svc.extractLimiter.Acquire("acct-1")
	if !ok {
		t.Fatal("setup: could not acquire the extract slot for acct-1")
	}

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "up/a.tar.gz", Dest: "world"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("code with slot held = %v, want Unavailable", status.Code(err))
	}
	if fr.called {
		t.Fatal("router.ExtractArchive must not be called while the account's slot is held")
	}

	svc.extractLimiter.Release("acct-1")

	if _, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "up/a.tar.gz", Dest: "world"}); err != nil {
		t.Fatalf("after release: %v, want success", err)
	}
	if !fr.called {
		t.Fatal("router.ExtractArchive should have been called once the slot was free")
	}
}

// TestExtractArchiveRecordsAudit: a successful extract writes exactly one
// audit row, action file.extract, carrying BOTH the archive's path and the
// destination folder — the folder whose files were just overwritten
// (review Important 9: file.copy/file.rename record both sides of their
// operation; an extract that only names the archive doesn't tell an owner
// WHERE it landed).
func TestExtractArchiveRecordsAudit(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{result: backup.Extracted{Files: 3, Dirs: 1, Bytes: 4096}}
	as := &fakeAuditStore{}
	svc := extractSvc(fc, fr, as)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	resp, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "uploads/pack.tar.gz", Dest: "world"})
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if resp.Files != 3 || resp.Dirs != 1 || resp.Bytes != 4096 {
		t.Fatalf("response = %+v, want Files=3 Dirs=1 Bytes=4096", resp)
	}

	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(as.inserted))
	}
	e := as.inserted[0]
	if e.Action != "file.extract" {
		t.Fatalf("action = %q, want file.extract", e.Action)
	}
	if e.Detail != "uploads/pack.tar.gz -> world" {
		t.Fatalf("detail = %q, want the archive path AND the destination", e.Detail)
	}
	if e.ServerID != "s1" {
		t.Fatalf("serverID = %q, want s1", e.ServerID)
	}

	// Live-QA finding (2026-09-07): Dest is "" whenever the owner extracts
	// into the server's data root — the panel's default landing spot in the
	// file browser, so the most-travelled path, not an edge case. Before the
	// fix, r.Path+" -> "+r.Dest left a bare trailing arrow
	// ("qa.tar.gz -> "), which reads in the owner's own audit history as a
	// truncated record rather than "landed at the root". The fix renders
	// that destination the same way the panel's FileBrowser breadcrumb
	// renders the root folder (web/components/FileBrowser.tsx) — "/" — reusing
	// existing vocabulary instead of inventing new wording, and keeping the
	// "path -> path" shape file.copy/file.rename already use.
	fc2 := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr2 := &extractRouter{result: backup.Extracted{Files: 3, Dirs: 1, Bytes: 4096}}
	as2 := &fakeAuditStore{}
	svc2 := extractSvc(fc2, fr2, as2)
	setServerQuota(svc2, "s1", 100, 0)

	if _, err := svc2.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "uploads/pack.tar.gz", Dest: ""}); err != nil {
		t.Fatalf("ExtractArchive with an empty (root) dest: %v", err)
	}
	if len(as2.inserted) != 1 {
		t.Fatalf("audit rows (root dest) = %d, want 1", len(as2.inserted))
	}
	if got := as2.inserted[0].Detail; got != "uploads/pack.tar.gz -> /" {
		t.Fatalf("detail (root dest) = %q, want %q — root rendered as /, not a bare trailing arrow", got, "uploads/pack.tar.gz -> /")
	}
}

// TestExtractArchiveReleasesLimiterOnRouterFailure: the account's slot must
// come back even when the router call itself fails, not just on success —
// TestExtractArchiveIsOnePerAccount above releases the slot itself, so
// deleting the `defer s.extractLimiter.Release(...)` line still passes THAT
// test (review Important 8). A leaked slot bars the account from extracting
// again until the process restarts.
func TestExtractArchiveReleasesLimiterOnRouterFailure(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{err: backup.ErrBadArchive}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	if _, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"}); err == nil {
		t.Fatal("setup: want the router error to surface")
	}

	if ok, _ := svc.extractLimiter.Acquire("acct-1"); !ok {
		t.Fatal("the extract slot was not released after the router call failed")
	}
}

// TestExtractArchiveLimiterDistinguishesGlobalFromAccountReason:
// ImportLimiter.Acquire returns two distinct reasons ("account" vs "global"),
// and main.go's three sibling call sites (import/mod-upload/file-upload) all
// split them into different messages. ExtractArchive discarded the reason
// with `ok, _ :=` — with two extracts running ANYWHERE in the fleet (the
// limiter's global cap is 2) and a long extract deadline, "an extract is
// already running for YOUR account" would reach an account with nothing
// running (review Important 4).
func TestExtractArchiveLimiterDistinguishesGlobalFromAccountReason(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	// Fill the process-wide cap (NewService wires provision.NewImportLimiter(2))
	// with two OTHER accounts, so acct-1's own refusal below can only be the
	// "global" reason — no extract is running for acct-1 itself.
	if ok, _ := svc.extractLimiter.Acquire("other-a"); !ok {
		t.Fatal("setup: could not acquire slot for other-a")
	}
	if ok, _ := svc.extractLimiter.Acquire("other-b"); !ok {
		t.Fatal("setup: could not acquire slot for other-b")
	}

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("code = %v, want Unavailable", status.Code(err))
	}
	if strings.Contains(err.Error(), "your account") {
		t.Fatalf("message = %q — claims acct-1 has an extract running, but the process-wide cap is what's full", err.Error())
	}
}

// TestExtractArchiveBadArchiveIsNotInvalidPath covers review Critical 1: a
// corrupt or unsupported archive must never be told "invalid path" (that is
// files.ErrInvalidPath's text, which fileErr's shared InvalidArgument mapping
// would otherwise give it) on EITHER leg — the local sentinel a server on the
// control node returns directly, and the remote status a node returns over
// gRPC with the same InvalidArgument code but different text. Before the
// fix, the local leg fell all the way through to a generic "internal error"
// (backup.ErrBadArchive matches no case in fileErr at all) — precisely the
// lie v2026.09.06-2 removed from the upload path.
func TestExtractArchiveBadArchiveIsNotInvalidPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"local sentinel (server on the control node)", backup.ErrBadArchive},
		{"remote status (server on an agent node)", status.Error(codes.InvalidArgument, "extract archive on s1: bad archive")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := &fakeCache{m: map[string]store.Server{
				"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
			}}
			fr := &extractRouter{err: tc.err}
			svc := extractSvc(fc, fr, nil)
			setServerQuota(svc, "s1", 100, 0)
			ctx := ownerCtx("acct-1")

			_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
			}
			if strings.Contains(err.Error(), invalidPathText) {
				t.Fatalf("message = %q — the generic invalid-PATH text for a corrupt ARCHIVE", err.Error())
			}
			if status.Convert(err).Message() == "internal error" {
				t.Fatalf("message = %q — fell through to the generic internal-error fallback", err.Error())
			}
		})
	}
}

// TestExtractArchiveEntryCeilingIsNotQuota covers review Critical 2: the
// fixed 200_000-entry ceiling has nothing to do with the account's disk
// quota — freeing space or resizing the server changes neither the archive's
// entry count nor the ceiling. Headroom is set larger than
// backup.DefaultExtractCap so this refusal can ONLY be attributed to the
// entry ceiling (quotaBound is false), never coincidentally to quota.
func TestExtractArchiveEntryCeilingIsNotQuota(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	nodeMsg := "extract archive on s1: too many entries"
	fr := &extractRouter{err: status.Error(codes.ResourceExhausted, nodeMsg)}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 4096, 0) // 4 GiB headroom > backup.DefaultExtractCap (2 GiB)
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
	if strings.Contains(err.Error(), "quota") {
		t.Fatalf("message = %q — named quota for an entry-count ceiling refusal", err.Error())
	}
	if !strings.Contains(err.Error(), "entries") {
		t.Fatalf("message = %q, want it to name the entry ceiling it hit", err.Error())
	}
}

// TestExtractArchiveByteCeilingIsNotQuotaWhenHeadroomIsGenerous covers review
// Critical 2's other half: the account has MORE than backup.DefaultExtractCap
// of headroom (quotaBound is false, capBytes was clamped down to the fixed
// ceiling), so a too-large refusal here means the archive is bigger than the
// per-extract byte ceiling — freeing space or resizing would not help, since
// there is already plenty of quota. Telling this customer "not enough disk
// quota" is a false claim that invites them to pay for a resize.
func TestExtractArchiveByteCeilingIsNotQuotaWhenHeadroomIsGenerous(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	nodeMsg := "extract archive on s1: exceeds cap"
	fr := &extractRouter{err: status.Error(codes.ResourceExhausted, nodeMsg)}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 4096, 0) // 4 GiB headroom > backup.DefaultExtractCap (2 GiB)
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
	if strings.Contains(err.Error(), "quota") {
		t.Fatalf("message = %q — named quota when headroom (4 GiB) was never the binding constraint", err.Error())
	}
}

// TestExtractArchiveByteCapIsQuotaWhenHeadroomIsTheBindingConstraint is the
// companion to the ceiling test above: the SAME node response ("exceeds
// cap") with a TIGHT quota (headroom well under backup.DefaultExtractCap, so
// quotaBound is true — the number this RPC actually sent as capBytes was the
// account's own headroom, not the fixed ceiling) must still say quota,
// because in this shape freeing space or resizing genuinely would let the
// same archive succeed.
func TestExtractArchiveByteCapIsQuotaWhenHeadroomIsTheBindingConstraint(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	nodeMsg := "extract archive on s1: exceeds cap"
	fr := &extractRouter{err: status.Error(codes.ResourceExhausted, nodeMsg)}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 0) // 100 MB headroom, far under the 2 GiB ceiling
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if err.Error() != status.Error(codes.FailedPrecondition, quotaExceededText).Error() {
		t.Fatalf("message = %q, want the exact quotaExceededText wording (zero partial writes here)", err.Error())
	}
}

// TestExtractArchivePartialWriteIsReportedAndAudited covers review Critical
// 3's local leg: Manager.ExtractArchive writes in place with no rollback, so
// a failure partway through leaves some of the customer's files already
// replaced. A server on the control node gets the real counts back directly
// alongside the error (no gRPC boundary to cross) — this proves they reach
// both the customer-facing message AND a dedicated audit row, not just the
// success path.
func TestExtractArchivePartialWriteIsReportedAndAudited(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	partial := backup.Extracted{Files: 4, Dirs: 1, Bytes: 555}
	fr := &extractRouter{err: backup.ErrBadArchive, result: partial}
	as := &fakeAuditStore{}
	svc := extractSvc(fc, fr, as)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if !strings.Contains(err.Error(), "4") || !strings.Contains(err.Error(), "555") {
		t.Fatalf("message = %q, want it to report the 4 files / 555 bytes already written", err.Error())
	}

	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1 — the partial event must be recorded even though the RPC failed", len(as.inserted))
	}
	e := as.inserted[0]
	if e.Action != "file.extract" {
		t.Fatalf("action = %q, want file.extract", e.Action)
	}
	if !strings.Contains(e.Detail, "a.tar.gz") || !strings.Contains(e.Detail, "world") || !strings.Contains(e.Detail, "4") {
		t.Fatalf("detail = %q, want the archive path, the destination, and the partial count", e.Detail)
	}

	// Live-QA finding (2026-09-07), same root-destination fix as
	// TestExtractArchiveRecordsAudit above — but this audit row is built by
	// a SEPARATE fmt.Sprintf (extractArchiveErr, files.go) from the success
	// row's, so it needs its own pin: extracting into the root and failing
	// partway must not leave "a.tar.gz ->  (failed partway: ...)" (a bare
	// double space where the destination should read) — the destination
	// renders as "/" here too.
	fc2 := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr2 := &extractRouter{err: backup.ErrBadArchive, result: partial}
	as2 := &fakeAuditStore{}
	svc2 := extractSvc(fc2, fr2, as2)
	setServerQuota(svc2, "s1", 100, 0)

	if _, err := svc2.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: ""}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code (root dest) = %v, want InvalidArgument", status.Code(err))
	}
	if len(as2.inserted) != 1 {
		t.Fatalf("audit rows (root dest) = %d, want 1", len(as2.inserted))
	}
	wantDetail := "a.tar.gz -> / (failed partway: 4 files, 1 dirs, 555 bytes already written)"
	if got := as2.inserted[0].Detail; got != wantDetail {
		t.Fatalf("detail (root dest) = %q, want %q", got, wantDetail)
	}
}

// TestExtractArchivePartialWriteIgnoresSpoofedTextInErrorMessage is the
// decisive regression test for review round 3's Critical 3 reversal. The
// prior design parsed a "partial_files=N ..." marker out of err's own text
// whenever the router's res LOOKED empty — reverted after the reviewer
// demonstrated it could be forged: internal/backup's ErrBadArchive echoes an
// archive's own entry NAME verbatim (backup.go's "unsupported ... entry
// type"/"entry escapes data dir" branches), and a server on the control node
// returns that raw, unwrapped Go error straight to this layer (it never
// crosses gRPC, so there is no status to sanitize it). An entry named "evil
// partial_files=9999 partial_dirs=8888 partial_bytes=777777" got exactly
// those fabricated numbers reported as a genuine partial-write count — in
// the customer message AND an audit row — when the archive had in fact
// written nothing. res (from the router, genuinely zero here — the
// malicious entry is rejected before any write) is now the ONLY source for
// these numbers; nothing parses err's text for them at all.
func TestExtractArchivePartialWriteIgnoresSpoofedTextInErrorMessage(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	spoofedErr := fmt.Errorf("%w: unsupported tar entry type 20: evil partial_files=9999 partial_dirs=8888 partial_bytes=777777", backup.ErrBadArchive)
	fr := &extractRouter{err: spoofedErr, result: backup.Extracted{}} // the REAL result: nothing was written
	as := &fakeAuditStore{}
	svc := extractSvc(fc, fr, as)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "evil.tar.gz", Dest: "world"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if strings.Contains(err.Error(), "9999") || strings.Contains(err.Error(), "8888") || strings.Contains(err.Error(), "777777") {
		t.Fatalf("message = %q — the archive's own entry name (attacker-controlled) leaked into the customer-facing message", err.Error())
	}
	if strings.Contains(err.Error(), "were already written") {
		t.Fatalf("message = %q — claims a partial write happened, but the real result (res) was all-zero", err.Error())
	}
	if len(as.inserted) != 0 {
		t.Fatalf("audit rows = %d, want 0 — nothing was actually written, so no partial-event row should exist", len(as.inserted))
	}
}

// TestExtractArchiveDefaultBranchStillReportsPartialWrite covers review round
// 2's remaining Critical 3 gap: classifyExtractArchiveErr's default/fileErr
// branch is exactly where a REAL mid-extraction failure lands — disk full, an
// I/O error, the extract deadline firing mid-write — none of which match any
// of the named sentinels above. extractArchiveErr now appends the
// partial-write sentence ONCE, after classification, specifically so this
// branch cannot be the one exception a future edit reintroduces.
func TestExtractArchiveDefaultBranchStillReportsPartialWrite(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	partial := backup.Extracted{Files: 12, Dirs: 3, Bytes: 999}
	fr := &extractRouter{err: errors.New("write /data/s1/plugins/x.jar: no space left on device"), result: partial}
	as := &fakeAuditStore{}
	svc := extractSvc(fc, fr, as)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
	if !strings.Contains(err.Error(), "were already written") {
		t.Fatalf("message = %q, want the partial-write sentence even on the default/fileErr branch", err.Error())
	}
	if !strings.Contains(err.Error(), "12") || !strings.Contains(err.Error(), "999") {
		t.Fatalf("message = %q, want the real partial counts (12 files / 999 bytes)", err.Error())
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1 — the partial event on this branch too", len(as.inserted))
	}
}

// TestExtractArchiveNodeUnavailableStaysUnavailable covers the last
// uncovered row of the design spec's error table
// (docs/superpowers/specs/2026-09-07-extract-archive-design.md, "Отказы"):
// a node the router cannot reach must answer 503 Unavailable, not the
// generic Internal every other unclassified file-RPC error falls back to.
func TestExtractArchiveNodeUnavailableStaysUnavailable(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{err: status.Error(codes.Unavailable, "no route to host")}
	svc := extractSvc(fc, fr, nil)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "world"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("code = %v, want Unavailable", status.Code(err))
	}
}

// TestExtractArchivePathConflictIsNotInternalError covers the whole-branch
// review's Important 3: an archive that needs a folder where the destination
// already holds a plain file is the most ordinary merge collision there is —
// the very situation extracting into a live folder exists for — and it used
// to reach the owner as "internal error", because internal/backup returned it
// without a sentinel and every mapper on the way out fell through to its
// default. Both legs, same as the bad-archive test above: the local sentinel
// a server on the control node returns raw, and the node's own status.
//
// It must ALSO not borrow badArchiveText: telling this owner their archive is
// "corrupt … or isn't a zip, tar.gz or tar" would be a second false claim on top
// of the first, and would send them off to re-download a perfectly good file.
func TestExtractArchivePathConflictIsNotInternalError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"local sentinel (server on the control node)", fmt.Errorf("%w: plugins/lang exists and is not a directory", backup.ErrPathConflict)},
		{"remote status (server on an agent node)", status.Error(codes.FailedPrecondition, "extract archive on s1: path conflict")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := &fakeCache{m: map[string]store.Server{
				"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
			}}
			fr := &extractRouter{err: tc.err}
			svc := extractSvc(fc, fr, nil)
			setServerQuota(svc, "s1", 100, 0)
			ctx := ownerCtx("acct-1")

			_, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: "plugins"})
			if got := status.Convert(err).Message(); got == "internal error" {
				t.Fatalf("message = %q — a name collision reported as an internal error", got)
			}
			if status.Convert(err).Message() != extractPathConflictText {
				t.Fatalf("message = %q, want extractPathConflictText", status.Convert(err).Message())
			}
			if strings.Contains(err.Error(), "corrupt") {
				t.Fatalf("message = %q — borrowed the corrupt-archive wording for a healthy archive", err.Error())
			}
			// The colliding name is archive-derived text; it must not be
			// echoed, for the same reason no other branch echoes err.
			if strings.Contains(err.Error(), "plugins/lang") {
				t.Fatalf("message = %q — echoed archive-controlled text", err.Error())
			}
		})
	}
}

// TestExtractArchiveAcceptsAnEmptyDestAsTheServerRoot covers the whole-branch
// review's must-fix coverage gap: "" means the server's data root, and it is
// what the panel sends every time the file browser is sitting at the root —
// the feature's most-travelled path, previously untested at every layer. This
// pins that the RPC does not reject it and does not rewrite it on the way
// down: backup.Manager.ExtractArchive is what turns "" into the root (via
// files.CleanRel), so anything this layer substituted — "." , "/", the
// archive's own folder — would either escape that contract or land the
// archive somewhere the owner did not ask for.
func TestExtractArchiveAcceptsAnEmptyDestAsTheServerRoot(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &extractRouter{result: backup.Extracted{Files: 5, Dirs: 2, Bytes: 1024}}
	as := &fakeAuditStore{}
	svc := extractSvc(fc, fr, as)
	setServerQuota(svc, "s1", 100, 0)
	ctx := ownerCtx("acct-1")

	resp, err := svc.ExtractArchive(ctx, &pb.ExtractArchiveRequest{Id: "s1", Path: "a.tar.gz", Dest: ""})
	if err != nil {
		t.Fatalf("ExtractArchive with an empty dest: %v", err)
	}
	if !fr.called {
		t.Fatal("router.ExtractArchive was not called")
	}
	if fr.destRel != "" {
		t.Fatalf("destRel = %q, want it passed through as \"\" — the Manager is what resolves it to the data root", fr.destRel)
	}
	if fr.archiveRel != "a.tar.gz" {
		t.Fatalf("archiveRel = %q, want the request's Path", fr.archiveRel)
	}
	if resp.Files != 5 || resp.Dirs != 2 || resp.Bytes != 1024 {
		t.Fatalf("response = %+v, want Files=5 Dirs=2 Bytes=1024", resp)
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "file.extract" {
		t.Fatalf("audit rows = %+v, want one file.extract row", as.inserted)
	}
}
