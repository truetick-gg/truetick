package cluster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

const bufSize = 1024 * 1024

// fakeNodeServer records received calls.
type fakeNodeServer struct {
	clusterv1.UnimplementedNodeServiceServer
	startedSpecID string
	capacity      *clusterv1.CapacitySnapshot
	// files/console/backup tracking
	listedServerID  string
	listedPath      string
	readServerID    string
	readPath        string
	wroteServerID   string
	wrotePath       string
	wroteContent    []byte
	createdServerID string
	createdPath     string
	createdContent  []byte
	createErr       error
	deletedServerID string
	deletedPath     string
	ranServerID     string
	ranCmd          string
	ranOutput       string
	// ranPreferConsole records RunCommandReq.PreferConsole; ranDelivery is the
	// canned RunCommandResp.Delivery the handler returns (Task 4).
	ranPreferConsole bool
	ranDelivery      string
	resetServerID    string
	installSpecID    string
	backupServerID   string
	backupKind       string
	listedBackupID   string
	restoredBackupID string
	deletedBackupID  string
	// backupDeadlineIn records how far in the future the ctx deadline observed
	// by CreateBackup was, at the moment the handler ran (C2 test below).
	backupDeadlineIn time.Duration
	// restoreDeadlineIn is backupDeadlineIn's restore-side counterpart
	// (whole-branch review C1, 2026-08-05).
	restoreDeadlineIn time.Duration
	// extractReq records the last ExtractArchive request received; extractDeadlineIn
	// records how far in the future its ctx deadline was, at the moment the handler
	// ran — same pattern as backupDeadlineIn, proving extraction gets its own
	// long-running timeout instead of sharing the 30s rpcCtx budget (Task 4).
	extractReq        *clusterv1.ExtractArchiveReq
	extractDeadlineIn time.Duration
	// extractErr, when set, is returned by ExtractArchive instead of the
	// canned success response — lets tests simulate a failed node call,
	// including one carrying a typed status detail (extract_test.go).
	extractErr error
	// transferSnapshot tracking (task-6 review IMPORTANT finding 4).
	transferSnapshotServerID   string
	transferSnapshotDeadlineIn time.Duration
	// streaming
	downloadChunks         [][]byte // content to stream for DownloadBackup
	downloadedBackupID     string   // backupID the DownloadBackup RPC was called with
	importedServerID       string
	importedData           []byte
	importedBackupServerID string
	importedBackupID       string
	importedBackupData     []byte
	uploadServerID         string
	uploadPath             string
	uploadData             []byte
	uploadExpectedSize     int64
	uploadCapBytes         int64
	// rejectAfterHeader, when set, makes the client-streaming handlers below
	// return it as soon as the header frame has arrived, instead of draining
	// the stream. That is what a REAL agent does when the upload trips its
	// cap (nodeserver.go returns ResourceExhausted the moment `written`
	// passes the limit) — and it is the only shape under which the client's
	// own Send starts failing with io.EOF while the useful status sits
	// unread on the stream.
	rejectAfterHeader error
	// deprovisionKeepBackupID records the id received by DeprovisionKeepBackup
	// (Task B5 review fix).
	deprovisionKeepBackupID string
	// provisionFresh records StartRequest.fresh of every Provision call, in
	// order — what the agent's handler branches on.
	provisionFresh []bool
}

func (f *fakeNodeServer) StartAsync(_ context.Context, req *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	if req.Spec != nil {
		f.startedSpecID = req.Spec.Id
	}
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) GetCapacity(_ context.Context, _ *clusterv1.Empty) (*clusterv1.CapacitySnapshot, error) {
	if f.capacity != nil {
		return f.capacity, nil
	}
	return &clusterv1.CapacitySnapshot{
		CoresUsable:   4.0,
		CoresUsed:     1.0,
		RamUsableMb:   8192,
		RamUsedMb:     2048,
		ActiveServers: 1,
		CpusPerServer: 1.0,
	}, nil
}

func (f *fakeNodeServer) Hibernate(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) Restart(_ context.Context, req *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) Provision(_ context.Context, req *clusterv1.StartRequest) (*clusterv1.ServerAddr, error) {
	f.provisionFresh = append(f.provisionFresh, req.GetFresh())
	return &clusterv1.ServerAddr{Addr: "10.0.0.1:25565"}, nil
}

func (f *fakeNodeServer) Deprovision(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) DeprovisionKeepBackup(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	f.deprovisionKeepBackupID = req.Id
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) ListFiles(_ context.Context, req *clusterv1.FilesListRequest) (*clusterv1.FilesListResponse, error) {
	f.listedServerID = req.ServerId
	f.listedPath = req.Path
	return &clusterv1.FilesListResponse{
		Entries: []*clusterv1.FileEntry{
			// mod_time left at 0 (proto default): an agent that predates the
			// field, or a dir the node chose not to stat. Must map to a zero
			// time.Time, never 1970 (timeFromUnix's whole reason to exist).
			{Name: "world", IsDir: true, Size: 0},
			// mod_time set: the ordinary case, must round-trip to the exact instant.
			{Name: "server.properties", IsDir: false, Size: 1024, ModTime: 1_700_000_000},
		},
	}, nil
}

func (f *fakeNodeServer) ReadFile(_ context.Context, req *clusterv1.FileRefRequest) (*clusterv1.ReadFileResponse, error) {
	f.readServerID = req.ServerId
	f.readPath = req.Path
	return &clusterv1.ReadFileResponse{Content: []byte("hello"), Truncated: false}, nil
}

func (f *fakeNodeServer) WriteFile(_ context.Context, req *clusterv1.WriteFileRequest) (*clusterv1.Empty, error) {
	f.wroteServerID = req.ServerId
	f.wrotePath = req.Path
	f.wroteContent = req.Content
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) CreateFile(_ context.Context, req *clusterv1.CreateFileRequest) (*clusterv1.Empty, error) {
	f.createdServerID = req.ServerId
	f.createdPath = req.Path
	f.createdContent = req.Content
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) DeleteFile(_ context.Context, req *clusterv1.FileRefRequest) (*clusterv1.Empty, error) {
	f.deletedServerID = req.ServerId
	f.deletedPath = req.Path
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) RunCommand(_ context.Context, req *clusterv1.RunCommandReq) (*clusterv1.RunCommandResp, error) {
	f.ranServerID = req.ServerId
	f.ranCmd = req.Command
	f.ranPreferConsole = req.PreferConsole
	out := f.ranOutput
	if out == "" {
		out = "ok"
	}
	return &clusterv1.RunCommandResp{Output: out, Delivery: f.ranDelivery}, nil
}

