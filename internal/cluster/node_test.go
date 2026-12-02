package cluster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"mchost/internal/backup"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

type fakeCtrl struct{ ensured string }

func (f *fakeCtrl) EnsureRunning(_ context.Context, id string) (string, error) {
	f.ensured = id
	return "127.0.0.1:30000", nil
}
func (f *fakeCtrl) StartAsync(_ context.Context, _ string) error     { return nil }
func (f *fakeCtrl) Hibernate(_ context.Context, _ string) error      { return nil }
func (f *fakeCtrl) HibernateAsync(_ context.Context, _ string) error { return nil }
func (f *fakeCtrl) RestartAsync(_ context.Context, _ string) error   { return nil }
func (f *fakeCtrl) CapacitySnapshot() lifecycle.CapacitySnapshot     { return lifecycle.CapacitySnapshot{} }

type fakeProv struct {
	provisioned       string
	addr              string
	fail              bool
	resetWorld        string
	resetWorldSpec    store.Server
	deprovisionKeepID string

	// installedJarSrv records the srv passed to InstalledJar (Task 5); the
	// build/jar returned are canned via installedBuild/installedJar below.
	installedJarSrv store.Server
	installedBuild  string
	installedJar    string

	// provisionedFresh records ProvisionFresh — CreateServer's path — apart
	// from provisioned, so a test can tell which of the two a caller took.
	provisionedFresh string

	// renamed records Rename calls (Task 13) as "old->new", in order.
	// renameErr, if set, is returned as-is (fix round 1, I2's "localNode
	// returns the provisioner's error as is" contract).
	renamed   []string
	renameErr error

	// cleared records the spec Clear got; clearErr is what it returns
	// (orphan-guard review, M-3).
	cleared  store.Server
	clearErr error
}

func (f *fakeProv) Clear(_ context.Context, srv store.Server) error {
	f.cleared = srv
	return f.clearErr
}

func (f *fakeProv) Provision(_ context.Context, srv store.Server, _ []int) (string, error) {
	if f.fail {
		return "", errors.New("provision failed")
	}
	f.provisioned = srv.ID
	if f.addr == "" {
		return "127.0.0.1:25600", nil
	}
	return f.addr, nil
}
func (f *fakeProv) ProvisionFresh(_ context.Context, srv store.Server, _ []int) (string, error) {
	if f.fail {
		return "", errors.New("provision failed")
	}
	f.provisionedFresh = srv.ID
	if f.addr == "" {
		return "127.0.0.1:25600", nil
	}
	return f.addr, nil
}
func (f *fakeProv) Deprovision(_ context.Context, srv store.Server) error {
	return nil
}
func (f *fakeProv) DeprovisionKeepBackup(_ context.Context, srv store.Server) error {
	f.deprovisionKeepID = srv.ID
	return nil
}
func (f *fakeProv) ResetWorld(_ context.Context, srv store.Server) error {
	f.resetWorld = srv.ID
	f.resetWorldSpec = srv
	return nil
}
func (f *fakeProv) InstalledJar(srv store.Server) (string, string) {
	f.installedJarSrv = srv
	return f.installedBuild, f.installedJar
}
func (f *fakeProv) Rename(_ context.Context, oldID, newID string) error {
	f.renamed = append(f.renamed, oldID+"->"+newID)
	return f.renameErr
}

// fakeFiles is a LocalFileStore test double.
type fakeFiles struct {
	listed     string
	listedPath string
	entries    []FileEntry
	// Write/Create tracking: SEPARATE fields for each, so a delegation test
	// can assert not just "no error" but WHICH method the node actually
	// called — Write silently overwrites, Create refuses a collision, and a
	// call routed to the wrong one previously passed every test in this file
	// (review finding, S2b-2c Task 2: localNode.CreateFile mutated to call
	// n.files.Write instead of n.files.Create still returned nil here).
	wroteServerID   string
	wrotePath       string
	wroteContent    []byte
	createdServerID string
	createdPath     string
	createdContent  []byte
	// WriteStream tracking
	streamServerID   string
	streamPath       string
	streamContent    []byte
	streamCap        int64
	streamExpectSize int64
	// Stat tracking (Task 3)
	statRes  StatResult
	statPath string
	statErr  error
}

func (f *fakeFiles) List(serverID, path string) ([]FileEntry, error) {
	f.listed = serverID
	f.listedPath = path
	return f.entries, nil
}
func (f *fakeFiles) Read(serverID, path string) ([]byte, bool, error) {
	return []byte("content"), false, nil
}
func (f *fakeFiles) Write(serverID, path string, content []byte) error {
	f.wroteServerID = serverID
	f.wrotePath = path
	f.wroteContent = content
	return nil
}
func (f *fakeFiles) Create(serverID, path string, content []byte) error {
	f.createdServerID = serverID
	f.createdPath = path
	f.createdContent = content
	return nil
}
func (f *fakeFiles) Delete(serverID, path string) error { return nil }
func (f *fakeFiles) WriteStream(serverID, path string, r io.Reader, capBytes, expectedSize int64) (int64, error) {
	f.streamServerID = serverID
	f.streamPath = path
	f.streamCap = capBytes
	f.streamExpectSize = expectedSize
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	f.streamContent = data
	return int64(len(data)), nil
}
func (f *fakeFiles) Open(serverID, path string) (io.ReadCloser, int64, error) {
	return io.NopCloser(bytes.NewReader(nil)), 0, nil
}
func (f *fakeFiles) Rename(serverID, from, to string) error                        { return nil }
func (f *fakeFiles) Mkdir(serverID, path string) error                             { return nil }
func (f *fakeFiles) Copy(serverID, from, to string, maxBytes int64) (int64, error) { return 0, nil }

