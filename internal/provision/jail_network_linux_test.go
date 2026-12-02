//go:build linux

package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// networkJailDirs lays a node's data root out the way the network render sees
// it: the backend's data dir and its network's proxy dir side by side under
// <base>/root, and "outside" beyond the data root altogether.
func networkJailDirs(t *testing.T) (dataDir, outside string) {
	t.Helper()
	base := t.TempDir()
	dataDir = filepath.Join(base, "root", "attacker")
	outside = filepath.Join(base, "outside")
	mkdirs(t, dataDir)
	mkdirs(t, outside)
	return dataDir, outside
}

// proxyDirOf is the data dir of the network's proxy (px-eu) next to dataDir.
func proxyDirOf(dataDir string) string { return filepath.Join(filepath.Dir(dataDir), "px-eu") }

// plantProxySecret gives the network's proxy the forwarding.secret the itzg
// VELOCITY image writes on first boot, so the backend render gets past it.
func plantProxySecret(t *testing.T, dataDir string) {
	t.Helper()
	writeFile(t, filepath.Join(proxyDirOf(dataDir), "forwarding.secret"), "s3cret\n")
}

// TestJailNetworkBackendRenderRefusesSymlinkEscapes: writeNetworkConfig runs on
// every start and wake of every non-proxy server. For a network member it read
// the proxy's forwarding.secret, then read and rewrote config/paper-global.yml,
// server.properties and the wiring receipt through any symlink, each via the
// predictable "<file>.tmp" + rename. A link on a read path copied the target
// into the tenant's dir; a link on forwarding.secret rendered ANY file the
// control-plane can read — another tenant's, or its own environment with the
// API key in it — into the tenant's paper-global.yml as the "secret".
func TestJailNetworkBackendRenderRefusesSymlinkEscapes(t *testing.T) {
	srv := store.Server{ID: "attacker", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}
	render := func(dataDir string) error {
		return writeBackendNetworkConfig(srv, Config{DataRoot: filepath.Dir(dataDir)}, dataDir)
	}
	yamlLeak := "settings:\n  note: " + jailCanary + "\n"
	paperGlobal := filepath.Join("config", "paper-global.yml")

	runJailEscapeCases(t, networkJailDirs, []jailEscapeCase{
		{
			name: "config/paper-global.yml is a relative link to a file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "pg.yml"), yamlLeak)
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join("..", "..", "..", "outside", "pg.yml"), filepath.Join(dataDir, paperGlobal))
			},
			op:     render,
			refuse: true,
		},
		{
			name: "config/paper-global.yml is an absolute link to a file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "pg.yml"), yamlLeak)
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join(outside, "pg.yml"), filepath.Join(dataDir, paperGlobal))
			},
			op:     render,
			refuse: true,
		},
		{
			name: "the config directory links outside",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "cdir", "paper-global.yml"), yamlLeak)
				symlink(t, filepath.Join("..", "..", "outside", "cdir"), filepath.Join(dataDir, "config"))
			},
			op:     render,
			refuse: true,
		},
		{
			name: "server.properties is a link to a file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "sp"), "motd="+jailCanary+"\n")
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join("..", "..", "outside", "sp"), filepath.Join(dataDir, "server.properties"))
			},
			op:     render,
			refuse: true,
		},
		{
			// The pre-jail render only READ through this link (the write went
			// via rename, which replaces the link itself), so nothing outside
			// changes either way: the refusal is the whole contract here — a
			// root read of an arbitrary file, a FIFO or a sparse monster.
			name: "the wiring receipt is a link to a file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "receipt.json"), `{"note":"`+jailCanary+`"}`)
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join("..", "..", "outside", "receipt.json"), filepath.Join(dataDir, networkWiringReceiptName))
			},
			op:     render,
			refuse: true,
		},
		{
			name: "forwarding.secret links to another tenant's file",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFile(t, filepath.Join(outside, "theirs"), jailCanary+"\n")
				mkdirs(t, proxyDirOf(dataDir))
				symlink(t, filepath.Join("..", "..", "outside", "theirs"), filepath.Join(proxyDirOf(dataDir), "forwarding.secret"))
				mkdirs(t, filepath.Join(dataDir, "config"))
			},
			op:     render,
			refuse: true,
		},
		{
			name: "forwarding.secret links to the control-plane's own environment",
			plant: func(t *testing.T, dataDir, _ string) {
				mkdirs(t, proxyDirOf(dataDir))
				symlink(t, "/proc/self/environ", filepath.Join(proxyDirOf(dataDir), "forwarding.secret"))
				mkdirs(t, filepath.Join(dataDir, "config"))
			},
			op:     render,
			refuse: true,
			leak:   environNeedle,
		},
		{
			name: "the old predictable temp config/paper-global.yml.tmp is a link out",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "victim"), jailCanary)
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join("..", "..", "..", "outside", "victim"), filepath.Join(dataDir, paperGlobal+".tmp"))
			},
			op:     render,
			refuse: false,
			after: func(t *testing.T, dataDir string) {
				p := filepath.Join(dataDir, paperGlobal)
				assertRegularFile(t, p)
				if got := mustReadFile(t, p); !strings.Contains(got, `secret: "s3cret"`) {
					t.Fatalf("the in-jail paper-global.yml did not get the block:\n%s", got)
				}
			},
		},
		{
			name: "the old predictable temp server.properties.tmp is a link out",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "victim"), jailCanary)
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join("..", "..", "outside", "victim"), filepath.Join(dataDir, "server.properties.tmp"))
			},
			op:     render,
			refuse: false,
			after: func(t *testing.T, dataDir string) {
				p := filepath.Join(dataDir, "server.properties")
				assertRegularFile(t, p)
				if got := mustReadFile(t, p); !strings.Contains(got, "online-mode=false") {
					t.Fatalf("the in-jail server.properties did not get online-mode=false:\n%s", got)
				}
			},
		},
		{
			name: "the old predictable temp of the wiring receipt is a link out",
			plant: func(t *testing.T, dataDir, outside string) {
				plantProxySecret(t, dataDir)
				writeFile(t, filepath.Join(outside, "victim"), jailCanary)
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join("..", "..", "outside", "victim"), filepath.Join(dataDir, networkWiringReceiptName+".tmp"))
			},
			op:     render,
			refuse: false,
			after: func(t *testing.T, dataDir string) {
				assertRegularFile(t, filepath.Join(dataDir, networkWiringReceiptName))
			},
		},
	})
}