func (f *fakeNodeServer) ResetWorld(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	f.resetServerID = req.Id
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) BeginInstall(_ context.Context, req *clusterv1.StartRequest) (*clusterv1.BeginInstallResp, error) {
	if req.Spec != nil {
		f.installSpecID = req.Spec.Id
	}
	return &clusterv1.BeginInstallResp{Started: true}, nil
}

func (f *fakeNodeServer) CreateBackup(ctx context.Context, req *clusterv1.CreateBackupRequest) (*clusterv1.BackupMeta, error) {
	f.backupServerID, f.backupKind = req.Id, req.Kind
	if dl, ok := ctx.Deadline(); ok {
		f.backupDeadlineIn = time.Until(dl)
	}
	return &clusterv1.BackupMeta{Id: "bk-remote", ServerId: req.Id, CreatedAtUnix: 9999, SizeBytes: 4096}, nil
}

func (f *fakeNodeServer) CreateTransferSnapshot(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.BackupMeta, error) {
	f.transferSnapshotServerID = req.Id
	if dl, ok := ctx.Deadline(); ok {
		f.transferSnapshotDeadlineIn = time.Until(dl)
	}
	return &clusterv1.BackupMeta{Id: "snap-remote", ServerId: req.Id, CreatedAtUnix: 9999, SizeBytes: 2048}, nil
}

func (f *fakeNodeServer) ListBackups(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.BackupList, error) {
	f.listedBackupID = req.Id
	return &clusterv1.BackupList{
		Backups: []*clusterv1.BackupMeta{
			{Id: "bk-remote", ServerId: req.Id, CreatedAtUnix: 9999, SizeBytes: 4096, Kind: "preop"},
		},
	}, nil
}

func (f *fakeNodeServer) RestoreBackup(ctx context.Context, req *clusterv1.BackupRefRequest) (*clusterv1.Empty, error) {
	f.restoredBackupID = req.BackupId
	if dl, ok := ctx.Deadline(); ok {
		f.restoreDeadlineIn = time.Until(dl)
	}
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) DeleteBackup(_ context.Context, req *clusterv1.BackupRefRequest) (*clusterv1.Empty, error) {
	f.deletedBackupID = req.BackupId
	return &clusterv1.Empty{}, nil
}

