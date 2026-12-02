package api

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"mchost/internal/catalog"
	"mchost/internal/cluster"
	"mchost/internal/clustersvc"
	"mchost/internal/files"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// The production *cluster.Router is what AddServerMod lists folders through.
var _ RouterPort = (*cluster.Router)(nil)

// releasedAgent is clustersvc.NodeServer with ListFiles answering errors the
// way every agent up to and including v2026.09.23 does: wrapped as Internal,
// a missing folder included (nodeserver.go before fileOpStatus). Control and
// agents are not updated in one instant, so the control node has to read
// that shape correctly too. Everything else is the real handler — StatPath
// among it, which has gone through fileOpStatus on every agent since it
// exists, and ReadFile, which still wraps like ListFiles did.
type releasedAgent struct {
	*clustersvc.NodeServer
	files clustersvc.FileOps
}

func (a *releasedAgent) ListFiles(ctx context.Context, req *clusterv1.FilesListRequest) (*clusterv1.FilesListResponse, error) {
	if _, err := a.files.List(req.ServerId, req.Path); err != nil {
		return nil, status.Errorf(codes.Internal, "list files %s %s: %v", req.ServerId, req.Path, err)
	}
	return a.NodeServer.ListFiles(ctx, req)
}

// agentNodeSvc wires AddServerMod to a server on an agent node the way
// production does: api.Service → cluster.Router → remoteNode → gRPC (bufconn)
// → clustersvc.NodeServer → files.FileStore over a real data root. The
// server's data dir exists and is empty — exactly what CreateServer leaves
// behind (provision creates the dir; mods/ and plugins/ appear at the first
// start). released picks the agent build: this branch's, or v2026.09.23's.
func agentNodeSvc(t *testing.T, cat Catalog, srv store.Server, released bool) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, srv.ID)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fops := clustersvc.NewFileOpsAdapter(files.New(root))
	node := clustersvc.NewNodeServer(nil, nil, clustersvc.NewAgentStore(), clustersvc.WithFileOps(fops))
	var impl clusterv1.NodeServiceServer = node
	if released {
		impl = &releasedAgent{NodeServer: node, files: fops}
	}

	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	clusterv1.RegisterNodeServiceServer(gs, impl)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("bufconn dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	router := cluster.NewRouter(
		func(string) (string, bool) { return "eu-1", true },
		func(string) (store.Server, bool) { return srv, true },
		map[string]cluster.NodeClient{"eu-1": cluster.NewRemoteNode(clusterv1.NewNodeServiceClient(conn))},
	)
	return depSvc(t, cat, srv, router), dataDir
}

// cnt-01's own scenario, on an agent node — 7 of the 8 nodes docs/ops/fleet.md
// lists. A Fabric server is created (no mods/ folder yet — nothing has started
// it) and Chunky is added from the catalog. Chunky needs Fabric API; the gate
// lists mods/ to see whether a copy is already there, and the answer is "no
// folder yet". The control node reads that as an empty folder, but an agent
// node's answer arrives as Internal from every agent build up to v2026.09.23,
// so on an agent node this very add would be refused — "could not check what
// Chunky needs right now — try again in a minute" — on every try. That was an
// unshipped state of this change, caught before the gate ever ran in
// production. Both agent builds have to work: the control node can ship
// before the agents do.
func TestAddOnAFreshAgentServerBringsFabricAPI(t *testing.T) {
	for _, tc := range []struct {
		name     string
		released bool
	}{
		{"agent from this change", false},
		{"agent as released in v2026.09.23", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up, _ := modrinthReplay(t, chunkyRoutes())
			svc, _ := agentNodeSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"), tc.released)

			if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
				t.Fatalf("add Chunky on a server that never started: %v", err)
			}
			if _, ok := modRow(t, svc, "fab", "P7dR8mSH"); !ok {
				mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
				t.Fatalf("Fabric API not written: %+v", mods)
			}
			if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 2 {
				t.Fatalf("mods = %+v, want Chunky and Fabric API", mods)
			}
		})
	}
}

// agentShapedRouter answers ListFiles with a scripted error and StatPath per
// path, the way an agent node does (see releasedAgent).
type agentShapedRouter struct {
	modsFolderRouter
	statErr map[string]error
	statted []string
}

