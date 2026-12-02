package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	"mchost/internal/files"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// filesRouter wraps fakeRouter and overrides the file methods so tests can
// control the returned entries/errors without touching fakeRouter's generic stubs.
type filesRouter struct {
	fakeRouter
	entries    []cluster.FileEntry
	content    []byte
	invalid    bool
	deleted    []string
	renameFrom string
	renameTo   string
	mkdirPath  string
	mkdirErr   error
	copyFrom   string
	copyTo     string
	copyMax    int64
	writeErr   error
	createErr  error
	createPath string
	createBody []byte
	renameErr  error
	copyErr    error
	statRes    cluster.StatResult
	statPath   string
	statErr    error
	statCalls  int
}

func (f *filesRouter) ListFiles(_ context.Context, serverID, path string) ([]cluster.FileEntry, error) {
	if f.invalid {
		return nil, files.ErrInvalidPath
	}
	return f.entries, nil
}
func (f *filesRouter) ReadFile(_ context.Context, serverID, path string) ([]byte, bool, error) {
	return f.content, false, nil
}
func (f *filesRouter) WriteFile(_ context.Context, serverID, path string, content []byte) error {
	return f.writeErr
}
func (f *filesRouter) CreateFile(_ context.Context, serverID, path string, content []byte) error {
	f.createPath = path
	f.createBody = content
	return f.createErr
}
func (f *filesRouter) DeleteFile(_ context.Context, serverID, path string) error {
	if f.invalid {
		return files.ErrInvalidPath
	}
	f.deleted = append(f.deleted, path)
	return nil
}
func (f *filesRouter) RenamePath(_ context.Context, serverID, from, to string) error {
	f.renameFrom = from
	f.renameTo = to
	return f.renameErr
}
func (f *filesRouter) Mkdir(_ context.Context, serverID, path string) error {
	f.mkdirPath = path
	return f.mkdirErr
}
func (f *filesRouter) CopyPath(_ context.Context, serverID, from, to string, maxBytes int64) (int64, error) {
	f.copyFrom = from
	f.copyTo = to
	f.copyMax = maxBytes
	return 0, f.copyErr
}
func (f *filesRouter) StatPath(_ context.Context, serverID, path string) (cluster.StatResult, error) {
	f.statCalls++
	f.statPath = path
	return f.statRes, f.statErr
}

func filesSvc(fc *fakeCache, fr *filesRouter) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
}