func (f *fakeFiles) Stat(serverID, path string) (StatResult, error) {
	f.statPath = path
	return f.statRes, f.statErr
}

// fakeBackups is a LocalBackupManager test double.
type fakeBackups struct {
	created     string
	createdKind string
	listed      string
	restored    string
	deleted     string
	// deletedFileServerID/deletedFileBackupID record DeleteFile's args
	// (task-7 review IMPORTANT finding 1's DeleteFile primitive).
	deletedFileServerID, deletedFileBackupID string

	// streaming
	openServerID string
	openBackupID string
	openContent  []byte // content returned by Open
	openErr      error
	// openFileServerID/openFileBackupID record OpenFile's args — the
	// store-free read backing DownloadTransferSnapshot's local leg.
	openFileServerID, openFileBackupID string
	openFileContent                    []byte // content returned by OpenFile
	importedPath                       string // archivePath passed to ImportArchive
	importContent                      []byte // content of the spooled file (set by localNode test)
	// nodeImportedPath/nodeImportContent record ImportNodeArchive — the
	// TRUSTED node-to-node import a server move rides.
	nodeImportedPath  string
	nodeImportContent []byte

	// ImportBackupArchive
	importedBackupServerID string
	importedBackupID       string
	importedBackupPath     string // archivePath passed to ImportBackupArchive
	importedBackupContent  []byte // content of the spooled file

	// ExtractArchive records the args it was called with; extractRes/extractErr
	// are what it returns (Task 4).
	extractServerID   string
	extractArchiveRel string
	extractDestRel    string
	extractCapBytes   int64
	extractMaxEntries int
	extractRes        backup.Extracted
	extractErr        error

	// stagedContent, committed and discarded record a world import in two
	// phases (R-N4 B7b).
	stagedContent        []byte
	committed, discarded string
}

func (f *fakeBackups) CreateBackup(_ context.Context, serverID, kind string) (BackupMeta, error) {
	f.created, f.createdKind = serverID, kind
	return BackupMeta{ID: "bk1", ServerID: serverID, CreatedAtUnix: 1000, SizeBytes: 512}, nil
}
func (f *fakeBackups) ListBackups(_ context.Context, serverID string) ([]BackupMeta, error) {
	f.listed = serverID
	return []BackupMeta{{ID: "bk1", ServerID: serverID}}, nil
}
func (f *fakeBackups) RestoreBackup(_ context.Context, serverID, backupID string) error {
	f.restored = backupID
	return nil
}
func (f *fakeBackups) DeleteBackup(_ context.Context, serverID, backupID string) error {
	f.deleted = backupID
	return nil
}
func (f *fakeBackups) DeleteFile(_ context.Context, serverID, backupID string) error {
	f.deletedFileServerID, f.deletedFileBackupID = serverID, backupID
	return nil
}
func (f *fakeBackups) Open(_ context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	f.openServerID = serverID
	f.openBackupID = backupID
	if f.openErr != nil {
		return nil, 0, f.openErr
	}
	data := f.openContent
	if data == nil {
		data = []byte("backup-data")
	}
	return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
}
func (f *fakeBackups) OpenFile(_ context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	f.openFileServerID, f.openFileBackupID = serverID, backupID
	data := f.openFileContent
	if data == nil {
		data = []byte("transfer-snapshot-data")
	}
	return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
}
func (f *fakeBackups) ImportArchive(ctx context.Context, serverID, archivePath string) error {
	f.importedPath = archivePath
	// Read the spooled content so tests can verify it.
	if data, err := os.ReadFile(archivePath); err == nil {
		f.importContent = data
	}
	return nil
}
func (f *fakeBackups) ImportNodeArchive(ctx context.Context, serverID, archivePath string) error {
	f.nodeImportedPath = archivePath
	if data, err := os.ReadFile(archivePath); err == nil {
		f.nodeImportContent = data
	}
	return nil
}
func (f *fakeBackups) StageArchive(_ context.Context, _, archivePath string) error {
	if data, err := os.ReadFile(archivePath); err == nil {
		f.stagedContent = data
	}
	return nil
}
func (f *fakeBackups) CommitStaged(_ context.Context, serverID string) error {
	f.committed = serverID
	return nil
}
func (f *fakeBackups) DiscardStaged(_ context.Context, serverID string) error {
	f.discarded = serverID
	return nil
}
func (f *fakeBackups) ImportBackupArchive(ctx context.Context, serverID, backupID, archivePath string) error {
	f.importedBackupServerID = serverID
	f.importedBackupID = backupID
	f.importedBackupPath = archivePath
	// Read the spooled content so tests can verify it.
	if data, err := os.ReadFile(archivePath); err == nil {
		f.importedBackupContent = data
	}
	return nil
}
func (f *fakeBackups) ExtractArchive(_ context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	f.extractServerID = serverID
	f.extractArchiveRel = archiveRel
	f.extractDestRel = destRel
	f.extractCapBytes = capBytes
	f.extractMaxEntries = maxEntries
	return f.extractRes, f.extractErr
}

// fakeConsole is a LocalConsole test double.
type fakeConsole struct {
	ranID  string
	ranCmd string
	out    string

	// sentID/sentCmd record SendToConsole's args; pipeErr is what it returns.
	sentID  string
	sentCmd string
	pipeErr error
}

func (f *fakeConsole) Run(_ context.Context, id, cmd string) (string, error) {
	f.ranID = id
	f.ranCmd = cmd
	return f.out, nil
}

