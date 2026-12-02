package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"mchost/internal/store"
)

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustModTime(t *testing.T, path string) interface{} {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

// setUpNetworkFixture builds the on-disk layout writeBackendNetworkConfig
// expects: a proxy dir carrying forwarding.secret (as the itzg VELOCITY
// image writes it), and a backend data dir with config/ already present (as
// it would be after other Provision seeds have run before this one).
func setUpNetworkFixture(t *testing.T) (root, dataDir string) {
	t.Helper()
	root = t.TempDir()
	proxyDir := filepath.Join(root, "px-eu")
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "forwarding.secret"), []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir = filepath.Join(root, "b1")
	if err := os.MkdirAll(filepath.Join(dataDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, dataDir
}

// The backend's managed block carries exactly what modern forwarding needs:
// enabled, the secret read from ITS OWN node's proxy dir, and an online-mode
// that MATCHES the proxy (PaperMC: "must match the online-mode setting in
// your velocity.toml"). server.properties online-mode is false in BOTH modes
// — the proxy authenticates, not the backend.
func TestBackendBlockMatchesProxyAuthMode(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	got, _ := os.ReadFile(filepath.Join(dataDir, "config", "paper-global.yml"))
	if !strings.Contains(string(got), "secret: \"s3cret\"") {
		t.Fatalf("secret not rendered from the proxy's own dir:\n%s", got)
	}
	if !strings.Contains(string(got), "online-mode: false") {
		t.Fatalf("offline network must render velocity online-mode false:\n%s", got)
	}
	props, _ := os.ReadFile(filepath.Join(dataDir, "server.properties"))
	if !strings.Contains(string(props), "online-mode=false") {
		t.Fatalf("backend server.properties must be offline in both modes:\n%s", props)
	}
}

// The premium counterpart: velocity's online-mode must flip to true (PaperMC
// requires it to match the proxy's own velocity.toml), while
// server.properties stays online-mode=false regardless — that line is the
// condition for forwarding to work at all, not part of the toggle.
func TestBackendBlockPremiumOnlineModeTrue(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	got := mustReadFile(t, filepath.Join(dataDir, "config", "paper-global.yml"))
	if !strings.Contains(got, "online-mode: true") {
		t.Fatalf("premium network must render velocity online-mode true:\n%s", got)
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if !strings.Contains(props, "online-mode=false") {
		t.Fatalf("backend server.properties must stay offline even in premium mode:\n%s", props)
	}
}

// A second render with unchanged inputs must not touch the file: every write
// on a proxy costs a reload, and needless churn turns the mechanism into
// noise people stop reading. Gone three times to also catch the "breaks on
// the second pass" class the P3 spike hit for velocity.toml.
func TestBackendRenderIsIdempotent(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatal(err)
	}
	yamlPath := filepath.Join(dataDir, "config", "paper-global.yml")
	propsPath := filepath.Join(dataDir, "server.properties")

	first := mustReadFile(t, yamlPath)
	firstProps := mustReadFile(t, propsPath)
	firstYAMLMod := mustModTime(t, yamlPath)
	firstPropsMod := mustModTime(t, propsPath)

	for i := 0; i < 2; i++ {
		if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
			t.Fatal(err)
		}
		if got := mustReadFile(t, yamlPath); got != first {
			t.Fatalf("pass %d: paper-global.yml changed:\ngot:\n%s\nwant:\n%s", i+2, got, first)
		}
		if got := mustReadFile(t, propsPath); got != firstProps {
			t.Fatalf("pass %d: server.properties changed:\ngot:\n%s\nwant:\n%s", i+2, got, firstProps)
		}
		if got := mustModTime(t, yamlPath); got != firstYAMLMod {
			t.Fatalf("pass %d: paper-global.yml was rewritten without changing", i+2)
		}
		if got := mustModTime(t, propsPath); got != firstPropsMod {
			t.Fatalf("pass %d: server.properties was rewritten without changing", i+2)
		}
	}
}

// The secret lives on the proxy's own node. If the proxy id points somewhere
// this node doesn't have, rendering must FAIL, not silently produce a block
// without a secret — an offline backend without forwarding trusts anyone.
func TestBackendRenderFailsWhenProxyDirMissing(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "b1")
	if err := os.MkdirAll(filepath.Join(dataDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err == nil {
		t.Fatal("missing proxy secret must be an error, not a silent partial render")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !os.IsNotExist(err) {
		t.Fatal("no partial render: paper-global.yml must not exist after a failed secret read")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "server.properties")); !os.IsNotExist(err) {
		t.Fatal("no partial render: server.properties must not exist after a failed secret read")
	}
}

// An empty forwarding.secret (proxy mid-first-boot, file created but not yet
// written) must fail the same way a missing file does — a rendered block
// with an empty secret is worse than no block, not a softer case of one.
func TestBackendRenderFailsWhenSecretEmpty(t *testing.T) {
	root := t.TempDir()
	proxyDir := filepath.Join(root, "px-eu")
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "forwarding.secret"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "b1")
	if err := os.MkdirAll(filepath.Join(dataDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err == nil {
		t.Fatal("empty proxy secret must be an error, not a silent partial render")
	}
}

// Not a network member at all: NetworkID == "" must leave BOTH files
// completely untouched, including online-mode — a single server's
// online-mode is its own setting, already exposed by its own toggle
// (disambiguation rule 3).
func TestBackendSkipsNonNetworkedServer(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte("motd=hi\nonline-mode=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !os.IsNotExist(err) {
		t.Fatal("paper-global.yml must not be created for a non-networked server")
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if props != "motd=hi\nonline-mode=true\n" {
		t.Fatalf("server.properties must be untouched for a non-networked server, got:\n%s", props)
	}
}

// A network member whose auth mode hasn't been sourced yet (Task 6 not run,
// or the same "not sourced" state store.Server.NetworkAuthMode documents)
// must be left alone too — guessing premium for what might be an offline
// network would desync online-mode across the two sides silently
// (disambiguation rule 1), the exact failure mode this arc removes.
func TestBackendSkipsUnknownAuthMode(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: ""}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !os.IsNotExist(err) {
		t.Fatal("paper-global.yml must not be created while auth mode is unknown")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "server.properties")); !os.IsNotExist(err) {
		t.Fatal("server.properties must not be created while auth mode is unknown")
	}
}

// Re-rendering over a file Paper itself has since rewritten (our markers
// preserved, but surrounded by content we never wrote — Paper fills in the
// rest of proxies.* with its own defaults on first boot) must still find and
// splice only the block between the markers, leaving the rest byte-for-byte.
//
// The managed block here sits NESTED inside an existing root proxies:
// section, not carrying its own root key (Critical 1, task-4 fix round 1):
// config/paper-global.yml routinely already has a proxies: section
// (bungee-cord, proxy-protocol from our own itzg patch) before we ever
// touch the file, and a duplicate root proxies: key doesn't error in
// YAML — it silently keeps only the last one, taking bungee-cord and
// proxy-protocol down with it.
func TestBackendRenderSplicesExistingFileOutsideMarkers(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	existing := "settings:\n  save-empty-scoreboard-teams: false\n" +
		"proxies:\n" +
		"  bungee-cord:\n" +
		"    online-mode: true\n" +
		"  " + networkConfigBeginMarker + "\n" +
		"  velocity:\n" +
		"    enabled: true\n" +
		"    online-mode: true\n" +
		"    secret: stale-secret\n" +
		"  " + networkConfigEndMarker + "\n" +
		"config-version: 33\n"
	if err := os.WriteFile(filepath.Join(dataDir, "config", "paper-global.yml"), []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := mustReadFile(t, filepath.Join(dataDir, "config", "paper-global.yml"))
	if !strings.HasPrefix(got, "settings:\n  save-empty-scoreboard-teams: false\n") {
		t.Fatalf("content before the proxies section must survive untouched:\n%s", got)
	}
	if !strings.HasSuffix(got, "config-version: 33\n") {
		t.Fatalf("content after the proxies section must survive untouched:\n%s", got)
	}
	if !strings.Contains(got, "  bungee-cord:\n    online-mode: true\n") {
		t.Fatalf("sibling keys inside proxies: must survive untouched:\n%s", got)
	}
	if !strings.Contains(got, "secret: \"s3cret\"") || strings.Contains(got, "stale-secret") {
		t.Fatalf("secret must be refreshed to the current value:\n%s", got)
	}
	if !strings.Contains(got, "online-mode: false") {
		t.Fatalf("online-mode must be refreshed to the current auth mode:\n%s", got)
	}
	if strings.Count(got, "proxies:") != 1 {
		t.Fatalf("must not introduce a second root proxies: key:\n%s", got)
	}
}

// liveFixture returns the byte-for-byte content of a real prod
// config/paper-global.yml (server a12, node eu-3: 148 lines, LF, sha256
// 1f775e6c3d3e829fb3f01bd662bf6427f931b4580e3c09f60f99ca96e404950b). Its
// proxies: section already carries bungee-cord, proxy-protocol: true, and a
// disabled velocity: child — exactly the shape that broke the first
// implementation (network-config-ownership design §3.3).
func liveFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "paper-global-live.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// dropMarkerLine removes the whole line whose trimmed content equals marker
// (indentation and all), simulating a rewrite that drops the comment line
// entirely rather than leaving a dangling indent behind — the same thing
// Paper's own re-serialization does when it drops comments it doesn't own.
// A naive strings.ReplaceAll(content, marker+"\n", "") is NOT equivalent: it
// strips the marker text but leaves that line's OWN leading indent glued
// onto the next line, silently shifting that next line's indentation by the
// marker's indent width — corrupting the very structure these tests exist
// to exercise, not the file Paper would actually produce.
func dropMarkerLine(t *testing.T, content, marker string) string {
	t.Helper()
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	dropped := false
	for _, ln := range lines {
		if strings.TrimSpace(ln) == marker {
			dropped = true
			continue
		}
		out = append(out, ln)
	}
	if !dropped {
		t.Fatalf("test setup: marker line %q not found in content", marker)
	}
	return strings.Join(out, "\n")
}

// decodeYAMLOrFail is the oracle for Critical 1: gopkg.in/yaml.v3 (the same
// dependency already in go.mod, and the same family of parser Paper's
// loader uses) refuses to decode a document with a duplicate mapping key —
// unlike org.yaml:snakeyaml, which silently last-wins. A render that
// produces two root proxies: keys fails HERE, loudly, instead of quietly
// losing bungee-cord/proxy-protocol on the live box.
func decodeYAMLOrFail(t *testing.T, content string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		t.Fatalf("rendered config/paper-global.yml is not valid YAML (duplicate proxies: or velocity: key?): %v\n%s", err, content)
	}
	return doc
}

// Critical 1, full oracle: render over the real prod fixture, parse the
// result with yaml.v3, and assert on the DECODED TREE — not string
// contains — that exactly one proxies: key survived with bungee-cord and
// proxy-protocol intact, and that our velocity: child (not the fixture's
// disabled default) is the one left standing. Also covers the Important
// from review: three renders over a REALISTIC starting file (not an empty
// config/) must be byte-for-byte stable, and the second/third pass must not
// touch the file at all (mtime unchanged) — TestBackendRenderIsIdempotent
// only ever starts from an empty config/, a state live Paper is never in.
func TestBackendRenderOverLiveFixtureIsValidAndIdempotent(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	yamlPath := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(yamlPath, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	first := mustReadFile(t, yamlPath)
	doc := decodeYAMLOrFail(t, first)
	proxies, ok := doc["proxies"].(map[string]any)
	if !ok {
		t.Fatalf("proxies: missing or not a mapping:\n%s", first)
	}
	bc, ok := proxies["bungee-cord"].(map[string]any)
	if !ok || bc["online-mode"] != true {
		t.Fatalf("proxies.bungee-cord must survive with online-mode: true:\n%s", first)
	}
	if proxies["proxy-protocol"] != true {
		t.Fatalf("proxies.proxy-protocol must survive as true (itzg patch, ADR-0023):\n%s", first)
	}
	vel, ok := proxies["velocity"].(map[string]any)
	if !ok {
		t.Fatalf("proxies.velocity missing or not a mapping:\n%s", first)
	}
	if vel["enabled"] != true {
		t.Fatalf("proxies.velocity.enabled must be true:\n%s", first)
	}
	if vel["online-mode"] != false {
		t.Fatalf("offline network must render velocity online-mode false:\n%s", first)
	}
	if vel["secret"] != "s3cret" {
		t.Fatalf("proxies.velocity.secret must be ours, not the fixture's disabled default:\n%s", first)
	}

	firstMod := mustModTime(t, yamlPath)
	for i := 0; i < 2; i++ {
		if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
			t.Fatalf("pass %d: %v", i+2, err)
		}
		got := mustReadFile(t, yamlPath)
		if got != first {
			t.Fatalf("pass %d over the live fixture: paper-global.yml changed:\ngot:\n%s\nwant:\n%s", i+2, got, first)
		}
		decodeYAMLOrFail(t, got)
		if gotMod := mustModTime(t, yamlPath); gotMod != firstMod {
			t.Fatalf("pass %d over the live fixture: file was rewritten without changing", i+2)
		}
	}
}

// Second layer of Critical 1: Paper does not preserve comments when it
// re-serializes a file it owns, so a file where Paper has since rewritten
// paper-global.yml carries our OWN velocity: values but neither marker.
// spliceManagedBlock must find that orphaned branch by its position inside
// proxies: (not by markers, since there are none) and re-mark it in place —
// not append a second one alongside it.
func TestBackendRenderRecoversWhenMarkersStrippedButOwnVelocitySurvives(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	yamlPath := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(yamlPath, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatal(err)
	}
	rendered := mustReadFile(t, yamlPath)
	stripped := dropMarkerLine(t, rendered, networkConfigBeginMarker)
	stripped = dropMarkerLine(t, stripped, networkConfigEndMarker)
	if err := os.WriteFile(yamlPath, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render after simulated Paper rewrite: %v", err)
	}
	got := mustReadFile(t, yamlPath)
	doc := decodeYAMLOrFail(t, got)
	proxies := doc["proxies"].(map[string]any)
	vel, ok := proxies["velocity"].(map[string]any)
	if !ok {
		t.Fatalf("proxies.velocity missing after recovery:\n%s", got)
	}
	if vel["enabled"] != true || vel["online-mode"] != false || vel["secret"] != "s3cret" {
		t.Fatalf("recovered velocity branch must hold current values:\n%s", got)
	}
	if strings.Count(got, "velocity:") != 1 {
		t.Fatalf("velocity: must appear exactly once after recovery, no orphaned duplicate:\n%s", got)
	}
	if strings.Count(got, networkConfigBeginMarker) != 1 || strings.Count(got, networkConfigEndMarker) != 1 {
		t.Fatalf("recovery must re-mark the branch with exactly one begin/end marker pair:\n%s", got)
	}
}

// Minor 1: a hand edit (or partial file surgery) leaves exactly one marker
// behind. That must not fall into "append a second copy at EOF" — it must
// be treated as stray noise, cleaned up, and the (now unmarked) velocity:
// branch found and re-marked via the same proxies:-aware path as the
// no-markers-at-all case.
func TestBackendRenderRecoversWhenOnlyBeginMarkerSurvives(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	yamlPath := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(yamlPath, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatal(err)
	}
	rendered := mustReadFile(t, yamlPath)
	stripped := dropMarkerLine(t, rendered, networkConfigEndMarker)
	if err := os.WriteFile(yamlPath, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render after losing the end marker: %v", err)
	}
	got := mustReadFile(t, yamlPath)
	decodeYAMLOrFail(t, got)
	if strings.Count(got, networkConfigBeginMarker) != 1 {
		t.Fatalf("exactly one begin marker must remain, no stray duplicate:\n%s", got)
	}
	if strings.Count(got, networkConfigEndMarker) != 1 {
		t.Fatalf("exactly one end marker must be present after recovery:\n%s", got)
	}
	if strings.Count(got, "velocity:") != 1 {
		t.Fatalf("velocity: must appear exactly once, no orphaned duplicate:\n%s", got)
	}
}

// Symmetric to TestBackendRenderRecoversWhenOnlyBeginMarkerSurvives: "only
// begin survives" and "only end survives" are two distinct branches of
// spliceManagedBlock's Minor 1 handling
// (beginIdx>=0 vs endIdx>=0 in the `if beginIdx >= 0 { ... } else if endIdx
// >= 0 { ... }` chain) — proving one says nothing about the other, since a
// hand edit or partial file surgery is exactly as likely to drop the begin
// marker and leave the end one behind.
func TestBackendRenderRecoversWhenOnlyEndMarkerSurvives(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	yamlPath := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(yamlPath, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatal(err)
	}
	rendered := mustReadFile(t, yamlPath)
	stripped := dropMarkerLine(t, rendered, networkConfigBeginMarker)
	if err := os.WriteFile(yamlPath, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render after losing the begin marker: %v", err)
	}
	got := mustReadFile(t, yamlPath)
	decodeYAMLOrFail(t, got)
	if strings.Count(got, networkConfigBeginMarker) != 1 {
		t.Fatalf("exactly one begin marker must be present after recovery:\n%s", got)
	}
	if strings.Count(got, networkConfigEndMarker) != 1 {
		t.Fatalf("exactly one end marker must remain, no stray duplicate:\n%s", got)
	}
	if strings.Count(got, "velocity:") != 1 {
		t.Fatalf("velocity: must appear exactly once, no orphaned duplicate:\n%s", got)
	}
}

// Minor 1 edge case: both markers present but in reverse order (endIdx < beginIdx
// from a hand edit or line swap). The old code would remove only the begin marker,
// leaving the end marker orphaned forever. The fix must remove both by descending
// index to avoid shifting remaining indices, then re-render with both markers fresh.
func TestBackendRenderRemovesBothMarkersWhenReversed(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	yamlPath := filepath.Join(dataDir, "config", "paper-global.yml")

	// Create a file with markers in reverse order (end marker above begin marker)
	reversedMarkers := "settings:\n" +
		"  save-empty-scoreboard-teams: false\n" +
		"proxies:\n" +
		"  " + networkConfigEndMarker + "\n" +
		"  velocity:\n" +
		"    enabled: false\n" +
		"    online-mode: false\n" +
		"    secret: stale-secret\n" +
		"  " + networkConfigBeginMarker + "\n" +
		"config-version: 33\n"

	if err := os.WriteFile(yamlPath, []byte(reversedMarkers), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}
	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render should handle reversed markers: %v", err)
	}

	got := mustReadFile(t, yamlPath)
	doc := decodeYAMLOrFail(t, got)

	// Verify exactly one pair of markers (old orphaned ones removed, new pair rendered)
	if strings.Count(got, networkConfigBeginMarker) != 1 {
		t.Fatalf("must have exactly one begin marker after cleanup, found multiple or none:\n%s", got)
	}
	if strings.Count(got, networkConfigEndMarker) != 1 {
		t.Fatalf("must have exactly one end marker after cleanup, found multiple or none:\n%s", got)
	}

	// Verify velocity is ours with current secret
	proxies, ok := doc["proxies"].(map[string]any)
	if !ok {
		t.Fatalf("proxies: missing or not a mapping:\n%s", got)
	}
	vel, ok := proxies["velocity"].(map[string]any)
	if !ok {
		t.Fatalf("proxies.velocity missing or not a mapping:\n%s", got)
	}
	if vel["secret"] != "s3cret" {
		t.Fatalf("velocity.secret must be our fresh secret, not the fixture's stale one:\n%s", got)
	}
}

// Critical 2 (Ruling 8): config/paper-global.yml is read only by Paper-
// family cores. Rendering it for a FABRIC member would be harmless on its
// own, but writeBackendNetworkConfig also flips server.properties
// online-mode=false unconditionally — a FABRIC backend with no working
// forwarding section and online-mode=false trusts anyone who connects. The
// whole render (both files) must refuse instead, and refuse BEFORE touching
// either file.
func TestBackendRenderRejectsNonPaperType(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte("motd=hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "FABRIC", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err == nil {
		t.Fatal("FABRIC network member must be rejected, not silently rendered or silently skipped")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !os.IsNotExist(err) {
		t.Fatal("paper-global.yml must not be created for an ineligible type")
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if props != "motd=hi\n" {
		t.Fatalf("server.properties must not be touched for an ineligible type, got:\n%s", props)
	}
}

// Empty server type is the form old database rows take before migration.
// It must be treated as ineligible and rejected fail-closed, just like
// any other non-Paper type: network config requires Paper-family cores
// to be meaningful, and flipping online-mode=false for an empty type that
// doesn't understand it would trust any connecting client.
func TestBackendRenderRejectsEmptyType(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte("motd=hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "offline"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err == nil {
		t.Fatal("empty server type must be rejected, not silently rendered or skipped")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !os.IsNotExist(err) {
		t.Fatal("paper-global.yml must not be created for an empty type")
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if props != "motd=hi\n" {
		t.Fatalf("server.properties must not be touched for an empty type, got:\n%s", props)
	}
}

// The Paper family's other member: PURPUR must render exactly like PAPER,
// not just avoid being rejected.
func TestBackendRenderAcceptsPurpurLikePaper(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	srv := store.Server{ID: "b1", Type: "PURPUR", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("PURPUR must render like PAPER: %v", err)
	}
	got := mustReadFile(t, filepath.Join(dataDir, "config", "paper-global.yml"))
	if !strings.Contains(got, "secret: \"s3cret\"") || !strings.Contains(got, "online-mode: true") {
		t.Fatalf("PURPUR must get the same managed block as PAPER:\n%s", got)
	}
}

// Minor 2: an unrecognized, non-empty NetworkAuthMode must fail loudly, not
// be treated as offline by default. "" is the only value the two existing
// no-op checks already cover (not networked / auth mode not sourced yet,
// Ruling 6) — anything else is either "premium" or "offline" by design, and
// a third value is a data error the render must not guess through.
func TestBackendRenderRejectsUnknownAuthMode(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte("motd=hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "trial"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err == nil {
		t.Fatal("garbage NetworkAuthMode must be an error, not a guessed offline default")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !os.IsNotExist(err) {
		t.Fatal("paper-global.yml must not be created for an unknown auth mode")
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if props != "motd=hi\n" {
		t.Fatalf("server.properties must not be touched for an unknown auth mode, got:\n%s", props)
	}
}

// ---------------------------------------------------------------------------
// Task 5: writeProxyNetworkConfig — the proxy's velocity.toml [servers] block.
// ---------------------------------------------------------------------------

// proxyLiveFixture returns the byte-for-byte content of a real prod
// velocity.toml (server `proxy`, node eu-3: 135 lines, LF, 0 CR, sha256
// 74b76e176ffdcca7f16894eaa9c2e4730f8078eac71f1bb6f0c08307db81f1d2). Its
// [servers] table already carries three stock placeholder entries
// (lobby/factions/minigames) and a try = ["lobby"] pointing at a backend
// nothing listens on — the exact shape spike P3 found on the live box.
func proxyLiveFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "velocity-live.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// decodeTOMLOrFail is the oracle spike P3 (and design §3.3) calls for:
// pelletier/go-toml/v2 (the Go parser task 2's spike proved agrees with
// Python's stdlib tomllib and rejects a duplicate [servers] header the same
// way Velocity's own TOML loader does) must accept the rendered file. A
// render that leaves the file unparsable fails HERE, loudly — not silently
// on the live proxy where /velocity reload would apply nothing at all.
func decodeTOMLOrFail(t *testing.T, content string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := toml.Unmarshal([]byte(content), &doc); err != nil {
		t.Fatalf("rendered velocity.toml is not valid TOML (duplicate [servers] or try key?): %v\n%s", err, content)
	}
	return doc
}

// The proxy's managed block is the whole point of the arc: [servers] entries
// the owner used to type by hand, modern forwarding, and an online-mode that
// the backends mirror.
//
// The stock file is seeded first because the render no longer has a "no file
// exists yet" branch to cover: writing one of our own is what killed a proxy
// on DEV (see TestProxyRenderWritesNothingBeforeTheImageHasWrittenVelocityToml
// for the mechanism). Every render therefore starts from the image's own file.
func TestProxyBlockRendersMembers(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "velocity.toml"), proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}, {Name: "creative", Port: 30002}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml"))
	for _, want := range []string{
		`player-info-forwarding-mode = "modern"`,
		`online-mode = true`,
		`survival = "172.17.0.1:30001"`,
		`creative = "172.17.0.1:30002"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	doc := decodeTOMLOrFail(t, got)
	servers, ok := doc["servers"].(map[string]any)
	if !ok {
		t.Fatalf("servers table missing or not a mapping:\n%s", got)
	}
	tryVal, ok := servers["try"].([]any)
	if !ok || len(tryVal) != 2 || tryVal[0] != "survival" || tryVal[1] != "creative" {
		t.Fatalf("try must reference our own members in order, got %v:\n%s", servers["try"], got)
	}
}

// Everything outside the markers is the owner's. A render must not move,
// reorder or drop it — this is the property that makes editing the file
// safe. NetworkMembersComplete is true here so this exercises the real
// splice path rather than the NetworkMembersComplete==false no-op
// (network-config-ownership design §3.3b) — see
// TestProxyRenderSkipsWhenMembersIncomplete for that case.
func TestProxyRenderPreservesOwnerContent(t *testing.T) {
	dataDir := t.TempDir()
	owner := "motd = \"my server\"\nshow-max-players = 42\n"
	if err := os.WriteFile(filepath.Join(dataDir, "velocity.toml"), []byte(owner), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "n", NetworkAuthMode: "premium", NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatal(err)
	}

	got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml"))
	if !strings.HasPrefix(got, owner) {
		t.Fatalf("owner content was not preserved verbatim at the top:\n%s", got)
	}
	decodeTOMLOrFail(t, got)
}

// The full oracle over the REAL prod fixture: render, parse with a real TOML
// parser (not string matching), and assert on the decoded tree that exactly
// one [servers] table survived with the foreign stock entries
// (lobby/factions/minigames) intact, our own entries and try present, and
// every other section (forced-hosts/advanced/query/packet-limiter, plus
// every header comment) byte-for-byte untouched. Three passes must be
// byte-identical and the file must not be rewritten (mtime unchanged) on
// passes 2 and 3 — spike P3's first attempt broke exactly here, on
// whitespace around the markers.
func TestProxyRenderOverLiveFixtureIsValidAndIdempotent(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}, {Name: "creative", Port: 30002}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	first := mustReadFile(t, path)
	if strings.Count(first, "[servers]") != 1 {
		t.Fatalf("must not introduce a second [servers] table:\n%s", first)
	}

	doc := decodeTOMLOrFail(t, first)
	if doc["online-mode"] != true {
		t.Fatalf("premium network must render root online-mode true:\n%s", first)
	}
	if doc["player-info-forwarding-mode"] != "modern" {
		t.Fatalf("player-info-forwarding-mode must be rendered modern, got %v:\n%s", doc["player-info-forwarding-mode"], first)
	}
	servers, ok := doc["servers"].(map[string]any)
	if !ok {
		t.Fatalf("servers table missing or not a mapping:\n%s", first)
	}
	for name, want := range map[string]string{
		"survival": "172.17.0.1:30001",
		"creative": "172.17.0.1:30002",
	} {
		if servers[name] != want {
			t.Fatalf("servers.%s must be %q, got %v:\n%s", name, want, servers[name], first)
		}
	}
	for name, want := range map[string]string{
		"lobby":     "127.0.0.1:30066",
		"factions":  "127.0.0.1:30067",
		"minigames": "127.0.0.1:30068",
	} {
		if servers[name] != want {
			t.Fatalf("foreign servers.%s must survive untouched as %q, got %v:\n%s", name, want, servers[name], first)
		}
	}
	tryVal, ok := servers["try"].([]any)
	if !ok || len(tryVal) != 2 || tryVal[0] != "survival" || tryVal[1] != "creative" {
		t.Fatalf("try must be replaced with our own members, not the stale lobby default, got %v:\n%s", servers["try"], first)
	}

	// Every section from [forced-hosts] onward is never touched by this
	// render — assert it survives byte-for-byte, not just "still parses".
	origStr := string(proxyLiveFixture(t))
	tailMarker := "\n[forced-hosts]\n"
	origTailIdx := strings.Index(origStr, tailMarker)
	if origTailIdx < 0 {
		t.Fatal("test fixture setup: [forced-hosts] not found in the live fixture")
	}
	origTail := origStr[origTailIdx:]
	if !strings.Contains(first, origTail) {
		t.Fatalf("content from [forced-hosts] onward must survive byte-for-byte:\nwant tail:\n%s\ngot:\n%s", origTail, first)
	}

	// Minor 2 (network-config-ownership design §3.3): the head (everything
	// before [servers], ~59 lines) must be proven intact line-by-line — not
	// inferred from how the regexes that build it happen to be written. The
	// two root scalars this render legitimately rewrites IN PLACE
	// (online-mode, player-info-forwarding-mode) are the only permitted
	// exceptions; every other line must match the original exactly.
	origHeadIdx := strings.Index(origStr, "[servers]")
	gotHeadIdx := strings.Index(first, "[servers]")
	if origHeadIdx < 0 || gotHeadIdx < 0 {
		t.Fatal("test setup: [servers] header not found")
	}
	origHeadLines := strings.Split(origStr[:origHeadIdx], "\n")
	gotHeadLines := strings.Split(first[:gotHeadIdx], "\n")
	if len(origHeadLines) != len(gotHeadLines) {
		t.Fatalf("head line count changed: orig %d lines, got %d lines:\norig:\n%s\ngot:\n%s",
			len(origHeadLines), len(gotHeadLines), origStr[:origHeadIdx], first[:gotHeadIdx])
	}
	for i := range origHeadLines {
		switch {
		case tomlRootOnlineModeLine.MatchString(origHeadLines[i]):
			if gotHeadLines[i] != "online-mode = true" {
				t.Fatalf("head line %d: online-mode not rewritten in place, got %q", i, gotHeadLines[i])
			}
		case tomlRootForwardingModeLine.MatchString(origHeadLines[i]):
			if gotHeadLines[i] != `player-info-forwarding-mode = "modern"` {
				t.Fatalf("head line %d: player-info-forwarding-mode not rewritten in place, got %q", i, gotHeadLines[i])
			}
		default:
			if gotHeadLines[i] != origHeadLines[i] {
				t.Fatalf("head line %d changed unexpectedly, must be untouched:\norig: %q\ngot:  %q", i, origHeadLines[i], gotHeadLines[i])
			}
		}
	}

	firstMod := mustModTime(t, path)
	for i := 0; i < 2; i++ {
		if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
			t.Fatalf("pass %d: %v", i+2, err)
		}
		got := mustReadFile(t, path)
		if got != first {
			t.Fatalf("pass %d over the live fixture: velocity.toml changed:\ngot:\n%s\nwant:\n%s", i+2, got, first)
		}
		decodeTOMLOrFail(t, got)
		if gotMod := mustModTime(t, path); gotMod != firstMod {
			t.Fatalf("pass %d over the live fixture: file was rewritten without changing", i+2)
		}
	}
}

// network-config-ownership design §3.3b: NetworkMembersComplete == false
// means the member list is unproven — a PARTIAL list is more dangerous than an
// empty one, since it looks legitimate while silently dropping a route. The
// render must leave the managed block exactly as it is and must not even
// open the file for write. Starts from the live fixture (which already has
// a dangling try = ["lobby"]) specifically because that's the case where
// "leave it alone" is least tempting to skip.
func TestProxyRenderSkipsWhenMembersIncomplete(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	before := mustReadFile(t, path)
	beforeMod := mustModTime(t, path)
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: false}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	after := mustReadFile(t, path)
	if after != before {
		t.Fatalf("velocity.toml must not change one byte when NetworkMembersComplete is false:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if gotMod := mustModTime(t, path); gotMod != beforeMod {
		t.Fatal("velocity.toml must not even be opened for write when NetworkMembersComplete is false")
	}
}

// A VELOCITY server not yet attached to any network (NetworkID == "") is a
// legitimate state — a freshly created proxy before the owner links it —
// and must be a no-op, same disambiguation writeBackendNetworkConfig
// applies for a non-networked backend.
func TestProxyRenderSkipsNonNetworkedProxy(t *testing.T) {
	dataDir := t.TempDir()
	srv := store.Server{ID: "px", Type: "VELOCITY"}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "velocity.toml")); !os.IsNotExist(err) {
		t.Fatal("velocity.toml must not be created for a non-networked proxy")
	}
}

// The network's auth mode hasn't been sourced yet (Task 6 not run) — a no-op
// just like writeBackendNetworkConfig's identical case, not a guessed
// default.
func TestProxyRenderSkipsWhenAuthModeUnset(t *testing.T) {
	dataDir := t.TempDir()
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: ""}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "velocity.toml")); !os.IsNotExist(err) {
		t.Fatal("velocity.toml must not be created while auth mode is unknown")
	}
}

// network-config-ownership design §3.3b: rendering the [servers] block only
// means anything for a VELOCITY server. Any other type (including empty, the form
// old rows take) must be rejected fail-closed, before any write — the
// caller (provision.go) is expected to only invoke this for Type ==
// VELOCITY in the first place, but the function itself must not trust that.
func TestProxyRenderRejectsNonVelocityType(t *testing.T) {
	dataDir := t.TempDir()
	owner := "motd = \"my server\"\n"
	if err := os.WriteFile(filepath.Join(dataDir, "velocity.toml"), []byte(owner), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px", Type: "PAPER", NetworkID: "net-1", NetworkAuthMode: "premium", NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err == nil {
		t.Fatal("non-VELOCITY type must be rejected, not silently rendered or skipped")
	}
	got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml"))
	if got != owner {
		t.Fatalf("velocity.toml must not be touched for a non-VELOCITY type, got:\n%s", got)
	}
}

func TestProxyRenderRejectsEmptyType(t *testing.T) {
	dataDir := t.TempDir()
	srv := store.Server{ID: "px", Type: "", NetworkID: "net-1", NetworkAuthMode: "premium", NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err == nil {
		t.Fatal("empty server type must be rejected, not silently rendered or skipped")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "velocity.toml")); !os.IsNotExist(err) {
		t.Fatal("velocity.toml must not be created for an empty type")
	}
}

// Minor 2's proxy-side twin (task 4 fix round 1): an unrecognized, non-empty
// NetworkAuthMode must fail loudly, not be treated as offline by default.
func TestProxyRenderRejectsUnknownAuthMode(t *testing.T) {
	dataDir := t.TempDir()
	owner := "motd = \"my server\"\n"
	if err := os.WriteFile(filepath.Join(dataDir, "velocity.toml"), []byte(owner), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "trial", NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err == nil {
		t.Fatal("garbage NetworkAuthMode must be an error, not a guessed offline default")
	}
	got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml"))
	if got != owner {
		t.Fatalf("velocity.toml must not be touched for an unknown auth mode, got:\n%s", got)
	}
}

// ---------------------------------------------------------------------------
// Task 5 fix round 1 — layer 1: structural anchor by network member name.
//
// The review proved the mechanism, not just the risk: Velocity's own config
// loader runs with autosave() (VelocityConfiguration.java:501-504) and
// periodically bumps config-version via ConfigurationMigration entries that
// call config.set(...) — each a REWRITE of the file by Velocity itself — and
// night-config's TOML writer attaches a comment to the entry it parsed next
// to, never to a free-floating position, so a marker with nothing after it
// (our end marker, which sits right before [forced-hosts]) can be dropped or
// relocated on a schedule we don't control. If that happens and the by-
// marker splice is the only defense, our own previously-rendered entries
// (survival, creative) read as "foreign" and survive next to a freshly
// appended duplicate — a hard TOML parse error, and a crash-looping proxy.
//
// These four tests exercise that recovery WITHOUT any markers to lean on:
// the structural anchor is the network member's NAME, known independently
// from srv.NetworkMembers.
// ---------------------------------------------------------------------------

// Both markers lost (the autosave/night-config mechanism above) but our own
// already-rendered entries remain — the most direct reproduction of the
// Important finding.
func TestProxyRenderDedupesByMemberNameWhenBothMarkersLost(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}, {Name: "creative", Port: 30002}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatal(err)
	}
	rendered := mustReadFile(t, path)
	stripped := dropMarkerLine(t, rendered, networkConfigBeginMarker)
	stripped = dropMarkerLine(t, stripped, networkConfigEndMarker)
	if err := os.WriteFile(path, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render after simulated Velocity autosave marker loss: %v", err)
	}
	got := mustReadFile(t, path)
	doc := decodeTOMLOrFail(t, got)
	if strings.Count(got, `survival = "172.17.0.1:30001"`) != 1 {
		t.Fatalf("survival must appear exactly once, no duplicate key:\n%s", got)
	}
	if strings.Count(got, `creative = "172.17.0.1:30002"`) != 1 {
		t.Fatalf("creative must appear exactly once, no duplicate key:\n%s", got)
	}
	servers := doc["servers"].(map[string]any)
	if servers["survival"] != "172.17.0.1:30001" || servers["creative"] != "172.17.0.1:30002" {
		t.Fatalf("servers must hold our current values:\n%s", got)
	}
}

// Only the begin marker survives (a hand edit, or partial file surgery) —
// same recovery path as the YAML side's task-4 fix, but proven here for TOML.
func TestProxyRenderDedupesByMemberNameWhenOnlyBeginMarkerSurvives(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}, {Name: "creative", Port: 30002}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatal(err)
	}
	rendered := mustReadFile(t, path)
	stripped := dropMarkerLine(t, rendered, networkConfigEndMarker)
	if err := os.WriteFile(path, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render after losing the end marker: %v", err)
	}
	got := mustReadFile(t, path)
	decodeTOMLOrFail(t, got)
	if strings.Count(got, networkConfigBeginMarker) != 1 {
		t.Fatalf("exactly one begin marker, no stray duplicate:\n%s", got)
	}
	if strings.Count(got, networkConfigEndMarker) != 1 {
		t.Fatalf("exactly one end marker after recovery:\n%s", got)
	}
	if strings.Count(got, `survival = "172.17.0.1:30001"`) != 1 {
		t.Fatalf("survival must appear exactly once, no duplicate key:\n%s", got)
	}
	if strings.Count(got, `creative = "172.17.0.1:30002"`) != 1 {
		t.Fatalf("creative must appear exactly once, no duplicate key:\n%s", got)
	}
}

// Symmetric to TestProxyRenderDedupesByMemberNameWhenOnlyBeginMarkerSurvives
// (network-config-ownership design §3.3b): spliceTOMLServersSection's
// Minor-1-equivalent handling switches on `case beginIdx >= 0: ... case
// endIdx >= 0: ...` as two separate branches — proving recovery for "only
// begin survives" says nothing about "only end survives", the case this
// test pins down.
func TestProxyRenderDedupesByMemberNameWhenOnlyEndMarkerSurvives(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}, {Name: "creative", Port: 30002}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatal(err)
	}
	rendered := mustReadFile(t, path)
	stripped := dropMarkerLine(t, rendered, networkConfigBeginMarker)
	if err := os.WriteFile(path, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render after losing the begin marker: %v", err)
	}
	got := mustReadFile(t, path)
	decodeTOMLOrFail(t, got)
	if strings.Count(got, networkConfigBeginMarker) != 1 {
		t.Fatalf("exactly one begin marker after recovery, got:\n%s", got)
	}
	if strings.Count(got, networkConfigEndMarker) != 1 {
		t.Fatalf("exactly one end marker, no stray duplicate:\n%s", got)
	}
	if strings.Count(got, `survival = "172.17.0.1:30001"`) != 1 {
		t.Fatalf("survival must appear exactly once, no duplicate key:\n%s", got)
	}
	if strings.Count(got, `creative = "172.17.0.1:30002"`) != 1 {
		t.Fatalf("creative must appear exactly once, no duplicate key:\n%s", got)
	}
}

// Both markers present but in reverse order (endIdx < beginIdx — a hand edit
// or line swap): the TOML twin of TestBackendRenderRemovesBothMarkersWhenReversed.
func TestProxyRenderDedupesByMemberNameWhenMarkersReversed(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	reversed := "online-mode = false\n" +
		"player-info-forwarding-mode = \"NONE\"\n\n" +
		"[servers]\n" +
		"\t" + networkConfigEndMarker + "\n" +
		"\tsurvival = \"172.17.0.1:30001\"\n" +
		"\tcreative = \"172.17.0.1:30002\"\n" +
		"\t" + tomlTryComment + "\n" +
		"\ttry = [\"survival\", \"creative\"]\n" +
		"\t" + networkConfigBeginMarker + "\n"
	if err := os.WriteFile(path, []byte(reversed), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "offline",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}, {Name: "creative", Port: 30002}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render should handle reversed markers: %v", err)
	}
	got := mustReadFile(t, path)
	decodeTOMLOrFail(t, got)
	if strings.Count(got, networkConfigBeginMarker) != 1 {
		t.Fatalf("exactly one begin marker after cleanup, got:\n%s", got)
	}
	if strings.Count(got, networkConfigEndMarker) != 1 {
		t.Fatalf("exactly one end marker after cleanup, got:\n%s", got)
	}
	if strings.Count(got, `survival = "172.17.0.1:30001"`) != 1 {
		t.Fatalf("survival key must appear exactly once, got:\n%s", got)
	}
	if strings.Count(got, `creative = "172.17.0.1:30002"`) != 1 {
		t.Fatalf("creative key must appear exactly once, got:\n%s", got)
	}
}

// The owner hand-typed a [servers] entry whose key happens to collide with a
// network member's name (not one of our own prior renders — the file never
// carried our markers at all). Authority is with the network composition
// regardless of who wrote the line (network-config-ownership design §3.3b,
// layer 1).
func TestProxyRenderDedupesByMemberNameWhenOwnerNamesEntryAfterMember(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	existing := "online-mode = false\n" +
		"player-info-forwarding-mode = \"NONE\"\n\n" +
		"[servers]\n" +
		"\tlobby = \"127.0.0.1:1\"\n" +
		"\tsurvival = \"10.0.0.5:9999\"\n" +
		"\ttry = [\"lobby\"]\n"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := mustReadFile(t, path)
	decodeTOMLOrFail(t, got)
	if strings.Count(got, `survival = "172.17.0.1:30001"`) != 1 {
		t.Fatalf("survival must appear exactly once with OUR value:\n%s", got)
	}
	if strings.Contains(got, "10.0.0.5:9999") {
		t.Fatalf("owner's stale hand-typed value must not survive:\n%s", got)
	}
	if !strings.Contains(got, `lobby = "127.0.0.1:1"`) {
		t.Fatalf("foreign lobby entry (not a network member name) must survive untouched:\n%s", got)
	}
}

// ---------------------------------------------------------------------------
// Task 5 fix round 2 — name validation names the server, instead of leaving
// an owner staring at an opaque TOML parse error.
// ---------------------------------------------------------------------------

// files.ValidateServerID (internal/files/files.go:82-93) lets a space or a
// quote through — it only rejects empty/"."/".."/path separators/NUL/
// non-canonical paths — and NetworkMember.Name is the member server's id, so
// a name like "bad name" reaches this render with nothing upstream having
// refused it. The error must name the offending member, not just say the
// render failed.
func TestProxyRenderRejectsInvalidMemberName(t *testing.T) {
	dataDir := t.TempDir()
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "bad name", Port: 1}},
		NetworkMembersComplete: true}

	err := writeProxyNetworkConfig(srv, dataDir)
	if err == nil {
		t.Fatal("a network member name invalid in velocity.toml must be rejected, not written")
	}
	if !strings.Contains(err.Error(), "bad name") {
		t.Fatalf("error must name the offending member (%q), got: %v", "bad name", err)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "velocity.toml")); !os.IsNotExist(statErr) {
		t.Fatal("no file must be created for an invalid member name")
	}
}