func TestFileRPCs(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}

	// list ok
	svc := filesSvc(fc, &filesRouter{entries: []cluster.FileEntry{{Name: "server.properties", Size: 7}}})
	r, err := svc.ListFiles(ctx, &pb.ListFilesRequest{Id: "s1", Path: ""})
	if err != nil || len(r.Entries) != 1 || r.Entries[0].Name != "server.properties" {
		t.Fatalf("list: %+v %v", r, err)
	}
	// missing server -> NotFound
	if _, err := svc.ListFiles(ctx, &pb.ListFilesRequest{Id: "nope"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing code = %v", status.Code(err))
	}
	// invalid path -> InvalidArgument
	bad := filesSvc(fc, &filesRouter{invalid: true})
	if _, err := bad.ListFiles(ctx, &pb.ListFilesRequest{Id: "s1", Path: "../x"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid path code = %v", status.Code(err))
	}
}

func TestRenameAndMkdirOwnershipAndDelegation(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	fr := &filesRouter{}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	// RenamePath delegates to router with the right args.
	if _, err := svc.RenamePath(ctx, &pb.RenamePathRequest{Id: "s1", From: "a", To: "b"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if fr.renameFrom != "a" || fr.renameTo != "b" {
		t.Fatalf("rename not delegated: from=%q to=%q", fr.renameFrom, fr.renameTo)
	}

	// Mkdir delegates to router with the right path.
	if _, err := svc.Mkdir(ctx, &pb.MkdirRequest{Id: "s1", Path: "world"}); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if fr.mkdirPath != "world" {
		t.Fatalf("mkdir not delegated: path=%q", fr.mkdirPath)
	}

	// Cross-tenant id → NotFound (ensureServer).
	if _, err := svc.Mkdir(ownerCtx("other"), &pb.MkdirRequest{Id: "s1", Path: "x"}); status.Code(err) != codes.NotFound {
		t.Fatalf("ownership: got %v, want NotFound", err)
	}
}

// setServerQuota sets DiskQuotaMB and DiskUsageMB on the cached server "s1"
// so ownServer returns a server with those quota fields set.
func setServerQuota(svc *Service, id string, quotaMB, usageMB int64) {
	fc := svc.cache.(*fakeCache)
	srv := fc.m[id]
	srv.DiskQuotaMB = quotaMB
	u := usageMB
	srv.DiskUsageMB = &u
	fc.m[id] = srv
}

func TestCopyPathEnforcesQuotaHeadroom(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &filesRouter{}
	svc := filesSvc(fc, fr)
	// Wire disk tiers so DiskForRAM resolves (quota comes from DiskQuotaMB override, but needed for fallback).
	svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 4096, DiskMB: 15360}}, 10240)
	ctx := ownerCtx("acct-1")

	// quota=10MB, usage=9MB → headroom=1MB; router must receive maxBytes=1<<20.
	setServerQuota(svc, "s1", 10, 9)
	if _, err := svc.CopyPath(ctx, &pb.CopyPathRequest{Id: "s1", From: "a", To: "b"}); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if fr.copyMax != 1<<20 {
		t.Fatalf("copy cap = %d, want %d", fr.copyMax, 1<<20)
	}

	// No headroom (usage >= quota) → FailedPrecondition, router NOT called.
	setServerQuota(svc, "s1", 10, 10)
	fr.copyMax = -1
	if _, err := svc.CopyPath(ctx, &pb.CopyPathRequest{Id: "s1", From: "a", To: "b"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no headroom: got %v, want FailedPrecondition", err)
	}
	if fr.copyMax != -1 {
		t.Fatal("router should not be called when no headroom")
	}

	// Cross-tenant → NotFound, router NOT called.
	fr.copyMax = -1
	setServerQuota(svc, "s1", 10, 5)
	if _, err := svc.CopyPath(ownerCtx("other"), &pb.CopyPathRequest{Id: "s1", From: "a", To: "b"}); status.Code(err) != codes.NotFound {
		t.Fatalf("ownership: got %v, want NotFound", err)
	}
	if fr.copyMax != -1 {
		t.Fatal("router should not be called for cross-tenant")
	}
}

// TestCopyPathRouterErrTooLarge checks that when the router returns
// files.ErrTooLarge (local copy exceeded the headroom cap), CopyPath maps it
// to FailedPrecondition — not InvalidArgument.
func TestCopyPathRouterErrTooLarge(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &filesRouter{copyErr: files.ErrTooLarge}
	svc := filesSvc(fc, fr)
	svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 4096, DiskMB: 15360}}, 10240)
	ctx := ownerCtx("acct-1")

	// Give enough headroom so the zero-headroom guard doesn't fire first.
	setServerQuota(svc, "s1", 100, 0)
	_, err := svc.CopyPath(ctx, &pb.CopyPathRequest{Id: "s1", From: "a", To: "b"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("CopyPath ErrTooLarge: got %v, want FailedPrecondition", err)
	}
}

// TestCopyPathRouterErrDestinationExists checks that files.ErrDestinationExists
// (S2b-2b Task 2 review finding — a directory on either side of a rename/copy
// collision, internal/files.Copy) surfaces as AlreadyExists, not swallowed by
// CopyPath's own FailedPrecondition-for-quota override (which only fires for
// files.ErrTooLarge or an already-FailedPrecondition status — a local
// ErrDestinationExists sentinel is neither).
func TestCopyPathRouterErrDestinationExists(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", RamMB: 4096},
	}}
	fr := &filesRouter{copyErr: files.ErrDestinationExists}
	svc := filesSvc(fc, fr)
	svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 4096, DiskMB: 15360}}, 10240)
	ctx := ownerCtx("acct-1")

	setServerQuota(svc, "s1", 100, 0)
	_, err := svc.CopyPath(ctx, &pb.CopyPathRequest{Id: "s1", From: "a", To: "b"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("CopyPath ErrDestinationExists: got %v, want AlreadyExists", err)
	}
}