func (f *agentShapedRouter) StatPath(_ context.Context, _, path string) (cluster.StatResult, error) {
	f.statted = append(f.statted, path)
	if err, ok := f.statErr[path]; ok {
		return cluster.StatResult{}, err
	}
	return cluster.StatResult{Dirs: 1}, nil
}

var _ RouterPort = (*agentShapedRouter)(nil)

// The unit-level half of the test above, each branch pinned. The released
// agent's answer for a folder that is not there is an Internal carrying the
// os error's text; the control node asks StatPath about the same path, and
// only a NotFound there makes it an empty folder. A folder that is there but
// could not be listed, or a node that did not answer, still fails closed:
// "could not check" never becomes "nothing there".
func TestDependencyGateAsksStatPathWhenAnAgentWrapsTheListingError(t *testing.T) {
	agentMissing := status.Error(codes.Internal, "list files fab mods: openat mods: no such file or directory")
	for _, tc := range []struct {
		name    string
		listErr error
		statErr error
		want    codes.Code
		stats   int
	}{
		{"released agent, folder not there", agentMissing, status.Error(codes.NotFound, "stat path fab: not found"), codes.OK, 1},
		{"released agent, folder there but unlistable", agentMissing, nil, codes.Unavailable, 1},
		{"released agent, then the node stops answering", agentMissing, status.Error(codes.Unavailable, "connection refused"), codes.Unavailable, 1},
		// Not an Internal: nothing to re-ask. A node that did not answer the
		// listing is not asked a second question.
		{"node down", status.Error(codes.Unavailable, "connection refused"), nil, codes.Unavailable, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fr := &agentShapedRouter{modsFolderRouter: modsFolderRouter{listErr: tc.listErr}, statErr: map[string]error{}}
			if tc.statErr != nil {
				fr.statErr["mods"] = tc.statErr
			}
			svc := depSvc(t, &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}, fabricServer("fab"), fr)
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
			if status.Code(err) != tc.want {
				t.Fatalf("want %v, got %v (%v)", tc.want, status.Code(err), err)
			}
			mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
			if tc.want == codes.OK && len(mods) != 2 {
				t.Errorf("mods = %+v, want Main and its dependency", mods)
			}
			if tc.want != codes.OK && len(mods) != 0 {
				t.Errorf("a refused add wrote %+v", mods)
			}
			if len(fr.statted) != tc.stats {
				t.Errorf("StatPath asked about %v, want %d question(s)", fr.statted, tc.stats)
			}
		})
	}
}

// manifestRouter serves a mods/ listing and itzg's .modrinth-manifest.json.
type manifestRouter struct {
	agentShapedRouter
	manifest    string // "" = the file is not there
	manifestErr error  // what reading it fails with instead, when set
	reads       []string
}

func (f *manifestRouter) ReadFile(_ context.Context, _, path string) ([]byte, bool, error) {
	f.reads = append(f.reads, path)
	if f.manifestErr != nil {
		return nil, false, f.manifestErr
	}
	if path != ".modrinth-manifest.json" || f.manifest == "" {
		return nil, false, os.ErrNotExist
	}
	return []byte(f.manifest), false, nil
}

var _ RouterPort = (*manifestRouter)(nil)