func (f *fakeNodeServer) DownloadBackup(req *clusterv1.BackupRefRequest, stream grpc.ServerStreamingServer[clusterv1.FileChunk]) error {
	f.downloadedBackupID = req.BackupId
	for _, chunk := range f.downloadChunks {
		if err := stream.Send(&clusterv1.FileChunk{Data: chunk}); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeNodeServer) ImportWorld(stream grpc.ClientStreamingServer[clusterv1.WorldChunk, clusterv1.Empty]) error {
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch v := msg.Msg.(type) {
		case *clusterv1.WorldChunk_Header:
			f.importedServerID = v.Header.ServerId
			if f.rejectAfterHeader != nil {
				return f.rejectAfterHeader
			}
		case *clusterv1.WorldChunk_Data:
			f.importedData = append(f.importedData, v.Data...)
		}
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

func (f *fakeNodeServer) ImportBackup(stream grpc.ClientStreamingServer[clusterv1.BackupChunk, clusterv1.Empty]) error {
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch v := msg.Msg.(type) {
		case *clusterv1.BackupChunk_Header:
			f.importedBackupServerID = v.Header.ServerId
			f.importedBackupID = v.Header.BackupId
		case *clusterv1.BackupChunk_Data:
			f.importedBackupData = append(f.importedBackupData, v.Data...)
		}
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

func (f *fakeNodeServer) UploadMod(stream grpc.ClientStreamingServer[clusterv1.UploadChunk, clusterv1.Empty]) error {
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch v := msg.Msg.(type) {
		case *clusterv1.UploadChunk_Header:
			f.uploadServerID = v.Header.ServerId
			f.uploadPath = v.Header.Path
			f.uploadExpectedSize = v.Header.GetExpectedSize()
			f.uploadCapBytes = v.Header.GetCapBytes()
			if f.rejectAfterHeader != nil {
				return f.rejectAfterHeader
			}
		case *clusterv1.UploadChunk_Data:
			f.uploadData = append(f.uploadData, v.Data...)
		}
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

func newBufconnServer(t *testing.T) (*fakeNodeServer, clusterv1.NodeServiceClient) {
	t.Helper()
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	fake := &fakeNodeServer{}
	clusterv1.RegisterNodeServiceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop() })

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("bufconn dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return fake, clusterv1.NewNodeServiceClient(conn)
}

func TestRemoteNodeStartAsyncSpec(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)

	srv := store.Server{ID: "s1", RamMB: 2048, Type: "PAPER", Version: "1.21"}
	if err := rn.StartAsyncSpec(context.Background(), srv); err != nil {
		t.Fatalf("StartAsyncSpec: %v", err)
	}
	if fake.startedSpecID != "s1" {
		t.Fatalf("server saw spec.id = %q, want s1", fake.startedSpecID)
	}
}

func TestRemoteNodeCapacitySnapshot(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.capacity = &clusterv1.CapacitySnapshot{
		CoresUsable:      8.0,
		CoresUsed:        2.0,
		RamUsableMb:      16384,
		RamUsedMb:        4096,
		ActiveServers:    2,
		CpusPerServer:    1.5,
		PaidCoresUsed:    1.5,
		FreeCoresUsed:    0.5,
		FreePoolCores:    0.5,
		BusyCores:        3.25,
		MaxThrottlePct:   7.5,
		ContentionAtUnix: 1700000000,
	}
	rn := NewRemoteNode(cli)
	snap := mustCapacity(t, rn)
	if snap.CoresUsable != 8.0 {
		t.Errorf("CoresUsable = %v, want 8.0", snap.CoresUsable)
	}
	if snap.RAMUsableMB != 16384 {
		t.Errorf("RAMUsableMB = %v, want 16384", snap.RAMUsableMB)
	}
	if snap.ActiveServers != 2 {
		t.Errorf("ActiveServers = %v, want 2", snap.ActiveServers)
	}
	// W2 capwatch reads the paid/free split — it must survive the wire (bug
	// 2026-07-24: missing proto fields made agent nodes read as zero-used, so
	// the capacity monitor was blind to EU/na-2 pressure).
	if snap.PaidCoresUsed != 1.5 || snap.FreeCoresUsed != 0.5 || snap.FreePoolCores != 0.5 {
		t.Errorf("paid/free split lost on wire: paid=%v free=%v pool=%v",
			snap.PaidCoresUsed, snap.FreeCoresUsed, snap.FreePoolCores)
	}
	// The contention reading (spec 2026-09-09 §3.1.3): measurements, which the
	// detector compares against the reservations above.
	if snap.BusyCores != 3.25 || snap.MaxThrottlePct != 7.5 || !snap.ContentionAt.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("contention lost on wire: busy=%v throttle=%v at=%v",
			snap.BusyCores, snap.MaxThrottlePct, snap.ContentionAt)
	}
}

// TestRemoteNodeCapacitySnapshotContentionEdges: an agent that predates the
// fields (or has nothing fresh to report) sends contention_at_unix = 0, and
// the control side must turn that into a ZERO time.Time — "no reading" — not
// 1970, which every downstream staleness check would treat as a real but
// ancient scrape. And a -1 max_throttle_pct ("CPU measured, no throttle
// figure") must arrive as -1, unclamped.
func TestRemoteNodeCapacitySnapshotContentionEdges(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.capacity = &clusterv1.CapacitySnapshot{CoresUsable: 8.0}
	if snap := mustCapacity(t, NewRemoteNode(cli)); !snap.ContentionAt.IsZero() {
		t.Errorf("contention_at_unix 0 must map to a zero time, got %v", snap.ContentionAt)
	}

	fake.capacity = &clusterv1.CapacitySnapshot{
		BusyCores:        2,
		MaxThrottlePct:   -1,
		ContentionAtUnix: 1700000000,
	}
	if snap := mustCapacity(t, NewRemoteNode(cli)); snap.MaxThrottlePct != -1 {
		t.Errorf("MaxThrottlePct -1 must not be clamped, got %v", snap.MaxThrottlePct)
	}
}

// TestRemoteNodeCapacitySnapshotCarriesCurseForgeCapability pins the
// direction that matters: a node that says it can provision CurseForge must
// arrive as true, and a node predating the field (proto3 zero) must arrive
// as false — the value ADR-0079's gate reads as "not confirmed" and refuses
// on.
func TestRemoteNodeCapacitySnapshotCarriesCurseForgeCapability(t *testing.T) {
	fake, cli := newBufconnServer(t)

	fake.capacity = &clusterv1.CapacitySnapshot{CurseforgeEnabled: true}
	if got := mustCapacity(t, NewRemoteNode(cli)).CurseForgeEnabled; !got {
		t.Fatal("true must survive the wire")
	}

	fake.capacity = &clusterv1.CapacitySnapshot{}
	if got := mustCapacity(t, NewRemoteNode(cli)).CurseForgeEnabled; got {
		t.Fatal("an older agent's zero must read as false, never as permission")
	}
}

func TestRemoteNodeEnsureRunningUnsupported(t *testing.T) {
	_, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	_, err := rn.EnsureRunning(context.Background(), "s1")
	if err != ErrRemoteEnsureUnsupported {
		t.Fatalf("err = %v, want ErrRemoteEnsureUnsupported", err)
	}
}

func TestRemoteNodeHibernateID(t *testing.T) {
	_, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.HibernateID(context.Background(), "s1"); err != nil {
		t.Fatalf("HibernateID: %v", err)
	}
}

// TestRemoteNodeDeprovisionKeepBackupID proves DeprovisionKeepBackupID calls
// the DeprovisionKeepBackup RPC (not plain Deprovision) over the real gRPC
// transport — this is the wire path an EU free-tier server's reap actually
// takes (Task B5 review fix; the control node's reaper routes to remote
// nodes through the same Router as local ones).
func TestRemoteNodeDeprovisionKeepBackupID(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.DeprovisionKeepBackupID(context.Background(), "s1"); err != nil {
		t.Fatalf("DeprovisionKeepBackupID: %v", err)
	}
	if fake.deprovisionKeepBackupID != "s1" {
		t.Fatalf("server saw DeprovisionKeepBackup id = %q, want s1", fake.deprovisionKeepBackupID)
	}
}

func TestRemoteNodeProvisionSpec(t *testing.T) {
	_, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	srv := store.Server{ID: "s1", RamMB: 2048}
	addr, err := rn.ProvisionSpec(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("ProvisionSpec: %v", err)
	}
	if addr != "10.0.0.1:25565" {
		t.Fatalf("addr = %q, want 10.0.0.1:25565", addr)
	}
}

// The fresh flag is what makes an agent move a leftover data dir aside
// instead of booting the new server on it: ProvisionFreshSpec must put it on
// the wire, and ProvisionSpec — re-provision, a move's target — must not.
func TestRemoteNodeProvisionFreshSpecSendsTheFreshFlag(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	addr, err := rn.ProvisionFreshSpec(context.Background(), store.Server{ID: "s1", RamMB: 2048}, nil)
	if err != nil {
		t.Fatalf("ProvisionFreshSpec: %v", err)
	}
	if addr != "10.0.0.1:25565" {
		t.Fatalf("addr = %q, want 10.0.0.1:25565", addr)
	}
	if _, err := rn.ProvisionSpec(context.Background(), store.Server{ID: "s2", RamMB: 2048}, nil); err != nil {
		t.Fatalf("ProvisionSpec: %v", err)
	}
	if len(fake.provisionFresh) != 2 || !fake.provisionFresh[0] || fake.provisionFresh[1] {
		t.Fatalf("StartRequest.fresh per call = %v, want [true false]", fake.provisionFresh)
	}
}

// --- New tests: Task 3 ---

func TestRemoteNodeListFiles(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	entries, err := rn.ListFiles(context.Background(), "s1", "")
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if fake.listedServerID != "s1" {
		t.Fatalf("server saw serverID = %q, want s1", fake.listedServerID)
	}
	if len(entries) != 2 {
		t.Fatalf("entries count = %d, want 2", len(entries))
	}
	if entries[0].Name != "world" || !entries[0].IsDir {
		t.Fatalf("entries[0] = %+v, want {world true 0}", entries[0])
	}
	// mod_time=0 over the wire must become the ZERO time.Time, not
	// time.Unix(0,0) (1970) — that is exactly what timeFromUnix exists to
	// prevent (remote.go).
	if !entries[0].ModTime.IsZero() {
		t.Fatalf("entries[0].ModTime = %v, want zero (mod_time=0 must not become 1970)", entries[0].ModTime)
	}
	if entries[1].Name != "server.properties" || entries[1].IsDir || entries[1].Size != 1024 {
		t.Fatalf("entries[1] = %+v, want {server.properties false 1024}", entries[1])
	}
	wantModTime := time.Unix(1_700_000_000, 0).UTC()
	if !entries[1].ModTime.Equal(wantModTime) {
		t.Fatalf("entries[1].ModTime = %v, want %v", entries[1].ModTime, wantModTime)
	}
}

func TestRemoteNodeReadFile(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	content, truncated, err := rn.ReadFile(context.Background(), "s1", "server.properties")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if fake.readServerID != "s1" || fake.readPath != "server.properties" {
		t.Fatalf("server saw (%q, %q), want (s1, server.properties)", fake.readServerID, fake.readPath)
	}
	if truncated {
		t.Fatal("truncated should be false")
	}
	if string(content) != "hello" {
		t.Fatalf("content = %q, want hello", string(content))
	}
}

func TestRemoteNodeWriteFile(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.WriteFile(context.Background(), "s1", "test.txt", []byte("data")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if fake.wroteServerID != "s1" || fake.wrotePath != "test.txt" {
		t.Fatalf("server saw (%q, %q), want (s1, test.txt)", fake.wroteServerID, fake.wrotePath)
	}
	if string(fake.wroteContent) != "data" {
		t.Fatalf("content = %q, want data", string(fake.wroteContent))
	}
}

func TestRemoteNodeCreateFile(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.CreateFile(context.Background(), "s1", "new.txt", []byte("data")); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if fake.createdServerID != "s1" || fake.createdPath != "new.txt" {
		t.Fatalf("server saw (%q, %q), want (s1, new.txt)", fake.createdServerID, fake.createdPath)
	}
	if string(fake.createdContent) != "data" {
		t.Fatalf("content = %q, want data", string(fake.createdContent))
	}
}

// TestRemoteNodeCreateFilePassesThroughDestinationExists checks that a
// collision refused by the node (files.ErrDestinationExists, mapped to
// AlreadyExists by clustersvc's fileOpStatus) crosses the RPC boundary as
// AlreadyExists rather than being swallowed into a generic error — the api
// layer's fileErr depends on the CODE surviving this hop unchanged.
func TestRemoteNodeCreateFilePassesThroughDestinationExists(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.createErr = status.Error(codes.AlreadyExists, "create file s1: destination exists and can't be replaced this way")
	rn := NewRemoteNode(cli)

	err := rn.CreateFile(context.Background(), "s1", "taken.txt", []byte("data"))
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("CreateFile code = %v, want AlreadyExists", status.Code(err))
	}
}

// TestRemoteNodeCreateFileUnimplementedPassesThrough is the remote-node half
// of the mixed-fleet guarantee this whole slice exists for: an agent older
// than CreateFile answers Unimplemented over the wire, and that code must
// reach the caller unchanged — never translated into a fallback WriteFile
// call, which would silently overwrite exactly the collision CreateFile
// exists to refuse.
func TestRemoteNodeCreateFileUnimplementedPassesThrough(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.createErr = status.Error(codes.Unimplemented, "method CreateFile not implemented")
	rn := NewRemoteNode(cli)

	err := rn.CreateFile(context.Background(), "s1", "new.txt", []byte("data"))
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("CreateFile code = %v, want Unimplemented", status.Code(err))
	}
}