// TestRenamePathRouterErrDestinationExists is RenamePath's half of the same
// check — the review's Important 4 (round 2): files.Rename got its own
// pre-flight guard for this exact collision shape (previously it had none at
// all, so this same mistake surfaced as Internal for Rename while Copy
// already said AlreadyExists). This is a ROUTER-level test — `renameErr` is
// a hardcoded files.ErrDestinationExists, not files.Rename's own logic — so
// it only proves fileErr's mapping (AlreadyExists -> 409) is reached for
// whichever collision shape actually returns that sentinel. It is NOT a
// claim that Rename and Copy give the same answer for every
// directory-involving collision: a later narrowing (whole-branch review,
// Important 4) means they diverge for one shape (dir onto an existing EMPTY
// dir — Copy still refuses it, Rename now allows it; see files.go's Rename
// doc and TestRenameDirectoryOntoExistingEmptyDirectorySucceeds,
// internal/files/files_test.go). RenamePath has no quota-override to route
// around (unlike CopyPath), so this is a narrower test than CopyPath's own
// equivalent above by exactly that much.
func TestRenamePathRouterErrDestinationExists(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1"},
	}}
	fr := &filesRouter{renameErr: files.ErrDestinationExists}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	_, err := svc.RenamePath(ctx, &pb.RenamePathRequest{Id: "s1", From: "a", To: "b"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("RenamePath ErrDestinationExists: got %v, want AlreadyExists", err)
	}
}

// TestCreateFileOwnerCreates is the happy path: the owner creates a NEW file
// and CreateFile delegates to the router with the exact path/content, exactly
// like WriteFile's own delegation (TestWriteFileErrTooLarge below exercises
// WriteFile's error mapping the same way).
func TestCreateFileOwnerCreates(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	fr := &filesRouter{}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	if _, err := svc.CreateFile(ctx, &pb.CreateFileRequest{Id: "s1", Path: "new.txt", Content: []byte("hello")}); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if fr.createPath != "new.txt" || string(fr.createBody) != "hello" {
		t.Fatalf("CreateFile not delegated: path=%q body=%q", fr.createPath, fr.createBody)
	}
}

// TestCreateFileOversizedRejectedBeforeRouter: content over files.WriteCap
// must be refused as InvalidArgument/fileTooLargeText WITHOUT ever reaching
// the router. The router here is primed with exactly what an AGENT node's
// clustersvc.fileOpStatus would answer for the identical files.ErrTooLarge —
// FailedPrecondition, the disk-quota text — which is what a caller would get
// if this pre-check were removed (or only ran for control-node servers): the
// oversized-content case would then be told to free disk or resize a server
// that may be nearly empty, for a fixed 32 MiB write cap that has nothing to
// do with quota (review finding, S2b-2c Task 2). Asserting createPath stays
// empty is what proves the router (and therefore this quota-flavored answer)
// was never reached, on EITHER node kind.
func TestCreateFileOversizedRejectedBeforeRouter(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	fr := &filesRouter{createErr: status.Error(codes.FailedPrecondition, "create file s1: exceeds disk quota")}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	oversized := make([]byte, files.WriteCap+1)
	_, err := svc.CreateFile(ctx, &pb.CreateFileRequest{Id: "s1", Path: "big.bin", Content: oversized})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("CreateFile oversized: code = %v, want InvalidArgument", status.Code(err))
	}
	if got := status.Convert(err).Message(); got != fileTooLargeText {
		t.Fatalf("CreateFile oversized: message = %q, want %q", got, fileTooLargeText)
	}
	if fr.createPath != "" {
		t.Fatalf("router must not be reached for an oversized create, but createPath = %q", fr.createPath)
	}
}

// TestCreateFileOverExistingIsAlreadyExists: creating over an occupied path
// (the router surfaces files.ErrDestinationExists, exactly what
// internal/files.FileStore.Create returns for O_EXCL's EEXIST — S2b-2c Task
// 1) must answer AlreadyExists with the SAME canonical text rename/copy
// already use (destinationExistsText) — no new wording introduced for this
// slice, per the plan's honesty note.
func TestCreateFileOverExistingIsAlreadyExists(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	fr := &filesRouter{createErr: files.ErrDestinationExists}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	_, err := svc.CreateFile(ctx, &pb.CreateFileRequest{Id: "s1", Path: "taken.txt", Content: []byte("clobber")})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("CreateFile over existing: code = %v, want AlreadyExists", status.Code(err))
	}
	if got := status.Convert(err).Message(); got != destinationExistsText {
		t.Fatalf("CreateFile over existing: message = %q, want %q", got, destinationExistsText)
	}
}