// TestJailNetworkBackendUnwireRefusesSymlinkEscapes: the unwire runs on EVERY
// start of every server that is in no network. It read config/paper-global.yml
// through any link, and when the target carried our marker it cut the block and
// wrote the rest back via "<file>.tmp" + rename — copying the target in, or,
// with the config directory linked, rewriting the target in place.
func TestJailNetworkBackendUnwireRefusesSymlinkEscapes(t *testing.T) {
	srv := store.Server{ID: "attacker", Type: "PAPER"} // in no network: the unwire path
	unwire := func(dataDir string) error {
		return writeBackendNetworkConfig(srv, Config{DataRoot: filepath.Dir(dataDir)}, dataDir)
	}
	managed := "proxies:\n" +
		"  " + networkConfigBeginMarker + "\n" +
		"  velocity:\n    enabled: true\n    online-mode: true\n    secret: \"s3cret\"\n" +
		"  " + networkConfigEndMarker + "\n" +
		"settings:\n  note: " + jailCanary + "\n"

	runJailEscapeCases(t, networkJailDirs, []jailEscapeCase{
		{
			name: "config/paper-global.yml links to a managed file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFile(t, filepath.Join(outside, "pg.yml"), managed)
				mkdirs(t, filepath.Join(dataDir, "config"))
				symlink(t, filepath.Join("..", "..", "..", "outside", "pg.yml"), filepath.Join(dataDir, "config", "paper-global.yml"))
			},
			op:     unwire,
			refuse: true,
		},
		{
			name: "the config directory links to a managed file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFile(t, filepath.Join(outside, "cdir", "paper-global.yml"), managed)
				symlink(t, filepath.Join("..", "..", "outside", "cdir"), filepath.Join(dataDir, "config"))
			},
			op:     unwire,
			refuse: true,
		},
	})
}