// Same rejection, but starting from an existing valid file: it must survive
// byte-for-byte, proven by content equality AND an unchanged mtime — the
// file must not even be opened for write.
func TestProxyRenderLeavesFileUntouchedForInvalidMemberName(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	before := mustReadFile(t, path)
	beforeMod := mustModTime(t, path)
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "bad name", Port: 1}},
		NetworkMembersComplete: true}

	err := writeProxyNetworkConfig(srv, dataDir)
	if err == nil {
		t.Fatal("a network member name invalid in velocity.toml must be rejected, not written")
	}
	if !strings.Contains(err.Error(), "bad name") {
		t.Fatalf("error must name the offending member (%q), got: %v", "bad name", err)
	}
	after := mustReadFile(t, path)
	if after != before {
		t.Fatalf("file must be untouched for an invalid member name:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if gotMod := mustModTime(t, path); gotMod != beforeMod {
		t.Fatal("file must not even be rewritten for an invalid member name")
	}
}

// The check must not be over-broad: ordinary member names (the ones every
// other test in this file already relies on, plus a hyphenated one) must
// still render exactly as before.
func TestProxyRenderAcceptsOrdinaryMemberNames(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "velocity.toml"), proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers: []store.NetworkMember{
			{Name: "survival", Port: 30001},
			{Name: "creative", Port: 30002},
			{Name: "lobby-2", Port: 30003},
		},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("ordinary member names must still render: %v", err)
	}
	got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml"))
	for _, want := range []string{
		`survival = "172.17.0.1:30001"`,
		`creative = "172.17.0.1:30002"`,
		`lobby-2 = "172.17.0.1:30003"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	decodeTOMLOrFail(t, got)
}

// ---------------------------------------------------------------------------
// Task 5 fix round 1 — layer 2: parse-before-write.
// ---------------------------------------------------------------------------

// A network member name that breaks TOML's bare-key syntax must be rejected
// before any write. Since network-config-ownership design §3.3b,
// validateNetworkMemberNames (called before this function ever assembles a
// block) catches this exact shape first and names the offending member —
// see TestProxyRenderRejectsInvalidMemberName below for that diagnosis. This
// test proves layer 2's parse-before-write check still refuses the same
// kind of render as a backstop, for shapes the earlier name check doesn't
// anticipate, so it must never regress to writing an unparsable file even if
// that earlier check is ever bypassed or weakened.
func TestProxyWriteRejectsRenderThatWouldNotParse(t *testing.T) {
	dataDir := t.TempDir()
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "bad name", Port: 1}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err == nil {
		t.Fatal("a render that would not parse as TOML must be rejected, not written")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "velocity.toml")); !os.IsNotExist(err) {
		t.Fatal("no file must be created when the render doesn't parse")
	}
}

// Same as above, but starting from an EXISTING valid file: the failed render
// must leave it byte-for-byte untouched, not partially overwritten — proven
// by content equality AND an unchanged mtime (the file must not even be
// opened for write).
func TestProxyWriteLeavesFileUntouchedWhenRenderWouldNotParse(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	before := mustReadFile(t, path)
	beforeMod := mustModTime(t, path)
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "bad name", Port: 1}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err == nil {
		t.Fatal("a render that would not parse as TOML must be rejected, not written")
	}
	after := mustReadFile(t, path)
	if after != before {
		t.Fatalf("file must be untouched when the render doesn't parse:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if gotMod := mustModTime(t, path); gotMod != beforeMod {
		t.Fatal("file must not even be rewritten when the render doesn't parse")
	}
}

// ---------------------------------------------------------------------------
// Task 5 fix round 1 — Minor 1: the try comment travels with try.
// ---------------------------------------------------------------------------

// The stock comment explaining try now describes OUR try line, not the
// owner's — it must move inside the managed block with it, and be stripped
// from wherever it sits outside (exact-text match), or a hand-added try
// under that comment gets silently erased on the next render.
func TestProxyRenderMovesTryCommentInsideManagedBlock(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := mustReadFile(t, path)
	if strings.Count(got, tomlTryComment) != 1 {
		t.Fatalf("try comment must appear exactly once after render, not left behind outside the block:\n%s", got)
	}
	beginPos := strings.Index(got, networkConfigBeginMarker)
	endPos := strings.Index(got, networkConfigEndMarker)
	commentPos := strings.Index(got, tomlTryComment)
	if beginPos < 0 || endPos < 0 || !(commentPos > beginPos && commentPos < endPos) {
		t.Fatalf("try comment must sit between the markers, got positions begin=%d comment=%d end=%d:\n%s", beginPos, commentPos, endPos, got)
	}
}

// ---------------------------------------------------------------------------
// Task 5 fix round 1 — Minor 2: setTOMLRootScalar's insert branch.
// ---------------------------------------------------------------------------

// online-mode and player-info-forwarding-mode are BOTH absent, but a table
// header exists — the "no scalar, insert before the first table header"
// branch (networkconfig.go, setTOMLRootScalar) that all nine prior tests
// left uncovered, because the live fixture always already carries both keys.
func TestProxyRenderInsertsMissingRootScalarsBeforeFirstTableHeader(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	existing := "# a stock file with neither root scalar present\n" +
		"[servers]\n" +
		"\tlobby = \"127.0.0.1:1\"\n"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "px", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := mustReadFile(t, path)
	idx := strings.Index(got, "[servers]")
	if idx < 0 {
		t.Fatalf("[servers] header missing from render:\n%s", got)
	}
	head := got[:idx]
	if !strings.Contains(head, "online-mode = true") {
		t.Fatalf("missing online-mode must be inserted before the first table header:\n%s", got)
	}
	if !strings.Contains(head, `player-info-forwarding-mode = "modern"`) {
		t.Fatalf("missing player-info-forwarding-mode must be inserted before the first table header:\n%s", got)
	}
	decodeTOMLOrFail(t, got)
}