// TestMkdirOverExistingIsAlreadyExists is Mkdir's own instance of
// TestCreateFileOverExistingIsAlreadyExists above: whole-branch review I1
// found Mkdir shared CreateFile's collision gap (internal/files.FileStore.Mkdir
// used to repair-and-succeed on a taken final path instead of refusing it),
// so the router surfacing files.ErrDestinationExists for Mkdir must map
// through fileErr the same way it already does for Create/Rename/Copy — the
// generic case in fileErr's switch, not new wiring, but unpinned for this
// RPC specifically until now.
func TestMkdirOverExistingIsAlreadyExists(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	fr := &filesRouter{mkdirErr: files.ErrDestinationExists}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	_, err := svc.Mkdir(ctx, &pb.MkdirRequest{Id: "s1", Path: "plugins"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("Mkdir over existing: code = %v, want AlreadyExists", status.Code(err))
	}
	if got := status.Convert(err).Message(); got != destinationExistsText {
		t.Fatalf("Mkdir over existing: message = %q, want %q", got, destinationExistsText)
	}
}

// TestCreateFileRemoteAlreadyExistsReplacesNodeMessage is CreateFile's own
// instance of the leak guard TestFileErrNeverLeaksTheRemoteMessage already
// proves generically (via StatPath) for fileErr as a whole: a real AGENT
// node's AlreadyExists status carries clustersvc.fileOpStatus's own message,
// which is built from the raw store error and embeds the data plane's
// absolute host path (fileOpStatus's "%s %s: destination exists and can't be
// replaced this way" — see nodeserver.go). CreateFile is a NEW content-
// carrying path that reaches that same remote-status branch of fileErr, so
// this pins — for this RPC specifically, not just fileErr in the abstract —
// that the node's own message is discarded and replaced with our canonical
// destinationExistsText, never concatenated or passed through.
func TestCreateFileRemoteAlreadyExistsReplacesNodeMessage(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	nodeMsg := "create file s1: destination exists and can't be replaced this way: /srv/mchost/data/s1/taken.txt"
	fr := &filesRouter{createErr: status.Error(codes.AlreadyExists, nodeMsg)}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	_, err := svc.CreateFile(ctx, &pb.CreateFileRequest{Id: "s1", Path: "taken.txt", Content: []byte("clobber")})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("CreateFile remote AlreadyExists: code = %v, want AlreadyExists", status.Code(err))
	}
	got := status.Convert(err).Message()
	if got != destinationExistsText {
		t.Fatalf("CreateFile remote AlreadyExists: message = %q, want exactly %q", got, destinationExistsText)
	}
	if strings.Contains(got, "/srv/mchost/data") {
		t.Fatalf("the node's host path leaked to the caller: %q", got)
	}
}

// TestCreateFileCrossTenantIsNotFound is the ownership half: a cross-tenant
// caller must get NotFound, not AlreadyExists — even though the router's own
// createErr is set here to ErrDestinationExists (standing in for "the file
// really does exist for its actual owner"), ensureServer runs BEFORE the
// router is ever asked, so that fact never has a chance to leak to a caller
// who does not own the server. The message (ownServer's own "server %q not
// found", not fileErr's text — ownership is rejected before fileErr is ever
// reached) must not mention "exists", which would confirm a file is there on
// a server the caller doesn't own.
func TestCreateFileCrossTenantIsNotFound(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	fr := &filesRouter{createErr: files.ErrDestinationExists}
	svc := filesSvc(fc, fr)

	_, err := svc.CreateFile(ownerCtx("other"), &pb.CreateFileRequest{Id: "s1", Path: "taken.txt", Content: []byte("x")})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("CreateFile cross-tenant: code = %v, want NotFound", status.Code(err))
	}
	msg := status.Convert(err).Message()
	if !strings.Contains(msg, "not found") {
		t.Fatalf("CreateFile cross-tenant: message = %q, want it to say not found", msg)
	}
	if strings.Contains(msg, "exist") {
		t.Fatalf("CreateFile cross-tenant: message = %q, must not confirm the file exists", msg)
	}
	if fr.createPath != "" {
		t.Fatalf("router must not be called for a cross-tenant id, but createPath = %q", fr.createPath)
	}
}