func TestRemoteNodeDeleteFile(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.DeleteFile(context.Background(), "s1", "old.txt"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if fake.deletedServerID != "s1" || fake.deletedPath != "old.txt" {
		t.Fatalf("server saw (%q, %q), want (s1, old.txt)", fake.deletedServerID, fake.deletedPath)
	}
}

func TestRemoteNodeRunCommand(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.ranOutput = "pong"
	rn := NewRemoteNode(cli)
	out, err := rn.RunCommand(context.Background(), "s1", "ping")
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if fake.ranServerID != "s1" {
		t.Fatalf("server saw serverID = %q, want s1", fake.ranServerID)
	}
	if fake.ranCmd != "ping" {
		t.Fatalf("server saw cmd = %q, want ping", fake.ranCmd)
	}
	if out != "pong" {
		t.Fatalf("output = %q, want pong", out)
	}
}

// TestRemoteNodeRunConsoleCommandSendsPreferConsoleAndReturnsDelivery verifies
// the remote leg sets PreferConsole on the wire and passes the agent's
// reported delivery straight through.
func TestRemoteNodeRunConsoleCommandSendsPreferConsoleAndReturnsDelivery(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.ranDelivery = DeliveryConsole
	rn := NewRemoteNode(cli)
	out, delivery, err := rn.RunConsoleCommand(context.Background(), "s1", "lp info")
	if err != nil {
		t.Fatalf("RunConsoleCommand: %v", err)
	}
	if !fake.ranPreferConsole {
		t.Fatal("server did not see PreferConsole = true")
	}
	if fake.ranServerID != "s1" || fake.ranCmd != "lp info" {
		t.Fatalf("server saw (%q, %q), want (s1, lp info)", fake.ranServerID, fake.ranCmd)
	}
	if delivery != DeliveryConsole {
		t.Fatalf("delivery = %q, want %q", delivery, DeliveryConsole)
	}
	// The remote leg passes resp.Output through unchanged, whatever it is —
	// it does not itself decide what an agent's console path returns (that is
	// the agent's own contract, Task 7). fakeNodeServer.RunCommand defaults
	// an unset ranOutput to "ok", so assert the pass-through against that.
	if out != "ok" {
		t.Fatalf("out = %q, want ok (fakeNodeServer's default)", out)
	}
}

// TestRemoteNodeRunConsoleCommandEmptyDeliveryMeansRCON covers an agent older
// than the Delivery field: it leaves Delivery empty, and that MUST be read as
// DeliveryRCON — that agent answered over RCON, never "console" or "unknown".
func TestRemoteNodeRunConsoleCommandEmptyDeliveryMeansRCON(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.ranOutput = "There are 0 of a max of 20 players online:"
	// fake.ranDelivery left zero-value ("") — simulates an old agent.
	rn := NewRemoteNode(cli)
	out, delivery, err := rn.RunConsoleCommand(context.Background(), "s1", "list")
	if err != nil {
		t.Fatalf("RunConsoleCommand: %v", err)
	}
	if delivery != DeliveryRCON {
		t.Fatalf("delivery = %q, want %q", delivery, DeliveryRCON)
	}
	if out != fake.ranOutput {
		t.Fatalf("out = %q, want %q", out, fake.ranOutput)
	}
}

func TestRemoteNodeResetWorld(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	// Only the id goes over the wire on purpose: the agent looks the spec up in
	// its own store, so level-name was never lost on this path.
	if err := rn.ResetWorld(context.Background(), store.Server{ID: "s1", Properties: map[string]string{"level-name": "smp"}}); err != nil {
		t.Fatalf("ResetWorld: %v", err)
	}
	if fake.resetServerID != "s1" {
		t.Fatalf("server saw id = %q, want s1", fake.resetServerID)
	}
}

func TestRemoteNodeBeginInstall(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	started, err := rn.BeginInstall(context.Background(), store.Server{ID: "s1", ModpackRef: "create-fabric"})
	if err != nil {
		t.Fatalf("BeginInstall: %v", err)
	}
	if !started {
		t.Fatal("BeginInstall should return true")
	}
	if fake.installSpecID != "s1" {
		t.Fatalf("server saw spec.id = %q, want s1", fake.installSpecID)
	}
}

func TestRemoteNodeCreateBackup(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	meta, err := rn.CreateBackup(context.Background(), "s1", "preop")
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if fake.backupServerID != "s1" {
		t.Fatalf("server saw id = %q, want s1", fake.backupServerID)
	}
	// The kind reaches the node: it labels an operation's safety snapshot
	// for the offsite mirror (ADR-0102 §6).
	if fake.backupKind != "preop" {
		t.Fatalf("server saw kind = %q, want preop", fake.backupKind)
	}
	if meta.ID != "bk-remote" {
		t.Fatalf("meta.ID = %q, want bk-remote", meta.ID)
	}
	if meta.SizeBytes != 4096 {
		t.Fatalf("meta.SizeBytes = %d, want 4096", meta.SizeBytes)
	}
}

// TestRemoteNodeCreateBackupUsesLongerTimeout proves CreateBackup does NOT
// share rpcCtx's 30s budget with every other short remoteNode call (C2,
// cluster-aware backups review 2026-07-26): a remote CreateBackup runs a
// synchronous quiesce + targz of the whole /data dir on the agent, which can
// take minutes for a multi-GB world. The deadline is asserted against a
// generous lower bound (5 minutes), not the exact ceiling, so this test does
// not have to change if backupCreateTimeout's value is retuned later.
func TestRemoteNodeCreateBackupUsesLongerTimeout(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if _, err := rn.CreateBackup(context.Background(), "s1", ""); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if fake.backupDeadlineIn < 5*time.Minute {
		t.Fatalf("CreateBackup RPC deadline = %v from now, want >= 5m (must not share the 30s rpcCtx budget)", fake.backupDeadlineIn)
	}
}

// TestRemoteNodeRestoreBackupUsesLongerTimeout is CreateBackup's missing
// restore-side twin (whole-branch review C1, 2026-08-05). RestoreBackup shared
// rpcCtx's 30s budget with every short control call, and that was HARMLESS only
// for as long as the agent ignored the deadline: untargz never observed its
// context, so the control plane gave up at 30s while the agent finished the
// extraction and swapped the world in — the customer saw "Restore failed" and
// got their world back anyway.
//
// This branch makes untargzLimited check ctx.Err() per entry, and gRPC
// propagates the client deadline into the agent handler. From that point on a
// 30s budget genuinely ABORTS the extraction at 30s and removes staging: every
// server on an agent node — most of the fleet — loses large-world restore, a
// data-recovery path. Same generous lower bound (5 minutes) as the create-side
// test, so retuning backupRestoreTimeout does not require touching this.
func TestRemoteNodeRestoreBackupUsesLongerTimeout(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.RestoreBackup(context.Background(), "s1", "bk1"); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if fake.restoredBackupID != "bk1" {
		t.Fatalf("server saw backup id = %q, want bk1", fake.restoredBackupID)
	}
	if fake.restoreDeadlineIn < 5*time.Minute {
		t.Fatalf("RestoreBackup RPC deadline = %v from now, want >= 5m (must not share the 30s rpcCtx budget: a large-world extraction now really is aborted at the deadline)", fake.restoreDeadlineIn)
	}
}

// TestRemoteNodeCreateTransferSnapshot proves remoteNode routes to the
// CreateTransferSnapshot RPC — a distinct method from CreateBackup, added in
// task-6 review IMPORTANT finding 4 specifically because routing a
// server-move's transient snapshot through CreateBackup's persist+prune path
// can delete a customer's real backup on a server already at its retention
// limit.
func TestRemoteNodeCreateTransferSnapshot(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	meta, err := rn.CreateTransferSnapshot(context.Background(), "s1")
	if err != nil {
		t.Fatalf("CreateTransferSnapshot: %v", err)
	}
	if fake.transferSnapshotServerID != "s1" {
		t.Fatalf("server saw id = %q, want s1", fake.transferSnapshotServerID)
	}
	if meta.ID != "snap-remote" {
		t.Fatalf("meta.ID = %q, want snap-remote", meta.ID)
	}
}

// TestRemoteNodeCreateTransferSnapshotUsesLongerTimeout mirrors
// TestRemoteNodeCreateBackupUsesLongerTimeout: a transfer snapshot tars the
// same /data dir a real backup would, so it needs the same generous timeout,
// not the 30s rpcCtx budget.
func TestRemoteNodeCreateTransferSnapshotUsesLongerTimeout(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if _, err := rn.CreateTransferSnapshot(context.Background(), "s1"); err != nil {
		t.Fatalf("CreateTransferSnapshot: %v", err)
	}
	if fake.transferSnapshotDeadlineIn < 5*time.Minute {
		t.Fatalf("CreateTransferSnapshot RPC deadline = %v from now, want >= 5m", fake.transferSnapshotDeadlineIn)
	}
}

func TestRemoteNodeListBackups(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	metas, err := rn.ListBackups(context.Background(), "s1")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if fake.listedBackupID != "s1" {
		t.Fatalf("server saw id = %q, want s1", fake.listedBackupID)
	}
	if len(metas) != 1 || metas[0].ID != "bk-remote" {
		t.Fatalf("metas = %+v, want [bk-remote]", metas)
	}
	if metas[0].Kind != "preop" {
		t.Fatalf("kind = %q, want preop — the adoption sweep reads a lost snapshot by it", metas[0].Kind)
	}
}

func TestRemoteNodeRestoreBackup(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.RestoreBackup(context.Background(), "s1", "bk-remote"); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if fake.restoredBackupID != "bk-remote" {
		t.Fatalf("server saw backupID = %q, want bk-remote", fake.restoredBackupID)
	}
}

func TestRemoteNodeDeleteBackup(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.DeleteBackup(context.Background(), "s1", "bk-remote"); err != nil {
		t.Fatalf("DeleteBackup: %v", err)
	}
	if fake.deletedBackupID != "bk-remote" {
		t.Fatalf("server saw backupID = %q, want bk-remote", fake.deletedBackupID)
	}
}

// TestRemoteNodeDeleteTransferSnapshotDelegatesToDeleteBackup is task-7
// review IMPORTANT finding 1: unlike the LOCAL leg (where DeleteBackup is
// unsafe for a store-less transfer snapshot and needs a separate DeleteFile
// path), the remote/agent leg's EXISTING DeleteBackup RPC already works
// correctly for one — agentBackupStore.GetBackup has a filesystem-scan
// fallback that resolves an untracked id successfully — so
// DeleteTransferSnapshot deliberately aliases it rather than adding a new RPC.
func TestRemoteNodeDeleteTransferSnapshotDelegatesToDeleteBackup(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	if err := rn.DeleteTransferSnapshot(context.Background(), "s1", "bk-remote"); err != nil {
		t.Fatalf("DeleteTransferSnapshot: %v", err)
	}
	if fake.deletedBackupID != "bk-remote" {
		t.Fatalf("server saw backupID = %q, want bk-remote — DeleteTransferSnapshot must go through the same DeleteBackup RPC", fake.deletedBackupID)
	}
}

// TestRemoteNodeDownloadTransferSnapshotDelegatesToDownloadBackup is the
// read-side twin of the DeleteTransferSnapshot test above, and records the
// judgement made when fixing the 2026-07-30 production failure: the remote
// leg needs NO new proto RPC. A remoteNode is always an agent node, and the
// agent resolves DownloadBackup through agentBackupStore.GetBackup, whose
// filesystem-scan fallback finds an archive that has no in-memory row — the
// exact property that also makes DeleteTransferSnapshot safe to alias. Only
// the LOCAL leg (central Postgres, no fallback) needs the store-free
// OpenFile path.
func TestRemoteNodeDownloadTransferSnapshotDelegatesToDownloadBackup(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.downloadChunks = [][]byte{[]byte("snap1"), []byte("snap2")}
	rn := NewRemoteNode(cli)
	var buf bytes.Buffer
	if err := rn.DownloadTransferSnapshot(context.Background(), "s1", "bk-remote", &buf); err != nil {
		t.Fatalf("DownloadTransferSnapshot: %v", err)
	}
	if fake.downloadedBackupID != "bk-remote" {
		t.Fatalf("server saw backupID = %q, want bk-remote — DownloadTransferSnapshot must go through the same DownloadBackup RPC (no new proto method)", fake.downloadedBackupID)
	}
	if buf.String() != "snap1snap2" {
		t.Fatalf("streamed = %q, want snap1snap2", buf.String())
	}
}

// --- Task 4: streaming methods on remoteNode ---

func TestRemoteNodeDownloadBackupStreamsChunks(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.downloadChunks = [][]byte{[]byte("chunk1"), []byte("chunk2")}
	rn := NewRemoteNode(cli)
	var buf bytes.Buffer
	if err := rn.DownloadBackup(context.Background(), "s1", "bk-remote", &buf); err != nil {
		t.Fatalf("DownloadBackup: %v", err)
	}
	got := buf.String()
	want := "chunk1chunk2"
	if got != want {
		t.Fatalf("downloaded = %q, want %q", got, want)
	}
}

func TestRemoteNodeImportWorldSendsHeaderThenData(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	payload := "world-data-payload"
	if err := rn.ImportWorld(context.Background(), "s1", bytes.NewReader([]byte(payload))); err != nil {
		t.Fatalf("ImportWorld: %v", err)
	}
	if fake.importedServerID != "s1" {
		t.Fatalf("server saw serverID = %q, want s1", fake.importedServerID)
	}
	if string(fake.importedData) != payload {
		t.Fatalf("server saw data = %q, want %q", string(fake.importedData), payload)
	}
}

func TestRemoteNodeImportBackupSendsHeaderThenData(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	payload := "backup-archive-payload"
	if err := rn.ImportBackup(context.Background(), "s1", "bk1", bytes.NewReader([]byte(payload))); err != nil {
		t.Fatalf("ImportBackup: %v", err)
	}
	if fake.importedBackupServerID != "s1" {
		t.Fatalf("server saw serverID = %q, want s1", fake.importedBackupServerID)
	}
	if fake.importedBackupID != "bk1" {
		t.Fatalf("server saw backupID = %q, want bk1", fake.importedBackupID)
	}
	if string(fake.importedBackupData) != payload {
		t.Fatalf("server saw data = %q, want %q", string(fake.importedBackupData), payload)
	}
}

func TestRemoteNodeUploadModSendsHeaderThenData(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	payload := "jar-bytes"
	if err := rn.UploadMod(context.Background(), "s1", "plugins/test.jar", bytes.NewReader([]byte(payload)), 1024*1024, int64(len(payload))); err != nil {
		t.Fatalf("UploadMod: %v", err)
	}
	if fake.uploadServerID != "s1" {
		t.Fatalf("server saw serverID = %q, want s1", fake.uploadServerID)
	}
	if fake.uploadPath != "plugins/test.jar" {
		t.Fatalf("server saw path = %q, want plugins/test.jar", fake.uploadPath)
	}
	if fake.uploadExpectedSize != int64(len(payload)) {
		t.Fatalf("server saw expectedSize = %d, want %d", fake.uploadExpectedSize, len(payload))
	}
	if string(fake.uploadData) != payload {
		t.Fatalf("server saw data = %q, want %q", string(fake.uploadData), payload)
	}
}

// TestRemoteNodeUploadModForwardsCapBytes pins the cap the control plane asked
// for onto the wire. Before this, remoteNode.UploadMod took capBytes and threw
// it away (`_`), so an agent node fell back to its own hardcoded 100 MiB while
// a control node honoured the caller's 512 MB — the same file uploaded through
// the same panel button succeeded or failed purely by which node the server
// happened to live on (prod 2026-09-06, beechsmp on eu-4).
func TestRemoteNodeUploadModForwardsCapBytes(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)
	const cap = 512 << 20
	payload := "jar-bytes"
	if err := rn.UploadMod(context.Background(), "s1", "plugins/test.jar", bytes.NewReader([]byte(payload)), cap, int64(len(payload))); err != nil {
		t.Fatalf("UploadMod: %v", err)
	}
	if fake.uploadCapBytes != cap {
		t.Fatalf("server saw capBytes = %d, want %d", fake.uploadCapBytes, int64(cap))
	}
}

