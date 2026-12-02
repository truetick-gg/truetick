package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// The pre-jail network render replaced every file it owns — config/
// paper-global.yml, server.properties, the wiring receipt, velocity.toml —
// through the PREDICTABLE "<file>.tmp": whatever sat at that name (a tenant's
// own file, or on Linux a symlink planted to steer the write out of the data
// dir, see TestJailNetworkBackendRenderRefusesSymlinkEscapes) was overwritten
// and renamed over the target. The jail's temp names are unpredictable, so an
// entry already at "<file>.tmp" is not ours and must be left byte-for-byte
// alone while the render still lands.
func TestNetworkRenderLeavesPlantedPredictableTempsAlone(t *testing.T) {
	plant := func(t *testing.T, paths ...string) map[string]string {
		t.Helper()
		planted := map[string]string{}
		for i, p := range paths {
			body := "not ours " + string(rune('a'+i))
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			planted[p] = body
		}
		return planted
	}
	untouched := func(t *testing.T, planted map[string]string) {
		t.Helper()
		for p, want := range planted {
			if got, err := os.ReadFile(p); err != nil || string(got) != want {
				t.Fatalf("the render went through the predictable temp name %s: err=%v content=%q", p, err, got)
			}
		}
	}

	t.Run("backend", func(t *testing.T) {
		root, dataDir := setUpNetworkFixture(t)
		planted := plant(t,
			filepath.Join(dataDir, "config", "paper-global.yml.tmp"),
			filepath.Join(dataDir, "server.properties.tmp"),
			filepath.Join(dataDir, networkWiringReceiptName+".tmp"),
		)
		srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

		if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
			t.Fatalf("render: %v", err)
		}
		if got := mustReadFile(t, filepath.Join(dataDir, "config", "paper-global.yml")); !strings.Contains(got, `secret: "s3cret"`) {
			t.Fatalf("the block did not land:\n%s", got)
		}
		if got := mustReadFile(t, filepath.Join(dataDir, "server.properties")); !strings.Contains(got, "online-mode=false") {
			t.Fatalf("online-mode=false did not land:\n%s", got)
		}
		untouched(t, planted)
	})

	t.Run("proxy", func(t *testing.T) {
		dataDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dataDir, "velocity.toml"), proxyLiveFixture(t), 0o644); err != nil {
			t.Fatal(err)
		}
		planted := plant(t, filepath.Join(dataDir, "velocity.toml.tmp"))
		srv := store.Server{
			ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
			NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
			NetworkMembersComplete: true,
		}

		if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
			t.Fatalf("render: %v", err)
		}
		if got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml")); !strings.Contains(got, `survival = "172.17.0.1:30001"`) {
			t.Fatalf("the member did not land:\n%s", got)
		}
		untouched(t, planted)
	})
}

// The forwarding secret is read from <dataRoot>/<proxy id>, and the proxy id
// used to be joined in unchecked. A proxy id with a separator or a ".." segment
// steers that root-owned read out of the data root — to a file that is nobody's
// proxy — and the render then wires the backend to it. Ids come from the
// database and are never path-like by construction; this is the belt for that
// braces, in the spirit of M1 (TestBackendRenderRefusesEmptyProxyID).
func TestBackendRenderRefusesPathLikeProxyID(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	dataDir := filepath.Join(root, "b1")
	if err := os.MkdirAll(filepath.Join(dataDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The trap: a readable secret exactly where "<root>/../outside" leads.
	if err := os.MkdirAll(filepath.Join(base, "outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "outside", "forwarding.secret"), []byte("not-a-proxys-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "../outside", NetworkAuthMode: "premium"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err == nil {
		t.Fatal("a path-like proxy id must be refused, not joined out of the data root")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); err == nil {
		t.Fatal("nothing may be written on this path")
	}
}