// TestCreateFileOnOldAgentIsFailedPrecondition pins the entire reason this
// slice used a new RPC instead of an `exclusive` field on WriteFile (plan,
// "Почему новый RPC, а не поле"): on a mixed fleet, an agent older than
// CreateFile does not know the method and answers Unimplemented. That MUST
// reach the owner as fileErr's honest "this node is updating" refusal — not
// Internal ("internal error", the pre-existing default-branch fallback this
// case exists specifically to preempt), and above all not a success, which is
// exactly what a field-based design would have silently produced: an old
// agent ignoring an unknown proto3 field and overwriting the file while the
// panel claims the collision was refused. This is the one place in the whole
// slice where that design choice is observable at all, so it is pinned here
// rather than left resting on the fileErr switch being read correctly by eye.
func TestCreateFileOnOldAgentIsFailedPrecondition(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acct-1"}}}
	fr := &filesRouter{createErr: status.Error(codes.Unimplemented, "unknown method CreateFile")}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	r, err := svc.CreateFile(ctx, &pb.CreateFileRequest{Id: "s1", Path: "new.txt", Content: []byte("hello")})
	if err == nil {
		t.Fatalf("CreateFile against an agent that cannot create returned %+v and no error — a silent success on an old agent is exactly the failure mode the new-RPC design exists to avoid", r)
	}
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Fatalf("CreateFile on Unimplemented: code = %v, want FailedPrecondition (not Internal's default-branch fallback)", got)
	}
	if got := status.Convert(err).Message(); got != nodeUpdatingText {
		t.Fatalf("CreateFile on Unimplemented: message = %q, want %q", got, nodeUpdatingText)
	}
}

// TestWriteFileErrTooLarge checks that when the router returns files.ErrTooLarge
// from WriteFile, the RPC returns InvalidArgument ("file too large"), not
// FailedPrecondition. This locks in that fileErr's ErrTooLarge mapping is
// InvalidArgument and that CopyPath's FailedPrecondition logic is local to CopyPath.
func TestWriteFileErrTooLarge(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1"},
	}}
	fr := &filesRouter{writeErr: files.ErrTooLarge}
	svc := filesSvc(fc, fr)
	ctx := ownerCtx("acct-1")

	_, err := svc.WriteFile(ctx, &pb.WriteFileRequest{Id: "s1", Path: "big.bin", Content: []byte("x")})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("WriteFile ErrTooLarge: got %v, want InvalidArgument", err)
	}
}

// --- Task 5: GetServerBuild ---

// TestGetServerBuild verifies the happy path (both numbers real, they differ
// -> update_available), ownership (missing/cross-tenant id -> NotFound), and
// that the router is called with the resolved server, exactly like ListFiles
// above.
func TestGetServerBuild(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", Type: "PAPER", Version: "1.21.11"},
	}}
	fr := &filesRouter{}
	fr.serverBuild = cluster.ServerBuild{Build: "132", Jar: "/data/paper-1.21.11-132.jar"}
	svc := filesSvc(fc, fr)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "141", true
	}))
	ctx := ownerCtx("acct-1")

	resp, err := svc.GetServerBuild(ctx, &pb.GetServerBuildRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("GetServerBuild: %v", err)
	}
	if resp.InstalledBuild != "132" {
		t.Fatalf("InstalledBuild = %q, want 132", resp.InstalledBuild)
	}
	if resp.LatestBuild != "141" {
		t.Fatalf("LatestBuild = %q, want 141", resp.LatestBuild)
	}
	if !resp.UpdateAvailable {
		t.Fatal("want UpdateAvailable = true (132 != 141)")
	}

	// Missing server -> NotFound, ownServer runs before the router is asked.
	if _, err := svc.GetServerBuild(ctx, &pb.GetServerBuildRequest{Id: "nope"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing code = %v", status.Code(err))
	}
	// Cross-tenant id -> NotFound (existence not leaked).
	if _, err := svc.GetServerBuild(ownerCtx("other"), &pb.GetServerBuildRequest{Id: "s1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("ownership: got %v, want NotFound", err)
	}
}

// TestGetServerBuildStaysSilentWhenVendorUnknown is the honesty invariant: the
// vendor being down must not turn into a claim. No latest number, no "update
// available" — just the build we can see on disk.
func TestGetServerBuildStaysSilentWhenVendorUnknown(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", Type: "PAPER", Version: "1.21.11"},
	}}
	fr := &filesRouter{}
	fr.serverBuild = cluster.ServerBuild{Build: "132"}
	svc := filesSvc(fc, fr)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "", false // vendor unreachable, nothing cached
	}))

	got, err := svc.GetServerBuild(ownerCtx("acct-1"), &pb.GetServerBuildRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.InstalledBuild != "132" {
		t.Fatalf("InstalledBuild should still read from disk, got %q", got.InstalledBuild)
	}
	if got.LatestBuild != "" || got.UpdateAvailable {
		t.Fatalf("want no claim, got latest=%q update=%v", got.LatestBuild, got.UpdateAvailable)
	}
}