// TestRemoteNodeUploadModSurfacesNodeStatusWhenSendBreaks is the regression for
// the prod symptom itself: eleven consecutive uploads logged
// "file upload beechsmp archive-…tar.gz: EOF" and the panel told the owner
// "internal error", because a client-streaming Send against a stream the
// server has already terminated reports io.EOF — the server's real status is
// only retrievable through CloseAndRecv. Returning that bare io.EOF made every
// mapping in the HTTP handler (ResourceExhausted, DataLoss, Unavailable) dead
// code for remote nodes.
func TestRemoteNodeUploadModSurfacesNodeStatusWhenSendBreaks(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.rejectAfterHeader = status.Error(codes.ResourceExhausted, "mod upload exceeds 100 MiB node-side cap")
	rn := NewRemoteNode(cli)
	// Far more than the stream's flow-control window, so the client cannot
	// finish sending before it notices the break — i.e. it fails inside Send,
	// the path that used to lose the status, not at CloseAndRecv.
	err := rn.UploadMod(context.Background(), "s1", "plugins/big.tar.gz", &sizedReader{size: 16 << 20}, 512<<20, 16<<20)
	if err == nil {
		t.Fatal("UploadMod: want the node's error, got nil")
	}
	if st, _ := status.FromError(err); st.Code() != codes.ResourceExhausted {
		t.Fatalf("UploadMod err = %v (code %v), want ResourceExhausted", err, st.Code())
	}
}

