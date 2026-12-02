// Оракулы этого файла были РАЗВЁРНУТЫ первым живым QA на DEV, а не подогнаны:
// до него здесь утверждалось, что привязка к сети ЗАПИСЫВАЕТ online-mode=false в
// строку сервера. QA показало цену такого ответа — затирался собственный выбор
// владельца, и отвязка «возвращала» уже испорченное значение. Решение заменено:
// строка хранит выбор владельца, а честность обеспечивается проекцией
// эффективного значения в ответах API (спека §5, поправка 2026-08-19).
//
// Снятые утверждения намеренно не удалены молча: каждое заменено записью о том,
// что оно проверяло и почему перестало быть верным, — см. ниже по файлу.

package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// A network member's online-mode is the NETWORK's setting, not the server's
// (design §5): the pre-start render writes false into server.properties and
// BuildEnv forces ONLINE_MODE=false, in both auth modes. The panel greys the
// toggle out and says so — but the panel is one caller of this RPC. The public
// API, the CLI and the MCP server all reach SetServerProperties directly, and
// nothing there stopped a member from claiming online-mode=true.
//
// This test used to assert that the RPC COERCED the stored value to false. The
// first live QA on DEV falsified that design from the other end (finding 3): a
// stored false is not "the truth", it is our value overwriting the owner's, and
// the detach path had nothing left to restore — a server that joined a network
// with online-mode=true came back out of it authenticating nobody. The rule is
// now split in two, and both halves are asserted here: what the API ANSWERS is
// the effective false, and what it STORES is whatever the owner had.
func TestSetServerPropertiesAnswersWithTheNetworksOnlineModeForAMember(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}
	if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); err != nil {
		t.Fatalf("AttachServer: %v", err)
	}

	got, err := svc.SetServerProperties(ownerCtx("acc-A"), &pb.SetServerPropertiesRequest{
		Id:         "backend-a",
		Properties: map[string]string{"difficulty": "hard", "online-mode": "true"},
	})
	if err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}
	if got.Properties["online-mode"] != "false" {
		t.Fatalf("returned online-mode = %q, want false — the network owns this setting and the answer must say what the server does", got.Properties["online-mode"])
	}
	if v, ok := fc.m["backend-a"].Properties["online-mode"]; ok {
		t.Fatalf("stored online-mode = %q, want it left absent — this owner never chose one, and the write is not the caller's to make while the network owns the key", v)
	}
	if fc.m["backend-a"].Properties["difficulty"] != "hard" {
		t.Fatal("the rest of the map must go through untouched — the network owns one key, not the call")
	}
}

// A client that simply omits the key (the panel does exactly this for a member,
// since it renders the toggle disabled and sends only changed fields) leaves a
// row that never had an online-mode with none at all — and "unset" reads as the
// vanilla default true. That was the argument for filling the key in with false; it was
// answered in the wrong layer. Filling it in wrote our value over the owner's
// (finding 3). The projection answers it in the layer that reports: absent in
// the row, false in every answer.
func TestSetServerPropertiesAnswersFalseForAMemberThatOmitsOnlineMode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}
	if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); err != nil {
		t.Fatalf("AttachServer: %v", err)
	}

	got, err := svc.SetServerProperties(ownerCtx("acc-A"), &pb.SetServerPropertiesRequest{
		Id:         "backend-a",
		Properties: map[string]string{"pvp": "false"},
	})
	if err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}
	if got.Properties["online-mode"] != "false" {
		t.Fatalf("returned online-mode = %q, want false — an absent key would otherwise read as the vanilla default true", got.Properties["online-mode"])
	}
	if v, ok := fc.m["backend-a"].Properties["online-mode"]; ok {
		t.Fatalf("stored online-mode = %q, want it to stay absent", v)
	}
}

// The rule is scoped to the types whose render actually writes the forwarding
// block. For a member the backend render REFUSES (VANILLA, FABRIC, …) storing
// OR reporting false would be the dangerous direction, not the honest one:
// BuildEnv would hand itzg ONLINE_MODE=false from the stored property, and a
// backend with online-mode off and no forwarding section believes whoever
// shows up (design §3.3a). That server's own start is refused as soon as the
// network's auth mode is sourced — but the window before that is exactly where
// this would land it.
//
// The fixture is seeded with NetworkID already set directly (network-config-
// ownership N3 fix), rather than by calling AttachServer with type FABRIC:
// AttachServer itself now refuses that attach outright (see
// TestAttachServerRejectsIneligibleBackendType, networks_test.go). This
// ineligible-type-while-a-member state is still reachable in production
// though — UpdateServerVersion can change an already-attached PAPER member's
// type to FABRIC without going through AttachServer's gate (no equivalent
// guard exists there; flagged, not fixed, as an N3 side finding) — so
// SetServerProperties still needs to leave online-mode alone for it.
func TestSetServerPropertiesLeavesOnlineModeAloneForAnIneligibleMemberType(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-fabric"] = store.Server{ID: "backend-fabric", AccountID: "acc-A", Type: "FABRIC", NodeID: "na-1", NetworkID: net.ID}

	if _, err := svc.SetServerProperties(ownerCtx("acc-A"), &pb.SetServerPropertiesRequest{
		Id:         "backend-fabric",
		Properties: map[string]string{"online-mode": "true"},
	}); err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}
	if fc.m["backend-fabric"].Properties["online-mode"] != "true" {
		t.Fatalf("stored online-mode = %q, want the owner's own true — nothing writes a forwarding block for this type, so false here would leave it trusting anyone", fc.m["backend-fabric"].Properties["online-mode"])
	}
}