// TestGetServerBuildNoProbeNeverClaimsUpdate mirrors a nil BuildProbe (Task 4's
// zero value — SetBuildProbe never called, e.g. an older deployment): must
// behave exactly like vendor-unknown, never a nil-pointer panic.
func TestGetServerBuildNoProbeNeverClaimsUpdate(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", Type: "PAPER", Version: "1.21.11"},
	}}
	fr := &filesRouter{}
	fr.serverBuild = cluster.ServerBuild{Build: "132"}
	svc := filesSvc(fc, fr) // SetBuildProbe never called

	got, err := svc.GetServerBuild(ownerCtx("acct-1"), &pb.GetServerBuildRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.LatestBuild != "" || got.UpdateAvailable {
		t.Fatalf("want no claim without a probe, got latest=%q update=%v", got.LatestBuild, got.UpdateAvailable)
	}
}

// TestGetServerBuildEmptyInstalledNeverClaimsUpdate: nothing provably
// installed (never baked, version just changed, custom jar) must never claim
// an update even when the vendor answers — with no on-disk baseline to
// compare against, "update available" is a claim we cannot back.
func TestGetServerBuildEmptyInstalledNeverClaimsUpdate(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", Type: "PAPER", Version: "1.21.11"},
	}}
	fr := &filesRouter{} // serverBuild zero value: Build == ""
	svc := filesSvc(fc, fr)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "141", true
	}))

	got, err := svc.GetServerBuild(ownerCtx("acct-1"), &pb.GetServerBuildRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.InstalledBuild != "" {
		t.Fatalf("InstalledBuild = %q, want empty (nothing on disk)", got.InstalledBuild)
	}
	if got.UpdateAvailable {
		t.Fatal("no installed build to compare against — update_available must be false")
	}
}

// TestGetServerBuildNeverAdvertisesDowngradeAsUpdate is Task 5 review Finding
// 2: mcbuilds caches the vendor's answer for 30 minutes and serves last-good
// on vendor error, so it can lag an install that already pulled a newer jar
// straight from the vendor. installed=141 / cached-latest=132 must NOT read
// as "update available: 132" — that would advertise a downgrade as an
// upgrade. update_available must require the latest to be STRICTLY newer
// than what's installed, not merely different.
func TestGetServerBuildNeverAdvertisesDowngradeAsUpdate(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", Type: "PAPER", Version: "1.21.11"},
	}}
	fr := &filesRouter{}
	fr.serverBuild = cluster.ServerBuild{Build: "141"}
	svc := filesSvc(fc, fr)
	svc.SetBuildProbe(probeFunc(func(context.Context, string, string) (string, bool) {
		return "132", true // stale cache: vendor has since shipped 141
	}))

	got, err := svc.GetServerBuild(ownerCtx("acct-1"), &pb.GetServerBuildRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.LatestBuild != "132" {
		t.Fatalf("LatestBuild = %q, want 132 (reporting is unchanged)", got.LatestBuild)
	}
	if got.UpdateAvailable {
		t.Fatalf("installed=141 > latest=132: got UpdateAvailable=true, want false (not a downgrade advertised as an upgrade)")
	}
}

// TestGetServerBuildRouterErrorIsInternal covers the codes.Internal branch at
// files.go: when the router fails to reach the owning node (e.g. the agent is
// unreachable), the RPC must return a generic Internal error — not leak the
// underlying error, and not panic on a zero-value ServerBuild (Task 5 review
// Finding 4: this branch was previously unexercised by any test).
func TestGetServerBuildRouterErrorIsInternal(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", Type: "PAPER", Version: "1.21.11"},
	}}
	fr := &filesRouter{}
	fr.serverBuildErr = errors.New("dial agent: connection refused")
	svc := filesSvc(fc, fr)

	_, err := svc.GetServerBuild(ownerCtx("acct-1"), &pb.GetServerBuildRequest{Id: "s1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("router error: got %v, want Internal", err)
	}
}