// TestJailNetworkProxyRefusesSymlinkEscapes covers the proxy half: the render
// (and, for a proxy in no network, the unwire) read velocity.toml and the
// receipt through any link and rewrote velocity.toml via the predictable
// velocity.toml.tmp + rename.
func TestJailNetworkProxyRefusesSymlinkEscapes(t *testing.T) {
	member := store.Server{
		ID: "attacker", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true,
	}
	render := func(dataDir string) error { return writeProxyNetworkConfig(member, dataDir) }
	unwire := func(dataDir string) error {
		return writeProxyNetworkConfig(store.Server{ID: "attacker", Type: "VELOCITY"}, dataDir)
	}
	withCanary := func(t *testing.T) []byte {
		return append(proxyLiveFixture(t), []byte("\n# "+jailCanary+"\n")...)
	}

	runJailEscapeCases(t, jailDirs, []jailEscapeCase{
		{
			name: "velocity.toml is a link to a file outside (render)",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFileBytes(t, filepath.Join(outside, "v.toml"), withCanary(t))
				symlink(t, filepath.Join("..", "outside", "v.toml"), filepath.Join(dataDir, "velocity.toml"))
			},
			op:     render,
			refuse: true,
		},
		{
			// Read-only escape, as in the backend table: the old render read
			// the outside file's member list and swept those names out of the
			// tenant's own velocity.toml; the refusal is the contract.
			name: "the wiring receipt is a link to a file outside (render)",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFileBytes(t, filepath.Join(dataDir, "velocity.toml"), proxyLiveFixture(t))
				writeFile(t, filepath.Join(outside, "r.json"), `{"note":"`+jailCanary+`","members":["lobby"]}`)
				symlink(t, filepath.Join("..", "outside", "r.json"), filepath.Join(dataDir, networkWiringReceiptName))
			},
			op:     render,
			refuse: true,
		},
		{
			name: "the old predictable temp velocity.toml.tmp is a link out (render)",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFileBytes(t, filepath.Join(dataDir, "velocity.toml"), proxyLiveFixture(t))
				writeFile(t, filepath.Join(outside, "victim"), jailCanary)
				symlink(t, filepath.Join("..", "outside", "victim"), filepath.Join(dataDir, "velocity.toml.tmp"))
			},
			op:     render,
			refuse: false,
			after: func(t *testing.T, dataDir string) {
				p := filepath.Join(dataDir, "velocity.toml")
				assertRegularFile(t, p)
				if got := mustReadFile(t, p); !strings.Contains(got, `survival = "172.17.0.1:30001"`) {
					t.Fatalf("the in-jail velocity.toml did not get the member:\n%s", got)
				}
			},
		},
		{
			name: "velocity.toml links to a managed file outside (unwire)",
			plant: func(t *testing.T, dataDir, outside string) {
				managed := append(withCanary(t), []byte(networkConfigBeginMarker+"\n"+networkConfigEndMarker+"\n")...)
				writeFileBytes(t, filepath.Join(outside, "v.toml"), managed)
				symlink(t, filepath.Join("..", "outside", "v.toml"), filepath.Join(dataDir, "velocity.toml"))
			},
			op:     unwire,
			refuse: true,
		},
	})
}