// A jar itzg installed for a row that has since been removed is still in
// mods/ — until the next start, when mc-image-helper's modrinth run deletes
// every file of the previous .modrinth-manifest.json that it did not install
// again (Manifests.cleanup; BuildEnv sets MODRINTH_PROJECTS on every start, so
// that run always happens). Counting it as "already on the server" skipped the
// dependency; the next start swept the jar and started Chunky without Fabric
// API — cnt-01 again, with an "ok" stamp on the row. A jar the manifest does
// not list (uploaded, SFTP, a modpack's) is still the server's own copy.
func TestDependencyJarLeftByARemovedRowDoesNotCount(t *testing.T) {
	const apiJar = "fabric-api-0.116.17+1.21.1.jar"
	onDisk := map[string][]cluster.FileEntry{"mods": {{Name: "lithium-fabric-0.15.1.jar"}, {Name: apiJar}}}
	for _, tc := range []struct {
		name        string
		manifest    string
		manifestErr error
		statErr     error // StatPath's answer about the manifest
		wantAPIRow  bool
		wantCode    codes.Code
	}{
		{name: "left by a removed row", manifest: `{"files":["mods/lithium-fabric-0.15.1.jar","mods/` + apiJar + `"],"projects":["gvQqBUqZ","P7dR8mSH"]}`, wantAPIRow: true},
		{name: "uploaded next to catalog mods", manifest: `{"files":["mods/lithium-fabric-0.15.1.jar"],"projects":["gvQqBUqZ"]}`},
		{name: "no manifest: no catalog install ever ran", manifest: ""},
		// An agent's ReadFile wraps a missing file as Internal; StatPath says
		// what it is.
		{name: "no manifest, as an agent reports it", manifestErr: status.Error(codes.Internal, "read file fab .modrinth-manifest.json: openat .modrinth-manifest.json: no such file or directory"), statErr: status.Error(codes.NotFound, "stat path fab: not found")},
		// itzg's own Manifests.load logs a manifest it cannot parse and cleans
		// nothing up, so every jar is still there at the next start.
		{name: "manifest that does not parse", manifest: `{"files":`},
		{name: "manifest that could not be read", manifestErr: status.Error(codes.Unavailable, "connection refused"), wantCode: codes.Unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up, _ := modrinthReplay(t, chunkyRoutes())
			fr := &manifestRouter{
				agentShapedRouter: agentShapedRouter{modsFolderRouter: modsFolderRouter{listing: onDisk}, statErr: map[string]error{}},
				manifest:          tc.manifest,
				manifestErr:       tc.manifestErr,
			}
			if tc.statErr != nil {
				fr.statErr[".modrinth-manifest.json"] = tc.statErr
			}
			svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"), fr)
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"})
			if status.Code(err) != tc.wantCode {
				t.Fatalf("want %v, got %v (%v)", tc.wantCode, status.Code(err), err)
			}
			mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
			if tc.wantCode != codes.OK {
				if len(mods) != 0 {
					t.Fatalf("a refused add wrote %+v", mods)
				}
				return
			}
			if _, got := modRow(t, svc, "fab", "P7dR8mSH"); got != tc.wantAPIRow {
				t.Fatalf("Fabric API row written = %v, want %v: %+v", got, tc.wantAPIRow, mods)
			}
		})
	}
}

// The same question on a real agent's data dir, both agent builds: the
// listing, the manifest read and — where the agent wraps a missing file as
// Internal — the StatPath that tells absence apart from failure, all through
// the production path.
func TestDependencyGateReadsAnAgentsModsFolderAndManifest(t *testing.T) {
	const apiJar = "fabric-api-0.116.17+1.21.1.jar"
	for _, tc := range []struct {
		name       string
		jars       []string
		manifest   string // "" = no manifest file
		wantAPIRow bool
	}{
		{"another mod's jar, no manifest", []string{"lithium-fabric-0.15.1.jar"}, "", true},
		{"Fabric API uploaded", []string{"lithium-fabric-0.15.1.jar", apiJar}, `{"files":["mods/lithium-fabric-0.15.1.jar"],"projects":["gvQqBUqZ"]}`, false},
		{"Fabric API left by a removed row", []string{apiJar}, `{"files":["mods/` + apiJar + `"],"projects":["P7dR8mSH"]}`, true},
	} {
		for _, released := range []bool{false, true} {
			name := tc.name + "/agent from this change"
			if released {
				name = tc.name + "/agent as released in v2026.09.23"
			}
			t.Run(name, func(t *testing.T) {
				up, _ := modrinthReplay(t, chunkyRoutes())
				svc, dataDir := agentNodeSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"), released)
				if err := os.MkdirAll(filepath.Join(dataDir, "mods"), 0o755); err != nil {
					t.Fatal(err)
				}
				for _, j := range tc.jars {
					if err := os.WriteFile(filepath.Join(dataDir, "mods", j), []byte("PK"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if tc.manifest != "" {
					if err := os.WriteFile(filepath.Join(dataDir, ".modrinth-manifest.json"), []byte(tc.manifest), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
					t.Fatalf("add Chunky: %v", err)
				}
				if _, got := modRow(t, svc, "fab", "P7dR8mSH"); got != tc.wantAPIRow {
					mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
					t.Fatalf("Fabric API row written = %v, want %v: %+v", got, tc.wantAPIRow, mods)
				}
			})
		}
	}
}
