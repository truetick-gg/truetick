package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// A member that LEAVES the network must lose its [servers] entry, and finding
// that entry cannot depend on the markers surviving.
//
// The render's structural anchor (layer 1, design spec §3.3b) knows only the
// CURRENT members, so once the markers are gone — which is the normal state,
// not the exotic one: Velocity opens velocity.toml as a CommentedFileConfig
// with autosave on, and its config migrations rewrite the file — a departed
// member's line sits outside every span the next render touches and stays
// there forever.
//
// The unwire path already solved this exact problem the right way: it reads
// the member names out of the receipt and cuts by isOwnedTOMLLine
// (cutOwnedServersEntries). The render has the same receipt available and was
// not reading it.
//
// The cost is not cosmetic. network_port is allocated per node and reused
// after a detach, so the stale line eventually points at a DIFFERENT backend
// on the same node — /server alpha stays in the proxy's command list for
// players and dials a server that is no longer part of this network. The
// forwarding secret won't match, so it is a kick with clean logs on both
// sides: the failure mode this whole arc exists to remove.
func TestProxyRenderDropsAMemberThatLeftAfterTheMarkersWereEaten(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	both := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "alpha", Port: 30001}, {Name: "beta", Port: 30002}},
		NetworkMembersComplete: true}
	if err := writeProxyNetworkConfig(both, dataDir); err != nil {
		t.Fatal(err)
	}

	// Velocity rewrites the file and our free-floating comments do not
	// survive (design spec §3.3b) — the same simulation the marker-loss
	// tests above use.
	rendered := mustReadFile(t, path)
	stripped := dropMarkerLine(t, rendered, networkConfigBeginMarker)
	stripped = dropMarkerLine(t, stripped, networkConfigEndMarker)
	if err := os.WriteFile(path, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}

	// alpha is detached; the next start of the proxy renders the remaining
	// member.
	onlyBeta := both
	onlyBeta.NetworkMembers = []store.NetworkMember{{Name: "beta", Port: 30002}}
	if err := writeProxyNetworkConfig(onlyBeta, dataDir); err != nil {
		t.Fatalf("render after a member left: %v", err)
	}

	got := mustReadFile(t, path)
	doc := decodeTOMLOrFail(t, got)
	servers, _ := doc["servers"].(map[string]any)
	if _, still := servers["alpha"]; still {
		t.Fatalf("alpha left the network — its [servers] entry must not survive the render:\n%s", got)
	}
	if !strings.Contains(got, `beta = "172.17.0.1:30002"`) {
		t.Fatalf("the remaining member must still be wired:\n%s", got)
	}
	// The stock entries the image ships are not ours to remove (design §3.3b).
	if _, ok := servers["lobby"]; !ok {
		t.Fatalf("foreign [servers] entries must be left alone:\n%s", got)
	}
}

// Same departure, but the markers DID survive: the span cut already covers it,
// so this is the control that the fix is about the marker-less path and has
// not changed the behaviour that worked.
func TestProxyRenderDropsAMemberThatLeftWithMarkersIntact(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	both := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "alpha", Port: 30001}, {Name: "beta", Port: 30002}},
		NetworkMembersComplete: true}
	if err := writeProxyNetworkConfig(both, dataDir); err != nil {
		t.Fatal(err)
	}
	onlyBeta := both
	onlyBeta.NetworkMembers = []store.NetworkMember{{Name: "beta", Port: 30002}}
	if err := writeProxyNetworkConfig(onlyBeta, dataDir); err != nil {
		t.Fatal(err)
	}
	got := mustReadFile(t, path)
	if strings.Contains(got, "alpha") {
		t.Fatalf("alpha must be gone with the markers intact too:\n%s", got)
	}
}

// The receipt is what carries the departed names across the marker loss, so it
// has to be updated to the CURRENT membership after each render — otherwise
// the sweep list grows forever and a name the owner later reuses for a fresh
// server would be cut as "departed".
func TestProxyRenderReceiptTracksTheCurrentMembership(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "proxy", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "alpha", Port: 30001}, {Name: "beta", Port: 30002}},
		NetworkMembersComplete: true}
	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatal(err)
	}
	srv.NetworkMembers = []store.NetworkMember{{Name: "beta", Port: 30002}}
	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatal(err)
	}
	receipt, ok := readNetworkWiringReceipt(dataDir)
	if !ok {
		t.Fatal("the render must leave a receipt")
	}
	if len(receipt.Members) != 1 || receipt.Members[0] != "beta" {
		t.Fatalf("receipt must record the members we just wrote, got %v", receipt.Members)
	}
}