// TestJailNetworkConfigRefusesFIFOWithoutBlocking: every read the network render
// makes was a plain os.ReadFile, so a FIFO on any of its paths parked the
// start. The unwire's is the worst of them: it runs on every start of every
// server in no network.
func TestJailNetworkConfigRefusesFIFOWithoutBlocking(t *testing.T) {
	member := store.Server{ID: "attacker", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}
	render := func(dataDir string) error {
		return writeBackendNetworkConfig(member, Config{DataRoot: filepath.Dir(dataDir)}, dataDir)
	}
	unwire := func(dataDir string) error {
		return writeBackendNetworkConfig(store.Server{ID: "attacker", Type: "PAPER"}, Config{DataRoot: filepath.Dir(dataDir)}, dataDir)
	}
	proxy := store.Server{
		ID: "attacker", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true,
	}

	runJailFIFOCases(t, networkJailDirs, []jailFIFOCase{
		{
			name: "forwarding.secret is a FIFO (render)",
			plant: func(t *testing.T, dataDir string) string {
				mkdirs(t, filepath.Join(dataDir, "config"))
				return mkfifo(t, filepath.Join(proxyDirOf(dataDir), "forwarding.secret"))
			},
			op:      render,
			wantErr: true,
		},
		{
			name: "the wiring receipt is a FIFO (render)",
			plant: func(t *testing.T, dataDir string) string {
				plantProxySecret(t, dataDir)
				mkdirs(t, filepath.Join(dataDir, "config"))
				return mkfifo(t, filepath.Join(dataDir, networkWiringReceiptName))
			},
			op:      render,
			wantErr: true,
		},
		{
			name: "config/paper-global.yml is a FIFO (render)",
			plant: func(t *testing.T, dataDir string) string {
				plantProxySecret(t, dataDir)
				return mkfifo(t, filepath.Join(dataDir, "config", "paper-global.yml"))
			},
			op:      render,
			wantErr: true,
		},
		{
			name: "server.properties is a FIFO (render)",
			plant: func(t *testing.T, dataDir string) string {
				plantProxySecret(t, dataDir)
				mkdirs(t, filepath.Join(dataDir, "config"))
				return mkfifo(t, filepath.Join(dataDir, "server.properties"))
			},
			op:      render,
			wantErr: true,
		},
		{
			name: "config/paper-global.yml is a FIFO (unwire, every start)",
			plant: func(t *testing.T, dataDir string) string {
				return mkfifo(t, filepath.Join(dataDir, "config", "paper-global.yml"))
			},
			op:      unwire,
			wantErr: true,
		},
		{
			// Our own receipt name: an unreadable receipt still proves the
			// wiring was ours (networkreceipt.go), so the unwire takes it back
			// and drops the receipt — the FIFO included — without blocking.
			name: "the wiring receipt is a FIFO (unwire, every start)",
			plant: func(t *testing.T, dataDir string) string {
				return mkfifo(t, filepath.Join(dataDir, networkWiringReceiptName))
			},
			op:      unwire,
			wantErr: false,
		},
		{
			name: "velocity.toml is a FIFO (proxy render)",
			plant: func(t *testing.T, dataDir string) string {
				return mkfifo(t, filepath.Join(dataDir, "velocity.toml"))
			},
			op:      func(dataDir string) error { return writeProxyNetworkConfig(proxy, dataDir) },
			wantErr: true,
		},
		// The write side: every pre-jail replace os.WriteFile'd the predictable
		// "<file>.tmp" first, and opening a FIFO there for writing blocks until
		// a reader comes. The jail's temp names are unpredictable, so a FIFO on
		// an old name is never opened and the render still lands.
		{
			name: "the old predictable temp config/paper-global.yml.tmp is a FIFO (render)",
			plant: func(t *testing.T, dataDir string) string {
				plantProxySecret(t, dataDir)
				return mkfifo(t, filepath.Join(dataDir, "config", "paper-global.yml.tmp"))
			},
			op:      render,
			wantErr: false,
		},
		{
			name: "the old predictable temp server.properties.tmp is a FIFO (render)",
			plant: func(t *testing.T, dataDir string) string {
				plantProxySecret(t, dataDir)
				mkdirs(t, filepath.Join(dataDir, "config"))
				return mkfifo(t, filepath.Join(dataDir, "server.properties.tmp"))
			},
			op:      render,
			wantErr: false,
		},
		{
			name: "the old predictable temp of the wiring receipt is a FIFO (render)",
			plant: func(t *testing.T, dataDir string) string {
				plantProxySecret(t, dataDir)
				mkdirs(t, filepath.Join(dataDir, "config"))
				return mkfifo(t, filepath.Join(dataDir, networkWiringReceiptName+".tmp"))
			},
			op:      render,
			wantErr: false,
		},
		{
			name: "the old predictable temp velocity.toml.tmp is a FIFO (proxy render)",
			plant: func(t *testing.T, dataDir string) string {
				writeFileBytes(t, filepath.Join(dataDir, "velocity.toml"), proxyLiveFixture(t))
				return mkfifo(t, filepath.Join(dataDir, "velocity.toml.tmp"))
			},
			op:      func(dataDir string) error { return writeProxyNetworkConfig(proxy, dataDir) },
			wantErr: false,
		},
	})
}

// TestJailNetworkRenderFollowsInDirSymlinks is the counterpart of the escape
// tables: a symlink that stays INSIDE the data dir is the tenant's own layout,
// not an escape, and must keep working — the jail is confinement, not a
// blanket symlink ban (the same contract TestJailFollowsInDirSymlink pins for
// server.properties).
func TestJailNetworkRenderFollowsInDirSymlinks(t *testing.T) {
	dataDir, _ := networkJailDirs(t)
	plantProxySecret(t, dataDir)
	mkdirs(t, filepath.Join(dataDir, "shared-config"))
	symlink(t, "shared-config", filepath.Join(dataDir, "config"))
	srv := store.Server{ID: "attacker", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: filepath.Dir(dataDir)}, dataDir); err != nil {
		t.Fatalf("the render refused an in-jail symlinked config dir: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dataDir, "shared-config", "paper-global.yml"))
	if err != nil || !strings.Contains(string(got), `secret: "s3cret"`) {
		t.Fatalf("the block did not land through the in-jail link: err=%v\n%s", err, got)
	}
}