// TestRemoteNodeImportWorldSurfacesNodeStatusWhenSendBreaks — same masking, same
// fix, on the path a migrating customer actually uses: a 512 MiB-plus archive
// rejected by the agent must not reach the panel as "internal error" either.
func TestRemoteNodeImportWorldSurfacesNodeStatusWhenSendBreaks(t *testing.T) {
	fake, cli := newBufconnServer(t)
	fake.rejectAfterHeader = status.Error(codes.ResourceExhausted, "world archive exceeds 512 MiB node-side cap")
	rn := NewRemoteNode(cli)
	err := rn.ImportWorld(context.Background(), "s1", &sizedReader{size: 16 << 20})
	if err == nil {
		t.Fatal("ImportWorld: want the node's error, got nil")
	}
	if st, _ := status.FromError(err); st.Code() != codes.ResourceExhausted {
		t.Fatalf("ImportWorld err = %v (code %v), want ResourceExhausted", err, st.Code())
	}
}

// ── Task 2: remapStatusErr ────────────────────────────────────────────────────
// These tests verify that gRPC status errors received from the remote agent are
// remapped to the canonical lifecycle domain sentinels, so errors.Is checks in
// internal/api/service.go succeed for remote nodes.
//
// The exact codes+messages verified here match what nodeserver.go's mapStartErr
// emits using err.Error() as the message text:
//
//   codes.ResourceExhausted  + "node at capacity"      → ErrNodeAtCapacity
//   codes.ResourceExhausted  + "node is low on disk"   → ErrNodeLowOnDisk
//   codes.ResourceExhausted  + "free pool busy"        → ErrFreePoolBusy
//   codes.FailedPrecondition + "server over disk quota"→ ErrOverQuota
//   codes.FailedPrecondition + "insufficient balance"  → ErrInsufficientBalance
//   codes.FailedPrecondition + "email not verified"    → ErrEmailNotVerified
//   codes.FailedPrecondition + "free grant exhausted"  → ErrFreeGrantExhausted
//   codes.FailedPrecondition + "spend cap reached"     → ErrSpendCapReached
//   codes.Unavailable        + any message             → ErrAuthorizeWakeUnavailable
//   nil                                                → nil
//   non-status error                                   → unchanged
//   unmapped gRPC code                                 → unchanged

