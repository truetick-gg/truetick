package provision

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// externalProxyBackend puts a data dir into the state our own published guide
// (web/content/guides/external-velocity-proxy.md, ADR-0052) tells an owner to
// create: server.properties online-mode=false, and proxies.velocity filled in
// by hand with an EXTERNAL proxy's secret. The extra twist that makes this a
// live case rather than a hypothetical is the history — the server WAS in one
// of our networks, so a receipt from that time is still on disk and the unwire
// path runs with ownership proven.
func externalProxyBackend(t *testing.T) (root, dataDir string, member store.Server) {
	t.Helper()
	root, dataDir = setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(path, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	// No stored online-mode at all: this owner never set the property through
	// the API, they edited the file. That is the case ownerOnlineMode answers
	// with the vanilla default "true".
	member = store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "premium",
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	paperRewrite(t, path)

	repointed := strings.Replace(mustReadFile(t, path), `"s3cret"`, "their-own-external-secret", 1)
	repointed = strings.Replace(repointed, "s3cret", "their-own-external-secret", 1)
	if strings.Contains(repointed, "s3cret") {
		t.Fatalf("precondition: our secret must be gone from the re-pointed file:\n%s", repointed)
	}
	if err := os.WriteFile(path, []byte(repointed), 0o644); err != nil {
		t.Fatal(err)
	}
	// Step 2 of the guide, done by hand in the file manager.
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"),
		[]byte("motd=hi\nonline-mode=false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, dataDir, member
}

// M4. The unwire wrote server.properties online-mode BEFORE asking whether the
// forwarding branch was even ours, so the one owner we explicitly documented
// this configuration for — detach, then point the backend at an external
// Velocity following our own guide — had their hand-set online-mode=false
// overwritten with "true" on the very next start. Modern forwarding then
// refuses every player, and the file they edited says the opposite of what they
// typed.
//
// The argument for the old order was that BuildEnv hands itzg the stored
// property on this same start anyway, so writing it here only agrees with the
// container. That holds only when the property IS stored: with no stored value
// BuildEnv emits no ONLINE_MODE at all, itzg leaves the file alone, and this
// write is the only writer — putting a DEFAULT where the owner put a choice.
func TestDetachLeavesTheOwnersHandSetOnlineModeOnAnExternalProxyBackend(t *testing.T) {
	root, dataDir, member := externalProxyBackend(t)
	props := filepath.Join(dataDir, "server.properties")
	before := mustReadFile(t, props)

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	got := mustReadFile(t, props)
	if strings.Contains(got, "online-mode=true") {
		t.Fatalf("the owner's own online-mode is not ours to overwrite once the branch is not ours to cut:\n%s", got)
	}
	if got != before {
		t.Fatalf("server.properties must be left exactly as the owner wrote it:\nbefore:\n%s\nafter:\n%s", before, got)
	}
}

// The control: when the branch IS still ours, the owner's online-mode is
// restored exactly as before — moving the write must not turn the restore into
// a no-op, which would leave a backend with no forwarding section and
// online-mode=false, i.e. one that believes whoever shows up (design §3.3a).
func TestDetachStillRestoresOnlineModeWhenTheBranchIsOurs(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(path, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	member := store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "premium", Properties: map[string]string{"online-mode": "true"},
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	if got := mustReadFile(t, filepath.Join(dataDir, "server.properties")); !strings.Contains(got, "online-mode=false") {
		t.Fatalf("precondition: the attach render writes online-mode=false:\n%s", got)
	}
	paperRewrite(t, path)

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}
	if got := mustReadFile(t, filepath.Join(dataDir, "server.properties")); !strings.Contains(got, "online-mode=true") {
		t.Fatalf("the owner's pre-attach choice must come back:\n%s", got)
	}
}

// M5. The branch where we deliberately walk away from a working forwarding
// block is the one place in this whole path where doing nothing is the right
// answer AND indistinguishable from a bug. Silence is not read as success —
// that is this arc's own rule — so it says which server and which network it
// decided about.
func TestDetachSaysWhichServerItLeftAlone(t *testing.T) {
	root, dataDir, member := externalProxyBackend(t)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	line := logs.String()
	if !strings.Contains(line, "b1") {
		t.Fatalf("the log must name the server it left alone, got %q", line)
	}
	if !strings.Contains(line, "net-1") {
		t.Fatalf("the log must name the network the wiring belonged to, got %q", line)
	}
	if strings.Contains(line, "their-own-external-secret") {
		t.Fatalf("no secret, ours or theirs, may reach the log: %q", line)
	}
}