// A server in no network keeps its own setting, unconditionally. This is the
// control that keeps the coercion from becoming "we always know better".
func TestSetServerPropertiesLeavesOnlineModeAloneOutsideANetwork(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["solo"] = store.Server{ID: "solo", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}

	if _, err := svc.SetServerProperties(ownerCtx("acc-A"), &pb.SetServerPropertiesRequest{
		Id:         "solo",
		Properties: map[string]string{"online-mode": "true"},
	}); err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}
	if fc.m["solo"].Properties["online-mode"] != "true" {
		t.Fatalf("stored online-mode = %q, want the owner's own true", fc.m["solo"].Properties["online-mode"])
	}
}

// TestAttachServerCoercesTheOnlineModeStoredBeforeJoining used to live here. It
// asserted that AttachServer WROTE online-mode=false into the row, on the
// argument that a row saying true while the server runs false is a lie the owner
// never has a reason to correct (the toggle is greyed out from that moment on).
//
// The first live QA on DEV showed the cost of answering it that way (finding 3):
// the value we overwrote was the owner's own, so "restore the owner's value" on
// detach restored ours, and a server that joined a network with online-mode=true
// left it authenticating nobody. The claim is now kept honest by projecting the
// effective value in every API answer instead of by destroying the stored one —
// asserted in networkonlinemodeowner_test.go
// (TestAttachServerKeepsTheOwnersStoredOnlineModeAndReportsTheEffectiveOne),
// together with the write side that keeps a read-modify-write from persisting
// the projection.

// TestAttachServerNeverReachesOnlineModeCoercionForAnIneligibleType used to
// cover "same scope rule on the attach side: a type whose render refuses must
// not be handed a stored false" by attaching a FABRIC backend successfully
// and checking coerceNetworkOnlineMode left its online-mode alone. Network-
// config-ownership N3 (spec §3.3a, "Поправка спеки 2026-08-17") moved that
// same refusal to attach TIME: AttachServer now rejects an ineligible type
// outright (provision.NetworkBackendEligible, see
// TestAttachServerRejectsIneligibleBackendType in networks_test.go), before
// ever reaching the coercion step below it in the function body. So the
// scenario this test name described can no longer happen via AttachServer at
// all — asserted here directly: the call fails, and the stored online-mode is
// untouched (not coerced, not left "true" by a coercion step that ran and
// chose not to act — it never ran).
func TestAttachServerNeverReachesOnlineModeCoercionForAnIneligibleType(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-fabric"] = store.Server{
		ID: "backend-fabric", AccountID: "acc-A", Type: "FABRIC", NodeID: "na-1",
		Properties: map[string]string{"online-mode": "true"},
	}

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-fabric"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("attach a FABRIC backend: want FailedPrecondition, got %v", err)
	}
	if got := fc.m["backend-fabric"].Properties["online-mode"]; got != "true" {
		t.Fatalf("stored online-mode = %q, want the owner's own true (untouched)", got)
	}
	if fc.m["backend-fabric"].NetworkID != "" {
		t.Fatalf("backend-fabric got a NetworkID despite the guard: %+v", fc.m["backend-fabric"])
	}
}

// M9 sentinel. internal/api's networkProjectsOnlineMode and internal/provision's
// networkOwnsOnlineMode answer two different questions and carried ONE name,
// which reads as "the same rule, copied" and hides the single condition that
// separates them: provision also demands a sourced NetworkAuthMode, because it
// gates a WRITE next to a managed block the render leaves untouched while the
// mode is unknown. This one gates a projection on READ and must still hold
// there — a member's stored online-mode is not what the server runs with in
// either case, so flickering back to it while the mode resolves would be a lie
// for the duration.
//
// Pinned from both sides (see provision's TestRenderOwnershipStopsShortOfAn
// UnsourcedAuthMode) so that unifying them fails here rather than quietly
// re-merging two rules that must differ.
func TestProjectionHoldsForAMemberWhoseAuthModeIsNotSourcedYet(t *testing.T) {
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", NetworkAuthMode: ""}
	if !networkProjectsOnlineMode(srv) {
		t.Fatal("the read projection must hold with no auth mode sourced — the row's own value is not what this server runs with either way")
	}
	if got := effectiveProperties(srv)["online-mode"]; got != "false" {
		t.Fatalf("effective online-mode = %q, want false", got)
	}
}