func TestRemapStatusErrNil(t *testing.T) {
	if got := remapStatusErr(nil); got != nil {
		t.Fatalf("remapStatusErr(nil) = %v, want nil", got)
	}
}

func TestRemapStatusErrNonStatus(t *testing.T) {
	plain := errors.New("plain error")
	if got := remapStatusErr(plain); got != plain {
		t.Fatalf("remapStatusErr(plain) = %v, want same error unchanged", got)
	}
}

func TestRemapStatusErrUnmappedCode(t *testing.T) {
	err := status.Error(codes.NotFound, "server not found")
	got := remapStatusErr(err)
	// Should pass through unchanged (still a status error with NotFound code).
	st, ok := status.FromError(got)
	if !ok {
		t.Fatalf("remapStatusErr(NotFound) should remain a status error, got %v", got)
	}
	if st.Code() != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", st.Code())
	}
}

func TestRemapStatusErrNodeAtCapacity(t *testing.T) {
	err := status.Error(codes.ResourceExhausted, lifecycle.ErrNodeAtCapacity.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrNodeAtCapacity) {
		t.Fatalf("errors.Is(got, ErrNodeAtCapacity) = false; got = %v", got)
	}
}

func TestRemapStatusErrNodeLowOnDisk(t *testing.T) {
	err := status.Error(codes.ResourceExhausted, lifecycle.ErrNodeLowOnDisk.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrNodeLowOnDisk) {
		t.Fatalf("errors.Is(got, ErrNodeLowOnDisk) = false; got = %v", got)
	}
}

