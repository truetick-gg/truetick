package provision

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

// TestDataDirWritersNeverRecreateAVanishedDataDir pins, writer by writer, what
// EnsureCurrent's comment promises for a server whose <dataRoot>/<id> has
// vanished (a rename target that never arrived, a botched move): no writer
// brings the directory back. EnsureCurrent decides the data-bind drift on the
// premise that nothing on the way creates that dir (ADR-0083), and a dir
// recreated here boots an empty world in place of the one that went missing.
//
// The pre-jail Geyser seed and voice chat seed MkdirAll'd it back as a side
// effect. Every writer now opens the data dir as an os.Root, which cannot
// create it, so each one either refuses the start (wantErr) or has nothing of
// its own to do there (no-op).
func TestDataDirWritersNeverRecreateAVanishedDataDir(t *testing.T) {
	member := store.Server{ID: "gone", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}
	proxy := store.Server{
		ID: "gone", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true,
	}

	cases := []struct {
		name string
		op   func(root, dataDir string) error
		// wantErr: the writer has work to do in the data dir, so its absence
		// must fail the start. false: nothing of the writer's own is there.
		wantErr bool
	}{
		{"proxy-protocol patch", func(_, dataDir string) error {
			return writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{ID: "gone", Type: "PAPER"}, dataDir)
		}, true},
		{"geyser seed", func(_, dataDir string) error {
			return writeGeyserConfigSeed(store.Server{ID: "gone", Type: "PAPER", BedrockCrossplay: true}, Config{}, dataDir)
		}, true},
		{"voice chat config", func(_, dataDir string) error {
			return writeVoiceChatConfig(store.Server{ID: "gone", Type: "PAPER", Hostname: "gone.truetick.gg"}, dataDir, voicePortMappings())
		}, true},
		{"accepts-transfers", func(_, dataDir string) error {
			return writeAcceptsTransfers(store.Server{ID: "gone", Type: "PAPER", Version: "1.21.1"}, dataDir)
		}, true},
		{"hardcore patch", func(_, dataDir string) error {
			return patchLevelHardcore(filepath.Join(dataDir, "world", "level.dat"), dataDir, true)
		}, false},
		{"network backend render", func(root, dataDir string) error {
			return writeNetworkConfig(member, Config{DataRoot: root}, dataDir)
		}, true},
		{"network backend unwire", func(root, dataDir string) error {
			return writeNetworkConfig(store.Server{ID: "gone", Type: "PAPER"}, Config{DataRoot: root}, dataDir)
		}, false},
		{"network proxy render", func(root, dataDir string) error {
			return writeNetworkConfig(proxy, Config{DataRoot: root}, dataDir)
		}, false},
		{"network proxy unwire", func(root, dataDir string) error {
			return writeNetworkConfig(store.Server{ID: "gone", Type: "VELOCITY"}, Config{DataRoot: root}, dataDir)
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dataDir := filepath.Join(root, "gone")
			// The backend render reads its proxy's secret from a sibling dir
			// that does exist, so it gets as far as its own missing data dir.
			if err := os.MkdirAll(filepath.Join(root, "px-eu"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "px-eu", "forwarding.secret"), []byte("s3cret\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			err := tc.op(root, dataDir)
			if tc.wantErr && err == nil {
				t.Fatal("returned nil on a vanished data dir; want an error that refuses the start")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("want a no-op on a vanished data dir, got: %v", err)
			}
			if _, statErr := os.Stat(dataDir); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("the writer recreated the vanished data dir (stat err=%v)", statErr)
			}
		})
	}
}