// SendToConsole is fakeConsole's console-pipe half: pipeErr is what SendToConsole returns.
func (f *fakeConsole) SendToConsole(_ context.Context, id, cmd string) error {
	f.sentID, f.sentCmd = id, cmd
	return f.pipeErr
}

// fakeInstaller is a LocalInstaller test double.
type fakeInstaller struct {
	began bool
	spec  store.Server
}

func (f *fakeInstaller) Begin(srv store.Server) bool {
	f.began = true
	f.spec = srv
	return true
}

func newLocalNode(ctrl *fakeCtrl, prov *fakeProv) *localNode {
	return NewLocalNode(ctrl, prov, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, os.TempDir())
}

func TestLocalNodeDelegatesEnsureRunning(t *testing.T) {
	f := &fakeCtrl{}
	var n NodeClient = NewLocalNode(f, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	addr, err := n.EnsureRunning(context.Background(), "srv-1")
	if err != nil || addr != "127.0.0.1:30000" {
		t.Fatalf("EnsureRunning = (%q,%v), want (127.0.0.1:30000,nil)", addr, err)
	}
	if f.ensured != "srv-1" {
		t.Fatalf("delegate id = %q, want srv-1", f.ensured)
	}
}

func TestLocalNodeProvisionDelegatesToProvisioner(t *testing.T) {
	fp := &fakeProv{}
	n := NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 2048}
	addr, err := n.ProvisionSpec(context.Background(), srv, []int{25565})
	if err != nil {
		t.Fatalf("ProvisionSpec: %v", err)
	}
	if addr != "127.0.0.1:25600" {
		t.Fatalf("addr = %q, want 127.0.0.1:25600", addr)
	}
	if fp.provisioned != "s1" {
		t.Fatalf("provisioned = %q, want s1", fp.provisioned)
	}
}

// A server being created must reach the provisioner's fresh path — the only one
// that moves a leftover data dir aside instead of booting the new server on it
// — and everything else (re-provision, a move's target) must stay on the plain
// path, where the data dir IS the server's own.
func TestLocalNodeProvisionFreshSpecTakesTheFreshPath(t *testing.T) {
	fp := &fakeProv{}
	n := NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 2048}
	addr, err := n.ProvisionFreshSpec(context.Background(), srv, []int{25565})
	if err != nil {
		t.Fatalf("ProvisionFreshSpec: %v", err)
	}
	if addr != "127.0.0.1:25600" {
		t.Fatalf("addr = %q, want 127.0.0.1:25600", addr)
	}
	if fp.provisionedFresh != "s1" || fp.provisioned != "" {
		t.Fatalf("fresh=%q plain=%q, want the fresh path only", fp.provisionedFresh, fp.provisioned)
	}

	plain := &fakeProv{}
	n = NewLocalNode(&fakeCtrl{}, plain, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if _, err := n.ProvisionSpec(context.Background(), srv, nil); err != nil {
		t.Fatalf("ProvisionSpec: %v", err)
	}
	if plain.provisioned != "s1" || plain.provisionedFresh != "" {
		t.Fatalf("fresh=%q plain=%q, want the plain path only", plain.provisionedFresh, plain.provisioned)
	}
}

func TestLocalNodeDeprovisionDelegatesToProvisioner(t *testing.T) {
	fp := &fakeProv{}
	n := NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	err := n.DeprovisionID(context.Background(), "s1")
	if err != nil {
		t.Fatalf("DeprovisionID: %v", err)
	}
}

// TestLocalNodeDeprovisionKeepBackupDelegatesToProvisioner mirrors
// TestLocalNodeDeprovisionDelegatesToProvisioner but for the keep-backup
// variant (Task B5 review fix): DeprovisionKeepBackupID must route to
// prov.DeprovisionKeepBackup, not prov.Deprovision.
func TestLocalNodeDeprovisionKeepBackupDelegatesToProvisioner(t *testing.T) {
	fp := &fakeProv{}
	n := NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	err := n.DeprovisionKeepBackupID(context.Background(), "s1")
	if err != nil {
		t.Fatalf("DeprovisionKeepBackupID: %v", err)
	}
	if fp.deprovisionKeepID != "s1" {
		t.Fatalf("prov.DeprovisionKeepBackup not called with s1, got %q", fp.deprovisionKeepID)
	}
}