func TestRemapStatusErrOverQuota(t *testing.T) {
	err := status.Error(codes.FailedPrecondition, lifecycle.ErrOverQuota.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrOverQuota) {
		t.Fatalf("errors.Is(got, ErrOverQuota) = false; got = %v", got)
	}
}

func TestRemapStatusErrInsufficientBalance(t *testing.T) {
	err := status.Error(codes.FailedPrecondition, lifecycle.ErrInsufficientBalance.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrInsufficientBalance) {
		t.Fatalf("errors.Is(got, ErrInsufficientBalance) = false; got = %v", got)
	}
}

func TestRemapStatusErrEmailNotVerified(t *testing.T) {
	err := status.Error(codes.FailedPrecondition, lifecycle.ErrEmailNotVerified.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrEmailNotVerified) {
		t.Fatalf("errors.Is(got, ErrEmailNotVerified) = false; got = %v", got)
	}
}

func TestRemapStatusErrAuthorizeWakeUnavailable(t *testing.T) {
	err := status.Error(codes.Unavailable, lifecycle.ErrAuthorizeWakeUnavailable.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrAuthorizeWakeUnavailable) {
		t.Fatalf("errors.Is(got, ErrAuthorizeWakeUnavailable) = false; got = %v", got)
	}
}

func TestRemapStatusErrFreePoolBusy(t *testing.T) {
	err := status.Error(codes.ResourceExhausted, lifecycle.ErrFreePoolBusy.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrFreePoolBusy) {
		t.Fatalf("errors.Is(got, ErrFreePoolBusy) = false; got = %v", got)
	}
}

func TestRemapStatusErrFreeGrantExhausted(t *testing.T) {
	err := status.Error(codes.FailedPrecondition, lifecycle.ErrFreeGrantExhausted.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrFreeGrantExhausted) {
		t.Fatalf("errors.Is(got, ErrFreeGrantExhausted) = false; got = %v", got)
	}
}

func TestRemapStatusErrSpendCapReached(t *testing.T) {
	err := status.Error(codes.FailedPrecondition, lifecycle.ErrSpendCapReached.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrSpendCapReached) {
		t.Fatalf("errors.Is(got, ErrSpendCapReached) = false; got = %v", got)
	}
}

// TestRemapStatusErrServerMoving is task 5 review finding 1: remapStatusErr
// did not know lifecycle.ErrServerMoving, so a status error whose message was
// nodeserver.go's mapStartErr encoding of it passed through UNCHANGED as a
// generic status error — internal/api/service.go's errors.Is(err,
// lifecycle.ErrServerMoving) cascade never matched, and the caller saw a
// meaningless Internal error instead of the honest "moving" reason.
func TestRemapStatusErrServerMoving(t *testing.T) {
	err := status.Error(codes.FailedPrecondition, lifecycle.ErrServerMoving.Error())
	got := remapStatusErr(err)
	if !errors.Is(got, lifecycle.ErrServerMoving) {
		t.Fatalf("errors.Is(got, ErrServerMoving) = false; got = %v", got)
	}
}

// Verify that StartAsyncSpec propagates the remapped error to the caller by
// using a fake server that returns a ResourceExhausted status.
func TestRemoteNodeStartAsyncSpecRemapsCapacityError(t *testing.T) {
	_, cli := newBufconnServer(t)
	// Replace the fake with one that returns a capacity error.
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	errSrv := &errNodeServer{retErr: status.Error(codes.ResourceExhausted, lifecycle.ErrNodeAtCapacity.Error())}
	clusterv1.RegisterNodeServiceServer(srv, errSrv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop() })

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("bufconn dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = cli // suppress unused

	rn := NewRemoteNode(clusterv1.NewNodeServiceClient(conn))
	gotErr := rn.StartAsyncSpec(context.Background(), store.Server{ID: "s1"})
	if !errors.Is(gotErr, lifecycle.ErrNodeAtCapacity) {
		t.Fatalf("StartAsyncSpec capacity remap: errors.Is(ErrNodeAtCapacity) = false; got = %v", gotErr)
	}
}

// errNodeServer is a NodeServiceServer that returns a fixed error for StartAsync/Restart/Provision/RenameServer.
type errNodeServer struct {
	clusterv1.UnimplementedNodeServiceServer
	retErr error
}

func (e *errNodeServer) StartAsync(_ context.Context, _ *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	return nil, e.retErr
}

func (e *errNodeServer) Restart(_ context.Context, _ *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	return nil, e.retErr
}

func (e *errNodeServer) Provision(_ context.Context, _ *clusterv1.StartRequest) (*clusterv1.ServerAddr, error) {
	return nil, e.retErr
}

// RenameServer backs the fix-round-1 (I2) remote-leg errors.Is tests in
// rename_test.go: a canned status error, mapped back onto a lifecycle
// sentinel by remoteNode.RenameServer.
func (e *errNodeServer) RenameServer(_ context.Context, _ *clusterv1.RenameServerRequest) (*clusterv1.Empty, error) {
	return nil, e.retErr
}
