//go:build linux

package provision

import (
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

// TestJailVoiceChatRefusesSymlinkEscapes: applyVoiceChatConfig runs on every
// start and wake of a server with a udp/24454 row. Before the jail it found the
// config with os.Stat (following any link), read it with os.ReadFile, and
// replaced it via the predictable "<file>.tmp" + rename; with no config yet it
// MkdirAll'd plugins/voicechat (or config/voicechat) and seeded one. A link on
// the file copied an outside file into the tenant's dir, a link on a parent
// directory moved the whole read-splice-write outside it, and a link on the
// predictable temp name turned our write into a write anywhere.
func TestJailVoiceChatRefusesSymlinkEscapes(t *testing.T) {
	srv := store.Server{ID: "attacker", Type: "PAPER", Hostname: "attacker.truetick.gg"}
	wire := func(dataDir string) error { return writeVoiceChatConfig(srv, dataDir, voicePortMappings()) }
	// port=-1 makes the file one the writer must rewrite, so nothing short of
	// a refusal keeps it from reading the target and writing its bytes back.
	leakBody := "port=-1\nvoice_host=\n#" + jailCanary + "\n"
	pluginCfg := filepath.FromSlash(voiceChatPluginRelPath)

	runJailEscapeCases(t, jailDirs, []jailEscapeCase{
		{
			name: "voicechat-server.properties is a relative link to a file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFile(t, filepath.Join(outside, "secret.properties"), leakBody)
				mkdirs(t, filepath.Join(dataDir, "plugins", "voicechat"))
				symlink(t, filepath.Join("..", "..", "..", "outside", "secret.properties"), filepath.Join(dataDir, pluginCfg))
			},
			op:     wire,
			refuse: true,
		},
		{
			name: "voicechat-server.properties is an absolute link to a file outside",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFile(t, filepath.Join(outside, "secret.properties"), leakBody)
				mkdirs(t, filepath.Join(dataDir, "plugins", "voicechat"))
				symlink(t, filepath.Join(outside, "secret.properties"), filepath.Join(dataDir, pluginCfg))
			},
			op:     wire,
			refuse: true,
		},
		{
			name: "the plugins/voicechat directory links outside",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFile(t, filepath.Join(outside, "vdir", "voicechat-server.properties"), leakBody)
				mkdirs(t, filepath.Join(dataDir, "plugins"))
				symlink(t, filepath.Join("..", "..", "outside", "vdir"), filepath.Join(dataDir, "plugins", "voicechat"))
			},
			op:     wire,
			refuse: true,
		},
		{
			name: "the plugins directory links outside (seed path: no config yet)",
			plant: func(t *testing.T, dataDir, outside string) {
				mkdirs(t, filepath.Join(outside, "pdir"))
				symlink(t, filepath.Join("..", "outside", "pdir"), filepath.Join(dataDir, "plugins"))
			},
			op:     wire,
			refuse: true,
			absent: []string{filepath.Join("pdir", "voicechat")},
		},
		{
			name: "the mod layout's config directory links outside",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFile(t, filepath.Join(outside, "cdir", "voicechat", "voicechat-server.properties"), leakBody)
				symlink(t, filepath.Join("..", "outside", "cdir"), filepath.Join(dataDir, "config"))
			},
			op:     wire,
			refuse: true,
		},
		{
			name: "the old predictable temp name is a link out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				writeVoiceFixture(t, dataDir, voiceChatPluginRelPath, voiceFixture)
				writeFile(t, filepath.Join(outside, "victim"), jailCanary)
				symlink(t, filepath.Join("..", "..", "..", "outside", "victim"), filepath.Join(dataDir, pluginCfg+".tmp"))
			},
			op:     wire,
			refuse: false,
			after: func(t *testing.T, dataDir string) {
				p := filepath.Join(dataDir, pluginCfg)
				assertRegularFile(t, p)
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
					t.Fatalf("the in-jail config was not wired: port = %q", v)
				}
			},
		},
	})
}

// TestJailVoiceChatRefusesFIFOWithoutBlocking: a FIFO at the config path passed
// the old os.Stat (it exists and is not a directory) and os.ReadFile then
// blocked forever waiting for a writer, inside PreStart. The pre-jail write
// wedged the same way on a FIFO at the predictable "<file>.tmp" it
// os.WriteFile'd.
func TestJailVoiceChatRefusesFIFOWithoutBlocking(t *testing.T) {
	srv := store.Server{ID: "attacker", Type: "PAPER", Hostname: "attacker.truetick.gg"}
	wire := func(dataDir string) error { return writeVoiceChatConfig(srv, dataDir, voicePortMappings()) }
	runJailFIFOCases(t, jailDirs, []jailFIFOCase{
		{
			name: "voicechat-server.properties is a FIFO",
			plant: func(t *testing.T, dataDir string) string {
				return mkfifo(t, filepath.Join(dataDir, filepath.FromSlash(voiceChatPluginRelPath)))
			},
			op:      wire,
			wantErr: true,
		},
		{
			// Not our name any more (the temp is unpredictable), so a FIFO
			// there is never opened and the config still gets wired.
			name: "the old predictable temp name is a FIFO",
			plant: func(t *testing.T, dataDir string) string {
				writeVoiceFixture(t, dataDir, voiceChatPluginRelPath, voiceFixture)
				return mkfifo(t, filepath.Join(dataDir, filepath.FromSlash(voiceChatPluginRelPath)+".tmp"))
			},
			op:      wire,
			wantErr: false,
		},
	})
}