func TestLocalNodeStartAsyncDelegatesToCtrl(t *testing.T) {
	fc := &fakeCtrl{}
	n := NewLocalNode(fc, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	err := n.StartAsyncSpec(context.Background(), store.Server{ID: "s1"})
	if err != nil {
		t.Fatalf("StartAsyncSpec: %v", err)
	}
}

func TestLocalNodeHibernateIDDelegatesToCtrl(t *testing.T) {
	fc := &fakeCtrl{}
	n := NewLocalNode(fc, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	err := n.HibernateID(context.Background(), "s1")
	if err != nil {
		t.Fatalf("HibernateID: %v", err)
	}
}

// --- New tests: Task 3 TDD ---

func TestLocalNodeListFilesDelegatesToFileStore(t *testing.T) {
	ff := &fakeFiles{entries: []FileEntry{{Name: "world", IsDir: true, Size: 0}, {Name: "server.properties", IsDir: false, Size: 1024}}}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	entries, err := n.ListFiles(context.Background(), "s1", "")
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if ff.listed != "s1" {
		t.Fatalf("listed server = %q, want s1", ff.listed)
	}
	if len(entries) != 2 {
		t.Fatalf("entries count = %d, want 2", len(entries))
	}
	if entries[0].Name != "world" || !entries[0].IsDir {
		t.Fatalf("entries[0] = %+v, want {world true 0}", entries[0])
	}
}

func TestLocalNodeReadFileDelegatesToFileStore(t *testing.T) {
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	content, truncated, err := n.ReadFile(context.Background(), "s1", "server.properties")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if truncated {
		t.Fatal("truncated should be false")
	}
	if string(content) != "content" {
		t.Fatalf("content = %q, want content", string(content))
	}
}

func TestLocalNodeWriteFileDelegatesToFileStore(t *testing.T) {
	ff := &fakeFiles{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.WriteFile(context.Background(), "s1", "server.properties", []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if ff.wroteServerID != "s1" || ff.wrotePath != "server.properties" || string(ff.wroteContent) != "hello" {
		t.Fatalf("Write not delegated: server=%q path=%q content=%q", ff.wroteServerID, ff.wrotePath, ff.wroteContent)
	}
	// WriteFile must route to Write, never to Create — the two have opposite
	// collision behavior (overwrite vs. refuse).
	if ff.createdPath != "" {
		t.Fatalf("WriteFile must not call Create, but createdPath = %q", ff.createdPath)
	}
}

// TestLocalNodeCreateFileDelegatesToFileStore is the WriteFile-vs-Create half
// of the review finding above: localNode.CreateFile calling n.files.Write
// instead of n.files.Create previously returned nil here too (Write and
// Create share the same signature, so a swapped call is invisible to a
// nil-error-only check) — asserting Create's own args AND that Write was
// never touched is what actually distinguishes the two.
func TestLocalNodeCreateFileDelegatesToFileStore(t *testing.T) {
	ff := &fakeFiles{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.CreateFile(context.Background(), "s1", "server.properties", []byte("hello")); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if ff.createdServerID != "s1" || ff.createdPath != "server.properties" || string(ff.createdContent) != "hello" {
		t.Fatalf("Create not delegated: server=%q path=%q content=%q", ff.createdServerID, ff.createdPath, ff.createdContent)
	}
	if ff.wrotePath != "" {
		t.Fatalf("CreateFile must not call Write (would silently overwrite), but wrotePath = %q", ff.wrotePath)
	}
}

func TestLocalNodeDeleteFileDelegatesToFileStore(t *testing.T) {
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.DeleteFile(context.Background(), "s1", "old-file.txt"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
}

func TestLocalNodeRunCommandDelegatesToConsole(t *testing.T) {
	fc := &fakeConsole{out: "pong"}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, fc, nil, &fakeInstaller{}, t.TempDir())
	out, err := n.RunCommand(context.Background(), "s1", "ping")
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if fc.ranID != "s1" {
		t.Fatalf("console saw id = %q, want s1", fc.ranID)
	}
	if fc.ranCmd != "ping" {
		t.Fatalf("console saw cmd = %q, want ping", fc.ranCmd)
	}
	if out != "pong" {
		t.Fatalf("output = %q, want pong", out)
	}
}

// The provisioner needs the whole spec, not the id: which directories a world
// IS depends on level-name. localNode used to build store.Server{ID: id} and
// throw the properties away, so ResetWorld wiped the default "world" family —
// leaving the active world intact and deleting an unrelated one (audit
// 2026-08-27, CRITICAL). The fake only recorded the id, which is why it could
// not catch that; it now records the spec.
func TestLocalNodeResetWorldPassesTheWholeSpec(t *testing.T) {
	fp := &fakeProv{}
	n := NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	spec := store.Server{ID: "s1", Properties: map[string]string{"level-name": "smp"}}
	if err := n.ResetWorld(context.Background(), spec); err != nil {
		t.Fatalf("ResetWorld: %v", err)
	}
	if fp.resetWorld != "s1" {
		t.Fatalf("resetWorld server = %q, want s1", fp.resetWorld)
	}
	if got := fp.resetWorldSpec.Properties["level-name"]; got != "smp" {
		t.Fatalf("level-name reached the provisioner as %q, want smp — the spec was dropped", got)
	}
}

// TestLocalNodeGetServerBuildDelegatesToProvisioner verifies localNode routes
// GetServerBuild straight to prov.InstalledJar — the disk is local, so there is
// no other place this data could come from.
func TestLocalNodeGetServerBuildDelegatesToProvisioner(t *testing.T) {
	fp := &fakeProv{installedBuild: "132", installedJar: "/data/paper-1.21.11-132.jar"}
	n := NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11"}
	got, err := n.GetServerBuild(context.Background(), srv)
	if err != nil {
		t.Fatalf("GetServerBuild: %v", err)
	}
	if got.Build != "132" || got.Jar != "/data/paper-1.21.11-132.jar" {
		t.Fatalf("got %+v, want {132 /data/paper-1.21.11-132.jar}", got)
	}
	if fp.installedJarSrv.ID != "s1" {
		t.Fatalf("prov.InstalledJar not called with the spec, got %+v", fp.installedJarSrv)
	}
}

// TestLocalNodeGetServerBuildEmptyWhenNothingInstalled is the honesty case:
// nothing on disk must surface as ("", ""), never a guess.
func TestLocalNodeGetServerBuildEmptyWhenNothingInstalled(t *testing.T) {
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	got, err := n.GetServerBuild(context.Background(), store.Server{ID: "s1"})
	if err != nil {
		t.Fatalf("GetServerBuild: %v", err)
	}
	if got.Build != "" || got.Jar != "" {
		t.Fatalf("got %+v, want zero value", got)
	}
}

// TestLocalNodeCreateTransferSnapshotDelegatesToBackupsCreateBackup is task-6
// review IMPORTANT finding 4: on the LOCAL (co-located) leg,
// LocalBackupManager.CreateBackup is already safe (cmd/controlplane's
// clusterBackupManager.CreateBackup calls backup.Manager.CreateFile, which
// neither persists a central-DB row nor prunes retention) — so
// CreateTransferSnapshot must simply delegate to it, not reinvent a second
// "safe" path.
func TestLocalNodeCreateTransferSnapshotDelegatesToBackupsCreateBackup(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	meta, err := n.CreateTransferSnapshot(context.Background(), "s1")
	if err != nil {
		t.Fatalf("CreateTransferSnapshot: %v", err)
	}
	if fb.created != "s1" {
		t.Fatalf("expected the underlying CreateBackup (LocalBackupManager) to be called with s1, got %q", fb.created)
	}
	if fb.createdKind != "" {
		t.Fatalf("a transfer snapshot carried kind %q — it is no backup of any kind", fb.createdKind)
	}
	if meta.ID != "bk1" {
		t.Fatalf("meta.ID = %q, want bk1", meta.ID)
	}
}

// TestLocalNodeDeleteTransferSnapshotDelegatesToBackupsDeleteFile is task-7
// review IMPORTANT finding 1's fix: DeleteTransferSnapshot is
// CreateTransferSnapshot's delete-side counterpart, delegating to
// LocalBackupManager.DeleteFile (backup.Manager.DeleteFile, which removes
// the archive with NO store lookup) rather than DeleteBackup, whose
// local-leg implementation (backup.Manager.Delete) requires a successful
// GetBackup first and can never reach the filesystem for an id the central
// store has never heard of.
func TestLocalNodeDeleteTransferSnapshotDelegatesToBackupsDeleteFile(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.DeleteTransferSnapshot(context.Background(), "s1", "bk1"); err != nil {
		t.Fatalf("DeleteTransferSnapshot: %v", err)
	}
	if fb.deletedFileServerID != "s1" || fb.deletedFileBackupID != "bk1" {
		t.Fatalf("expected the underlying DeleteFile (LocalBackupManager) to be called with (s1, bk1), got (%q, %q)", fb.deletedFileServerID, fb.deletedFileBackupID)
	}
	if fb.deleted != "" {
		t.Fatalf("DeleteTransferSnapshot must NOT call the store-backed DeleteBackup, got deleted=%q", fb.deleted)
	}
}

// TestLocalNodeDownloadTransferSnapshotDelegatesToBackupsOpenFile is the
// 2026-07-30 production fix, and the read-side mirror of the
// DeleteTransferSnapshot test above: the local leg must read the archive
// through LocalBackupManager.OpenFile (backup.Manager.OpenFile — canonical
// path, no store lookup), never through Open, whose central-Postgres-backed
// GetBackup can never resolve an id that was deliberately never inserted.
// Binding this leg to Open is what made MigrateServer a11 na-1 -> na-2 fail
// with "download: backup not found".
func TestLocalNodeDownloadTransferSnapshotDelegatesToBackupsOpenFile(t *testing.T) {
	fb := &fakeBackups{openFileContent: []byte("transfer-bytes")}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	var buf bytes.Buffer
	if err := n.DownloadTransferSnapshot(context.Background(), "s1", "bk1", &buf); err != nil {
		t.Fatalf("DownloadTransferSnapshot: %v", err)
	}
	if fb.openFileServerID != "s1" || fb.openFileBackupID != "bk1" {
		t.Fatalf("expected the underlying OpenFile (LocalBackupManager) to be called with (s1, bk1), got (%q, %q)", fb.openFileServerID, fb.openFileBackupID)
	}
	if fb.openServerID != "" || fb.openBackupID != "" {
		t.Fatalf("DownloadTransferSnapshot must NOT call the store-backed Open, got (%q, %q)", fb.openServerID, fb.openBackupID)
	}
	if buf.String() != "transfer-bytes" {
		t.Fatalf("streamed content = %q, want transfer-bytes", buf.String())
	}
}

func TestLocalNodeBeginInstallDelegatesToInstaller(t *testing.T) {
	fi := &fakeInstaller{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, fi, t.TempDir())
	started, err := n.BeginInstall(context.Background(), store.Server{ID: "s1", ModpackRef: "create-fabric"})
	if err != nil {
		t.Fatalf("BeginInstall: %v", err)
	}
	if !started {
		t.Fatal("BeginInstall should return true")
	}
	if !fi.began {
		t.Fatal("installer.Begin not called")
	}
	if fi.spec.ID != "s1" {
		t.Fatalf("installer saw spec.ID = %q, want s1", fi.spec.ID)
	}
}

func TestLocalNodeCreateBackupDelegatesToBackupManager(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	meta, err := n.CreateBackup(context.Background(), "s1", "preop")
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if fb.created != "s1" {
		t.Fatalf("backups.Create saw id = %q, want s1", fb.created)
	}
	if fb.createdKind != "preop" {
		t.Fatalf("backups.Create saw kind = %q, want preop — the label for the offsite mirror is set where the archive is written", fb.createdKind)
	}
	if meta.ID != "bk1" {
		t.Fatalf("meta.ID = %q, want bk1", meta.ID)
	}
	if meta.SizeBytes != 512 {
		t.Fatalf("meta.SizeBytes = %d, want 512", meta.SizeBytes)
	}
}

func TestLocalNodeListBackupsDelegatesToBackupManager(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	metas, err := n.ListBackups(context.Background(), "s1")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if fb.listed != "s1" {
		t.Fatalf("backups.List saw id = %q, want s1", fb.listed)
	}
	if len(metas) != 1 || metas[0].ID != "bk1" {
		t.Fatalf("metas = %+v, want [{bk1 s1 0 0}]", metas)
	}
}

func TestLocalNodeRestoreBackupDelegatesToBackupManager(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.RestoreBackup(context.Background(), "s1", "bk1"); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if fb.restored != "bk1" {
		t.Fatalf("backups.Restore saw id = %q, want bk1", fb.restored)
	}
}

func TestLocalNodeDeleteBackupDelegatesToBackupManager(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.DeleteBackup(context.Background(), "s1", "bk1"); err != nil {
		t.Fatalf("DeleteBackup: %v", err)
	}
	if fb.deleted != "bk1" {
		t.Fatalf("backups.Delete saw id = %q, want bk1", fb.deleted)
	}
}

// TestLocalNodeExtractArchiveDelegatesToBackupManager proves localNode.ExtractArchive
// forwards every argument to LocalBackupManager.ExtractArchive unchanged and
// returns its result unchanged — the fakeBackups.extract* fields existed but
// were never asserted against (Task 4 review), so a swapped archiveRel/destRel,
// a dropped capBytes, or a stubbed-out `return backup.Extracted{}, nil` would
// have passed the whole suite undetected.
func TestLocalNodeExtractArchiveDelegatesToBackupManager(t *testing.T) {
	fb := &fakeBackups{extractRes: backup.Extracted{Files: 2, Dirs: 1, Bytes: 10}}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	res, err := n.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 5<<20, 1000)
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if fb.extractServerID != "s1" || fb.extractArchiveRel != "plugins/a.tar.gz" || fb.extractDestRel != "plugins" {
		t.Fatalf("backups.ExtractArchive saw serverID/archiveRel/destRel = %q/%q/%q, want s1/plugins/a.tar.gz/plugins",
			fb.extractServerID, fb.extractArchiveRel, fb.extractDestRel)
	}
	if fb.extractCapBytes != 5<<20 || fb.extractMaxEntries != 1000 {
		t.Fatalf("backups.ExtractArchive saw capBytes/maxEntries = %d/%d, want %d/1000", fb.extractCapBytes, fb.extractMaxEntries, 5<<20)
	}
	if res != fb.extractRes {
		t.Fatalf("res = %+v, want %+v (the fake's canned return)", res, fb.extractRes)
	}
}

// FileEntry/BackupMeta struct mapping tests.

func TestFileEntryMapping(t *testing.T) {
	e := FileEntry{Name: "server.properties", IsDir: false, Size: 1024}
	if e.Name != "server.properties" || e.IsDir || e.Size != 1024 {
		t.Fatalf("FileEntry fields: %+v", e)
	}
}

func TestBackupMetaMapping(t *testing.T) {
	m := BackupMeta{ID: "bk-1", ServerID: "s1", CreatedAtUnix: 1718800000, SizeBytes: 2048}
	if m.ID != "bk-1" || m.ServerID != "s1" || m.CreatedAtUnix != 1718800000 || m.SizeBytes != 2048 {
		t.Fatalf("BackupMeta fields: %+v", m)
	}
}

// --- Task 4: streaming methods on localNode ---

func TestLocalNodeDownloadBackupCopiesFromOpen(t *testing.T) {
	fb := &fakeBackups{openContent: []byte("archive-bytes")}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	var buf bytes.Buffer
	if err := n.DownloadBackup(context.Background(), "s1", "bk1", &buf); err != nil {
		t.Fatalf("DownloadBackup: %v", err)
	}
	if fb.openServerID != "s1" {
		t.Fatalf("Open called with serverID=%q, want s1", fb.openServerID)
	}
	if fb.openBackupID != "bk1" {
		t.Fatalf("Open called with backupID=%q, want bk1", fb.openBackupID)
	}
	if buf.String() != "archive-bytes" {
		t.Fatalf("downloaded content = %q, want archive-bytes", buf.String())
	}
}

func TestLocalNodeImportWorldSpoolsAndCallsImportArchive(t *testing.T) {
	payload := "world-archive-content"
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.ImportWorld(context.Background(), "s1", strings.NewReader(payload)); err != nil {
		t.Fatalf("ImportWorld: %v", err)
	}
	if fb.importedPath == "" {
		t.Fatal("ImportArchive was not called")
	}
	// Temp file should be removed after the call.
	if _, statErr := os.Stat(fb.importedPath); !os.IsNotExist(statErr) {
		t.Fatalf("temp file %q should have been removed, stat err = %v", fb.importedPath, statErr)
	}
	if string(fb.importContent) != payload {
		t.Fatalf("importContent = %q, want %q", string(fb.importContent), payload)
	}
}

// TestLocalNodeImportWorldRejectsOversizedReader verifies that ImportWorld
// returns an error when the reader exceeds importWorldCap and does not call
// ImportArchive (the world is left untouched).
func TestLocalNodeImportWorldRejectsOversizedReader(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())

	// Construct a reader that is one byte over the cap.
	oversized := io.LimitReader(strings.NewReader(strings.Repeat("x", 1)), importWorldCap+1)
	// We can't actually generate 512 MiB in a unit test, so use a synthetic
	// reader that reports importWorldCap+1 bytes.
	err := n.ImportWorld(context.Background(), "s1", &sizedReader{size: importWorldCap + 1})
	if err == nil {
		t.Fatal("ImportWorld with oversized reader: expected error, got nil")
	}
	if fb.importedPath != "" {
		t.Fatalf("ImportArchive should NOT have been called for oversized import, got path=%q", fb.importedPath)
	}
	_ = oversized // suppress unused
}

// sizedReader produces n zero bytes — used to simulate a large upload without
// actually allocating importWorldCap bytes in memory.
type sizedReader struct {
	size    int64
	emitted int64
}

func (s *sizedReader) Read(p []byte) (int, error) {
	remaining := s.size - s.emitted
	if remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > remaining {
		n = remaining
	}
	for i := int64(0); i < n; i++ {
		p[i] = 0
	}
	s.emitted += n
	return int(n), nil
}

// TestLocalNodeImportWorldUnderCapSucceeds verifies that ImportWorld under the
// cap still calls ImportArchive with the correct spooled content.
func TestLocalNodeImportWorldUnderCapSucceeds(t *testing.T) {
	payload := []byte("small-world-archive")
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.ImportWorld(context.Background(), "s1", bytes.NewReader(payload)); err != nil {
		t.Fatalf("ImportWorld under cap: %v", err)
	}
	if fb.importedPath == "" {
		t.Fatal("ImportArchive was not called")
	}
	if string(fb.importContent) != string(payload) {
		t.Fatalf("importContent = %q, want %q", string(fb.importContent), string(payload))
	}
}

// TestLocalNodeImportBackupSpoolsAndCallsImportBackupArchive verifies
// localNode.ImportBackup — the path exercised when a server move's
// DESTINATION is the control node itself — spools r and calls
// backups.ImportBackupArchive with serverID, backupID, and the correct
// spooled content, then removes the temp file. Before this test, this exact
// path (node.go's ImportBackup) had zero coverage even though fakeBackups
// already carried the importedBackup* fields to assert on (Task 3 review).
func TestLocalNodeImportBackupSpoolsAndCallsImportBackupArchive(t *testing.T) {
	payload := "backup-archive-content"
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.ImportBackup(context.Background(), "s1", "bk1", strings.NewReader(payload)); err != nil {
		t.Fatalf("ImportBackup: %v", err)
	}
	if fb.importedBackupServerID != "s1" {
		t.Fatalf("importedBackupServerID = %q, want s1", fb.importedBackupServerID)
	}
	if fb.importedBackupID != "bk1" {
		t.Fatalf("importedBackupID = %q, want bk1", fb.importedBackupID)
	}
	if fb.importedBackupPath == "" {
		t.Fatal("ImportBackupArchive was not called")
	}
	// Temp file should be removed after the call.
	if _, statErr := os.Stat(fb.importedBackupPath); !os.IsNotExist(statErr) {
		t.Fatalf("temp file %q should have been removed, stat err = %v", fb.importedBackupPath, statErr)
	}
	if string(fb.importedBackupContent) != payload {
		t.Fatalf("importedBackupContent = %q, want %q", string(fb.importedBackupContent), payload)
	}
}

// TestLocalNodeImportBackupPropagatesSpoolFailureWithoutCallingImportBackupArchive
// verifies that when spooling fails, ImportBackup returns an error and never
// calls ImportBackupArchive (an incomplete/corrupt spool must not be handed to
// the backup layer as if it were the whole archive).
//
// This uses a synthetic read error rather than literally exceeding
// nodeTransferCap (20 GiB): an earlier version of this test used a
// size-reporting synthetic reader (like TestLocalNodeImportWorldRejectsOversizedReader
// does, at importWorldCap = 512 MiB) to trigger a REAL cap breach — but
// spoolToTempFile always physically writes every byte it reads up to the cap
// to the temp file before it can detect the overflow, so at 20 GiB that meant
// ~20 GiB of real disk writes and over a minute of wall-clock time per test
// run. spoolToTempFile's own cap enforcement is already proven directly (with
// a small injected cap) in spool_test.go; this test instead proves the
// integration point — a spool failure of ANY kind short-circuits before
// ImportBackupArchive is called — cheaply.
func TestLocalNodeImportBackupPropagatesSpoolFailureWithoutCallingImportBackupArchive(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())

	boom := errors.New("boom")
	err := n.ImportBackup(context.Background(), "s1", "bk1", &erroringReader{err: boom})
	if err == nil {
		t.Fatal("ImportBackup with a failing reader: expected error, got nil")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("got %v, want it to wrap the underlying read error %v", err, boom)
	}
	if fb.importedBackupPath != "" {
		t.Fatalf("ImportBackupArchive should NOT have been called after a spool failure, got path=%q", fb.importedBackupPath)
	}
}

// TestLocalNodeImportBackupUnderCapSucceeds verifies that ImportBackup under
// the cap still calls ImportBackupArchive with the correct spooled content.
func TestLocalNodeImportBackupUnderCapSucceeds(t *testing.T) {
	payload := []byte("small-backup-archive")
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.ImportBackup(context.Background(), "s1", "bk1", bytes.NewReader(payload)); err != nil {
		t.Fatalf("ImportBackup under cap: %v", err)
	}
	if fb.importedBackupPath == "" {
		t.Fatal("ImportBackupArchive was not called")
	}
	if string(fb.importedBackupContent) != string(payload) {
		t.Fatalf("importedBackupContent = %q, want %q", string(fb.importedBackupContent), string(payload))
	}
}

func TestLocalNodeUploadModDelegatesToWriteStream(t *testing.T) {
	ff := &fakeFiles{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	payload := "jar-bytes"
	if err := n.UploadMod(context.Background(), "s1", "plugins/myplugin.jar", strings.NewReader(payload), 1024*1024, int64(len(payload))); err != nil {
		t.Fatalf("UploadMod: %v", err)
	}
	if ff.streamServerID != "s1" {
		t.Fatalf("WriteStream serverID = %q, want s1", ff.streamServerID)
	}
	if ff.streamPath != "plugins/myplugin.jar" {
		t.Fatalf("WriteStream path = %q, want plugins/myplugin.jar", ff.streamPath)
	}
	if ff.streamCap != 1024*1024 {
		t.Fatalf("WriteStream cap = %d, want %d", ff.streamCap, 1024*1024)
	}
	if ff.streamExpectSize != int64(len(payload)) {
		t.Fatalf("WriteStream expectedSize = %d, want %d", ff.streamExpectSize, len(payload))
	}
	if string(ff.streamContent) != payload {
		t.Fatalf("WriteStream content = %q, want %q", string(ff.streamContent), payload)
	}
}

// --- Task 4: RunConsoleCommand (pipe with RCON fallback) ---

func TestLocalNodeRunConsoleCommandUsesPipe(t *testing.T) {
	fc := &fakeConsole{out: "ignored"}
	n := NewLocalNode(nil, nil, nil, nil, fc, nil, nil, "")
	out, delivery, err := n.RunConsoleCommand(context.Background(), "s1", "lp info")
	if err != nil {
		t.Fatalf("RunConsoleCommand: %v", err)
	}
	if delivery != DeliveryConsole {
		t.Errorf("delivery = %q, want %q", delivery, DeliveryConsole)
	}
	if out != "" {
		t.Errorf("out = %q, want empty — pipe output arrives via the log tail", out)
	}
	if fc.sentID != "s1" || fc.sentCmd != "lp info" {
		t.Errorf("SendToConsole got (%q,%q), want (s1, lp info)", fc.sentID, fc.sentCmd)
	}
}

// TestLocalNodeRunConsoleCommandPropagatesNonSentinelPipeError guards the
// errors.Is gate in RunConsoleCommand: only lifecycle.ErrConsoleUnsupported
// falls back to RCON. A real exec/network error from the pipe must be
// returned as-is, never silently routed into the RCON fallback — that would
// hide genuine breakage from everyone (review finding, Task 4).
func TestLocalNodeRunConsoleCommandPropagatesNonSentinelPipeError(t *testing.T) {
	fc := &fakeConsole{out: "should never be reached", pipeErr: errors.New("exec: container busy")}
	n := NewLocalNode(nil, nil, nil, nil, fc, nil, nil, "")
	out, delivery, err := n.RunConsoleCommand(context.Background(), "s1", "list")
	if err == nil || err.Error() != "exec: container busy" {
		t.Fatalf("err = %v, want the non-sentinel pipe error", err)
	}
	if fc.ranCmd != "" {
		t.Errorf("RCON leg was called (ranCmd = %q), want it never called", fc.ranCmd)
	}
	if delivery != "" {
		t.Errorf("delivery = %q, want empty", delivery)
	}
	if out != "" {
		t.Errorf("out = %q, want empty", out)
	}
}

func TestLocalNodeRunConsoleCommandFallsBackToRCON(t *testing.T) {
	fc := &fakeConsole{out: "There are 0 of a max of 20 players online:", pipeErr: lifecycle.ErrConsoleUnsupported}
	n := NewLocalNode(nil, nil, nil, nil, fc, nil, nil, "")
	out, delivery, err := n.RunConsoleCommand(context.Background(), "s1", "list")
	if err != nil {
		t.Fatalf("RunConsoleCommand: %v", err)
	}
	if delivery != DeliveryRCON {
		t.Errorf("delivery = %q, want %q", delivery, DeliveryRCON)
	}
	if out != fc.out {
		t.Errorf("out = %q, want the RCON output %q", out, fc.out)
	}
	if fc.ranCmd != "list" {
		t.Errorf("RCON ran %q, want %q", fc.ranCmd, "list")
	}
}

// TestLocalNodeImportServerDataUsesTheTrustedImportPath is the localNode twin of
// clustersvc's TestNodeServer_ImportServerData_UsesTheTrustedImportPath. The
// control node hosts servers itself (na-1), so a move landing there goes through
// this leg, not the gRPC one — fixing only the remote leg would leave every move
// onto the control node still dying on the customer-upload cap.
func TestLocalNodeImportServerDataUsesTheTrustedImportPath(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	body := "data-dir-archive"

	if err := n.ImportServerData(context.Background(), "srv1", strings.NewReader(body)); err != nil {
		t.Fatalf("ImportServerData: %v", err)
	}
	if string(fb.nodeImportContent) != body {
		t.Errorf("node import content = %q, want %q — the move did not take the trusted path", fb.nodeImportContent, body)
	}
	if fb.importedPath != "" {
		t.Errorf("the move went through the UNTRUSTED upload path (%q) — that is the 2 GiB cap it dies on", fb.importedPath)
	}

	// The customer upload must stay on the capped path.
	fu := &fakeBackups{}
	un := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fu, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := un.ImportWorld(context.Background(), "srv1", strings.NewReader(body)); err != nil {
		t.Fatalf("ImportWorld: %v", err)
	}
	if string(fu.importContent) != body {
		t.Errorf("upload import content = %q, want %q", fu.importContent, body)
	}
	if fu.nodeImportedPath != "" {
		t.Errorf("a customer upload took the UNCAPPED node path (%q)", fu.nodeImportedPath)
	}
}
