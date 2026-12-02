package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/players"
	"mchost/internal/store"
)

// networksPlayersSvc is newNetworksTestService with a router whose file writes
// a test can see — the sleeping-backend path in players.go, which is the one
// that computes a UUID itself instead of handing the name to RCON.
func networksPlayersSvc(t *testing.T) (*Service, *fakeCache, *fakeNetworks, *[]byte) {
	t.Helper()
	svc, fc, fn := newNetworksTestService()
	// Every test here pins the resolver at a local stub. Two reasons: no test
	// may depend on api.mojang.com being reachable, and an offline-mode case
	// asserting "no lookup happened" needs a lookup it can observe. Left at the
	// real Resolver, the offline case below silently reached Mojang and came
	// back with the genuine premium UUID — which is the defect, not the test.
	svc.resolver = &players.Resolver{HTTP: http.DefaultClient, BaseURL: mustNotBeAsked(t)}
	var wrote []byte
	fr := &playersRouter{}
	fr.readFile = func(context.Context, string, string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, _ string, content []byte) error {
		wrote = content
		return nil
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on a sleeping server (cmd=%q)", cmd)
		return "", nil
	}
	svc.router = fr
	return svc, fc, fn, &wrote
}

// mustNotBeAsked is a Mojang stand-in that fails the test if it is called at
// all — the observable form of "this resolution must be offline".
func mustNotBeAsked(t *testing.T) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("no Mojang lookup may happen here, got %s", r.URL.Path)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// attachedBackend seeds a PAPER backend attached to a fresh network in `mode`.
func attachedBackend(t *testing.T, svc *Service, fc *fakeCache, fn *fakeNetworks, mode string) {
	t.Helper()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", State: "hibernated"}
	if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); err != nil {
		t.Fatalf("AttachServer: %v", err)
	}
	if _, err := svc.SetNetworkAuthMode(ownerCtx("acc-A"), &pb.SetNetworkAuthModeRequest{NetworkId: net.ID, Mode: mode}); err != nil {
		t.Fatalf("SetNetworkAuthMode(%s): %v", mode, err)
	}
	// The file path (not RCON) is the one that resolves a UUID itself, so keep
	// the backend asleep explicitly rather than by assumption.
	b := fc.m["backend-a"]
	b.State = "hibernated"
	fc.m["backend-a"] = b
}

// The whole point of this arc is that a network member's server.properties
// online-mode is OURS, not the owner's: the render writes false in both auth
// modes because the proxy is what authenticates (design §5). players.go kept
// reading that same key as if it still answered "how does this server
// authenticate", and used the answer to choose between a Mojang lookup and an
// offline (name-derived) UUID.
//
// Which UUID actually arrives at a backend is decided by the NETWORK's mode, so
// a whitelist/op/ban entry written for a sleeping member landed under a UUID
// the player will never present. The owner sees "you are not whitelisted" for a
// correct username, with nothing in any log to explain it.
//
// One server, both network modes, same call — the instrument the brief asked
// for. The offline half needs no Mojang at all (OfflineUUID is derived from the
// name); the premium half is pinned against a stub standing in for
// api.mojang.com.
func TestSleepingMemberOfAnOfflineNetworkGetsTheOfflineUUID(t *testing.T) {
	svc, fc, fn, wrote := networksPlayersSvc(t)
	attachedBackend(t, svc, fc, fn, "offline")
	// The owner's own stored choice is the opposite of the network's, and it is
	// the value the old predicate read.
	b := fc.m["backend-a"]
	b.Properties = map[string]string{"online-mode": "true"}
	fc.m["backend-a"] = b

	if _, err := svc.SetWhitelistEntry(ownerCtx("acc-A"), &pb.SetWhitelistEntryRequest{Id: "backend-a", Name: "Notch", Allowed: true}); err != nil {
		t.Fatalf("SetWhitelistEntry: %v", err)
	}
	want := players.OfflineUUID("Notch")
	if !strings.Contains(string(*wrote), want) {
		t.Fatalf("offline network: whitelist.json must carry the offline UUID %s, got:\n%s", want, *wrote)
	}
}

