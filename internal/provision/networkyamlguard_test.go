package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"mchost/internal/store"
)

// The YAML side had no parse-before-write check, unlike the TOML side, and
// its section finder takes the FIRST root proxies: key. snakeyaml — the
// loader Paper actually uses — applies last-wins on a duplicate root key and
// does not error (design §3.3). So a file carrying two root proxies: keys
// (a hand edit, a restored older file, two guides pasted together) took our
// block into the section Paper then ignores: no forwarding at all, while
// online-mode=false had already been written a few lines earlier.
//
// That is §3.3a's "the backend believes whoever shows up", reached silently
// and with a zero exit code. The refusal has to happen BEFORE either write.
func TestBackendRenderRefusesDuplicateRootProxies(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	orig := "proxies:\n  bungee-cord:\n    online-mode: true\nsettings:\n  a: 1\nproxies:\n  proxy-protocol: true\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir)
	if err == nil {
		t.Fatal("a file with two root proxies: keys must be refused: our block would land in the section Paper ignores")
	}

	if got := mustReadFile(t, path); got != orig {
		t.Fatalf("the refused render must leave the file byte-for-byte alone:\n%s", got)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "server.properties")); statErr == nil {
		t.Fatal("online-mode=false must NOT have been written: a backend with no working forwarding and online-mode off trusts any client")
	}
}

// The secret is written bare today, on the argument that itzg's generator
// always produces an alnum token. That is somebody else's behaviour, and a
// purely numeric token is alnum: unquoted, YAML decodes it as an integer, and
// Paper reads the wrong type for a field whose mismatch is silent at the
// protocol level.
func TestBackendRenderQuotesTheSecret(t *testing.T) {
	root := t.TempDir()
	proxyDir := filepath.Join(root, "px-eu")
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "forwarding.secret"), []byte("123456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "b1")
	if err := os.MkdirAll(filepath.Join(dataDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	content := mustReadFile(t, filepath.Join(dataDir, "config", "paper-global.yml"))
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		t.Fatalf("rendered YAML does not parse: %v\n%s", err, content)
	}
	proxies, _ := doc["proxies"].(map[string]any)
	velocity, _ := proxies["velocity"].(map[string]any)
	got, ok := velocity["secret"].(string)
	if !ok {
		t.Fatalf("secret decoded as %T (%v), want a string — an unquoted numeric token is a YAML integer\n%s", velocity["secret"], velocity["secret"], content)
	}
	if got != "123456" {
		t.Fatalf("secret = %q, want %q", got, "123456")
	}
}

// A render whose assembled bytes are valid YAML still has to reach disk —
// the guard must not be a blanket refusal. Also pins that the check runs on
// the LIVE fixture shape, not just on a hand-made minimal file.
func TestBackendRenderStillWritesValidYAML(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(path, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("a valid file must still be rendered: %v", err)
	}
	if !strings.Contains(mustReadFile(t, path), "enabled: true") {
		t.Fatal("managed block missing from a file the guard should have accepted")
	}
}

// yaml.v3 rejects a duplicate mapping key at ANY depth, but the refusal named
// one cause for all of them: "a duplicate root proxies: key is the usual
// cause". For a duplicate nested three levels down inside settings:, that
// sentence sends the owner looking at a key that appears exactly once, in a
// section that has nothing to do with the failure — while the real duplicate
// sits untouched and the server stays refused.
//
// The check itself stays exactly as broad; only the diagnosis is narrowed to
// the case it was measured on.
func TestBackendRenderDoesNotBlameRootProxiesForANestedDuplicate(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	orig := "settings:\n  chunk-loading:\n    max-concurrent-sends: 2\n    max-concurrent-sends: 4\nproxies:\n  bungee-cord:\n    online-mode: true\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir)
	if err == nil {
		t.Fatal("a file yaml.v3 refuses to parse must still be refused, wherever the duplicate sits")
	}
	if strings.Contains(err.Error(), "proxies") {
		t.Fatalf("the refusal blames a root proxies: key that appears exactly once here, pointing the owner at the wrong line:\n%v", err)
	}
	if !strings.Contains(err.Error(), "max-concurrent-sends") {
		t.Fatalf("the refusal must still carry the parser's own message, which names the real key:\n%v", err)
	}
	if got := mustReadFile(t, path); got != orig {
		t.Fatalf("the refused render must leave the file byte-for-byte alone:\n%s", got)
	}
}

// The duplicate-root-proxies diagnosis is the one shape we measured on a real
// file (design §3.3: snakeyaml applies last-wins and takes proxy-protocol down
// with it), so it must survive — narrowed, not removed.
func TestBackendRenderStillNamesDuplicateRootProxiesWhenThatIsTheCause(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	orig := "proxies:\n  bungee-cord:\n    online-mode: true\nsettings:\n  a: 1\nproxies:\n  proxy-protocol: true\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir)
	if err == nil {
		t.Fatal("two root proxies: keys must still be refused")
	}
	if !strings.Contains(err.Error(), "duplicate root proxies:") {
		t.Fatalf("the one diagnosis we actually measured must survive:\n%v", err)
	}
}
