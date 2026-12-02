package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// paperRewrite is what Paper does to config/paper-global.yml on every load:
// it re-serialises the file from its own object graph, so OUR comments are
// gone while the keys we wrote stay. Measured on DEV 2026-08-18 —
// `grep -c mchost-managed config/paper-global.yml` returned 0 while
// proxies.velocity still carried enabled/online-mode/secret exactly as
// rendered. (The stock header comments survive, which is why an earlier
// measurement on a live server looked confirming: it was reading somebody
// else's comments.)
func paperRewrite(t *testing.T, path string) {
	t.Helper()
	content := mustReadFile(t, path)
	content = dropMarkerLine(t, content, networkConfigBeginMarker)
	content = dropMarkerLine(t, content, networkConfigEndMarker)
	if strings.Contains(content, "mchost-managed") {
		t.Fatalf("precondition: the simulated Paper rewrite left a marker behind:\n%s", content)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// THE blocker of the first live QA on DEV: a detach that changes nothing.
//
// The unwire recognised its own block only by the marker pair, and by the time
// any detach happens Paper has long since eaten both. The RPC returned success,
// the panel showed the server out of the network — and the backend kept
// enabled:true with a secret belonging to a proxy that no longer routes to it,
// plus online-mode=false. It accepts no direct join and authenticates nobody.
//
// Ownership therefore cannot rest on the markers. It rests on the receipt the
// wiring render leaves next to the files it wrote, which no foreign serialiser
// can drop, and the block itself is located structurally — the same velocity:
// branch inside proxies: the render replaces.
func TestDetachUnwiresABackendWhosePaperRewriteAteTheMarkers(t *testing.T) {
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
	paperRewrite(t, path)
	if wired := mustReadFile(t, path); !strings.Contains(wired, "s3cret") {
		t.Fatalf("precondition: the rewrite must keep the block's KEYS, only lose our comments:\n%s", wired)
	}

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	got := mustReadFile(t, path)
	if strings.Contains(got, "s3cret") {
		t.Fatalf("the detached backend still carries the forwarding secret of a proxy that no longer routes to it:\n%s", got)
	}
	if strings.Contains(got, "velocity:") {
		t.Fatalf("the managed velocity: branch survived the detach:\n%s", got)
	}
	// The neighbours in the same section were never ours — including
	// proxy-protocol, which our own itzg patch sets (ADR-0023).
	for _, keep := range []string{"proxies:", "bungee-cord:", "proxy-protocol: true", "scoreboards:"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("the cut took %q with it:\n%s", keep, got)
		}
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if !strings.Contains(props, "online-mode=true") {
		t.Fatalf("a backend out of every network must authenticate its own players again:\n%s", props)
	}
}

// The other half of the same rule, and the reason ownership cannot simply BE
// the structural anchor: Paper seeds proxies.velocity on EVERY backend it ever
// writes the file for (enabled:false, online-mode:true, an empty secret — see
// testdata/paper-global-live.yml, taken from a live server), and we publish a
// guide telling owners to fill exactly that branch in by hand when their proxy
// runs somewhere we don't control (web/content/guides/external-velocity-proxy.md:
// enabled:true + the EXTERNAL proxy's secret + online-mode=false).
//
// Such a server has NetworkID == "", so it takes the unwire path on every
// single start. Treating any velocity: branch as ours would wipe a documented,
// shipped configuration on every restart — a worse defect than the one this
// fix closes. The receipt is what tells the two apart: we never wired this
// server, so we have nothing to take back.
func TestDetachTouchesNothingOnAnExternalProxyBackendWeNeverWired(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	before := strings.Replace(string(liveFixture(t)),
		"  velocity:\n    enabled: false\n    online-mode: true\n    secret: ''\n",
		"  velocity:\n    enabled: true\n    online-mode: true\n    secret: their-own-external-secret\n", 1)
	if !strings.Contains(before, "their-own-external-secret") {
		t.Fatal("precondition: the fixture's own velocity branch was not where this test expected it")
	}
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	propsPath := filepath.Join(dataDir, "server.properties")
	propsBefore := "online-mode=false\n"
	if err := os.WriteFile(propsPath, []byte(propsBefore), 0o644); err != nil {
		t.Fatal(err)
	}
	yamlMod, propsMod := mustModTime(t, path), mustModTime(t, propsPath)

	solo := store.Server{ID: "b1", Type: "PAPER", Properties: map[string]string{"online-mode": "true"}}
	if err := writeBackendNetworkConfig(solo, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	if got := mustReadFile(t, path); got != before {
		t.Fatalf("an owner's own external-proxy wiring is not ours to remove:\n%s", got)
	}
	if got := mustReadFile(t, propsPath); got != propsBefore {
		t.Fatalf("online-mode on a server we never wired is the owner's own setting:\n%s", got)
	}
	if mustModTime(t, path) != yamlMod || mustModTime(t, propsPath) != propsMod {
		t.Fatal("no-op render must not rewrite either file")
	}
}

// A branch that is no longer the one we wrote is no longer ours either: an
// owner who leaves a network and re-points the same backend at an external
// proxy of their own (the guide above) replaces our secret with theirs. The
// receipt records a fingerprint of the secret we wrote precisely so this case
// ends as a no-op instead of a one-time trample — and the receipt goes away, so
// the question is not asked again.
func TestDetachLeavesABranchTheOwnerRepointedAtTheirOwnProxy(t *testing.T) {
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
	paperRewrite(t, path)
	repointed := strings.Replace(mustReadFile(t, path), `"s3cret"`, "their-own-external-secret", 1)
	repointed = strings.Replace(repointed, "s3cret", "their-own-external-secret", 1)
	if strings.Contains(repointed, "s3cret") {
		t.Fatalf("precondition: our secret should be gone from the re-pointed file:\n%s", repointed)
	}
	if err := os.WriteFile(path, []byte(repointed), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	if got := mustReadFile(t, path); got != repointed {
		t.Fatalf("the branch the owner re-pointed at their own proxy is not ours to cut:\n%s", got)
	}
	// And the question is settled for good: a second start finds no receipt and
	// does nothing at all.
	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("second detach render: %v", err)
	}
	if got := mustReadFile(t, path); got != repointed {
		t.Fatalf("second pass changed the file:\n%s", got)
	}
}

// The proxy half of the same class. QA saw the proxy side behave correctly, but
// what it exercised was the RENDER with a member removed from the list (whose
// anchor is already structural — the member's own name), not
// unwireProxyNetworkConfig, which runs only when the PROXY itself leaves every
// network (a network delete cascades network_id off its proxies too). That path
// was marker-gated exactly like the backend's, and its markers survive only for
// as long as Velocity leaves the file alone: night-config's autosave and the
// ConfigurationMigration that fires on a config-version bump both rewrite it,
// and the code's own comments say so.
func TestDetachedProxyLosesItsBlockAfterAConfigMigrationAteTheMarkers(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	proxy := store.Server{
		ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "offline",
		NetworkMembers:         []store.NetworkMember{{Name: "b1", Port: 30001}},
		NetworkMembersComplete: true,
	}
	if err := writeProxyNetworkConfig(proxy, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	// A config-version migration rewrites the file and drops the comments it
	// does not own — our marker pair included.
	migrated := dropMarkerLine(t, mustReadFile(t, path), networkConfigBeginMarker)
	migrated = dropMarkerLine(t, migrated, networkConfigEndMarker)
	if err := os.WriteFile(path, []byte(migrated), 0o644); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(migrated, `b1 = "172.17.0.1:30001"`) {
		t.Fatalf("precondition: the migration must keep the entries, only lose our comments:\n%s", migrated)
	}

	if err := writeProxyNetworkConfig(detachedFrom(proxy), dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	got := mustReadFile(t, path)
	decodeTOMLOrFail(t, got)
	if strings.Contains(got, `b1 = "172.17.0.1:30001"`) {
		t.Fatalf("the detached proxy still routes to a backend it no longer serves:\n%s", got)
	}
	if strings.Contains(got, "try = ") {
		t.Fatalf("try listed members of a network this proxy has left:\n%s", got)
	}
	if !strings.Contains(got, "online-mode = true") || !strings.Contains(got, `player-info-forwarding-mode = "none"`) {
		t.Fatalf("the two root scalars must go back to Velocity's own defaults:\n%s", got)
	}
	for _, stock := range []string{"lobby", "factions", "minigames"} {
		if !strings.Contains(got, stock+" =") {
			t.Fatalf("stock entry %q was not ours to remove:\n%s", stock, got)
		}
	}
}

// Backward compatibility, and the reason a surviving marker still counts as
// proof: a server wired by the build that shipped before the receipt existed
// carries markers and no receipt. Its detach has to work on the first try, not
// only after a start that would have written a receipt.
func TestDetachUnwiresAServerWiredBeforeReceiptsExisted(t *testing.T) {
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
	// Roll the world back to the previous build: the markers are in the file,
	// the receipt was never written.
	if err := os.Remove(filepath.Join(dataDir, networkWiringReceiptName)); err != nil {
		t.Fatalf("precondition: the wiring render must have left a receipt to remove: %v", err)
	}

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}
	if got := mustReadFile(t, path); strings.Contains(got, "s3cret") || strings.Contains(got, "velocity:") {
		t.Fatalf("a marker-carrying block from the previous build was left in place:\n%s", got)
	}
}

// The receipt is bookkeeping, not litter: once the wiring it describes is off
// the disk it goes too, so the next start asks nothing and writes nothing.
func TestUnwireRemovesItsOwnReceipt(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	if err := os.WriteFile(filepath.Join(dataDir, "config", "paper-global.yml"), liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	member := store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "offline", Properties: map[string]string{"online-mode": "true"},
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	receipt, wired := readNetworkWiringReceipt(dataDir)
	if !wired {
		t.Fatal("the wiring render left no receipt — nothing would prove the wiring was ours at detach time")
	}
	if receipt.NetworkID != "net-1" || receipt.ProxyID != "px-eu" || receipt.SecretSHA256 == "" {
		t.Fatalf("the receipt must record what was wired and a fingerprint of the secret: %+v", receipt)
	}
	if receipt.SecretSHA256 == secretFingerprint([]byte("")) {
		t.Fatal("the fingerprint is of the empty string — the secret never reached the receipt")
	}
	// M8. The receipt carries a FINGERPRINT and not the secret for one reason:
	// this file lives in the owner's data dir — listed in the file manager,
	// copied into every backup, opened in any support session. Asserted on the
	// raw bytes rather than on the struct, because the thing to prevent is a
	// future field quietly carrying the credential back in.
	raw := mustReadFile(t, filepath.Join(dataDir, networkWiringReceiptName))
	if strings.Contains(raw, "s3cret") {
		t.Fatalf("the receipt must never carry the forwarding secret itself:\n%s", raw)
	}
	// M6. The note is read by whoever finds the file, so it may not promise a
	// removal that happens at a different time than it says. The unwire runs on
	// the pre-start step, so a sleeping metered server keeps its receipt until
	// something wakes it — days, or never.
	if strings.Contains(raw, "removed when it leaves") {
		t.Fatalf("the note claims removal at leave time; removal happens on the next start after leaving:\n%s", raw)
	}
	if !strings.Contains(raw, "next time the server starts") {
		t.Fatalf("the note must say when the removal actually happens:\n%s", raw)
	}

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}
	if _, wired := readNetworkWiringReceipt(dataDir); wired {
		t.Fatal("the receipt outlived the wiring it recorded")
	}
}