func TestSleepingMemberOfAPremiumNetworkGetsTheMojangUUID(t *testing.T) {
	svc, fc, fn, wrote := networksPlayersSvc(t)
	attachedBackend(t, svc, fc, fn, "premium")
	// The owner's stored choice is again the opposite of the network's. On a
	// member it is also the key the pre-start render overwrites with false,
	// which is precisely why reading it here was a second source of truth.
	b := fc.m["backend-a"]
	b.Properties = map[string]string{"online-mode": "false"}
	fc.m["backend-a"] = b

	var asked string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"069a79f444e94726a5befca90e38aaf5","name":"Notch"}`))
	}))
	defer ts.Close()
	svc.resolver = &players.Resolver{HTTP: ts.Client(), BaseURL: ts.URL}

	if _, err := svc.SetWhitelistEntry(ownerCtx("acc-A"), &pb.SetWhitelistEntryRequest{Id: "backend-a", Name: "Notch", Allowed: true}); err != nil {
		t.Fatalf("SetWhitelistEntry: %v", err)
	}
	if !strings.Contains(asked, "/users/profiles/minecraft/Notch") {
		t.Fatalf("premium network: the Mojang profile lookup must happen, got path %q", asked)
	}
	if !strings.Contains(string(*wrote), "069a79f4-44e9-4726-a5be-fca90e38aaf5") {
		t.Fatalf("premium network: whitelist.json must carry the Mojang UUID, got:\n%s", *wrote)
	}
	if strings.Contains(string(*wrote), players.OfflineUUID("Notch")) {
		t.Fatalf("premium network: the offline UUID must not appear:\n%s", *wrote)
	}
}

// Ops and bans resolve a UUID through the same helper, and a wrong UUID there
// is a ban that does not ban.
func TestSleepingMemberOpEntryFollowsTheNetworkMode(t *testing.T) {
	svc, fc, fn, wrote := networksPlayersSvc(t)
	attachedBackend(t, svc, fc, fn, "offline")
	b := fc.m["backend-a"]
	b.Properties = map[string]string{"online-mode": "true"}
	fc.m["backend-a"] = b

	if _, err := svc.SetOpEntry(ownerCtx("acc-A"), &pb.SetOpEntryRequest{Id: "backend-a", Name: "Notch", Op: true}); err != nil {
		t.Fatalf("SetOpEntry: %v", err)
	}
	if !strings.Contains(string(*wrote), players.OfflineUUID("Notch")) {
		t.Fatalf("ops.json must follow the network's mode too:\n%s", *wrote)
	}
}

// A server in no network keeps reading its own property — that IS the owner's
// setting there, and this test is the boundary of the change.
func TestNonMemberStillFollowsItsOwnOnlineModeProperty(t *testing.T) {
	svc, fc, _, wrote := networksPlayersSvc(t)
	fc.m["solo"] = store.Server{ID: "solo", AccountID: "acc-A", State: "hibernated",
		Properties: map[string]string{"online-mode": "false"}}

	if _, err := svc.SetWhitelistEntry(ownerCtx("acc-A"), &pb.SetWhitelistEntryRequest{Id: "solo", Name: "Notch", Allowed: true}); err != nil {
		t.Fatalf("SetWhitelistEntry: %v", err)
	}
	if !strings.Contains(string(*wrote), players.OfflineUUID("Notch")) {
		t.Fatalf("a non-member must still follow its own property:\n%s", *wrote)
	}
}

// If the network's mode cannot be established, we refuse rather than fall back
// to the property: the fallback is exactly the wrong answer this finding is
// about, and a silent wrong UUID costs the owner a support ticket with no
// evidence in any log. The real column is NOT NULL DEFAULT 'premium' with a
// CHECK (migration 0067), so reaching this state means something upstream is
// wrong — never that the owner chose it.
func TestMemberWithAnUnreadableNetworkModeRefusesInsteadOfGuessing(t *testing.T) {
	svc, fc, fn, _ := networksPlayersSvc(t)
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", State: "hibernated"}
	if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); err != nil {
		t.Fatalf("AttachServer: %v", err)
	}
	// The fake's CreateNetwork leaves auth_mode empty, which stands in for "we
	// could not establish the mode" rather than for a legal value.
	_, err := svc.SetWhitelistEntry(ownerCtx("acc-A"), &pb.SetWhitelistEntryRequest{Id: "backend-a", Name: "Notch", Allowed: true})
	if err == nil {
		t.Fatal("an unresolvable network auth mode must refuse, not resolve a UUID from the owner's own property")
	}
	if st, _ := status.FromError(err); !strings.Contains(strings.ToLower(st.Message()), "authentication mode") {
		t.Fatalf("the refusal must name what it could not establish, got %q", st.Message())
	}
}
