package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

func appCtx(userID string) context.Context {
	return metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-user-id", userID, "x-actor-kind", actorKindApp))
}

func myServersFixture() (*Service, *fakeMembers) {
	fc := &fakeCache{m: map[string]store.Server{
		"alpha":  {ID: "alpha", AccountID: "acc-u", Hostname: "alpha.truetick.gg", State: "running", Type: "PAPER", Version: "1.21.4", NodeID: "eu-1"},
		"bravo":  {ID: "bravo", AccountID: "acc-team", Hostname: "bravo.truetick.gg", State: "hibernated", NodeID: "na-1"},
		"charli": {ID: "charli", AccountID: "acc-scoped", Hostname: "charli.truetick.gg", State: "hibernated"},
		"delta":  {ID: "delta", AccountID: "acc-scoped", Hostname: "delta.truetick.gg", State: "running"},
		"echo":   {ID: "echo", AccountID: "acc-stranger", Hostname: "echo.truetick.gg", State: "running"},
		"golf":   {ID: "golf", AccountID: "acc-weird", Hostname: "golf.truetick.gg", State: "running"},
	}}
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-u":        {"u": "owner"},
			"acc-team":     {"u": "member"},
			"acc-scoped":   {"u": "limited"},
			"acc-stranger": {"other": "owner"},
			// Unknown role: not ranked by roleRank, so it must deny — the same
			// "unknown role denies" convention every other gate in this package
			// follows (see roleRank's own doc comment).
			"acc-weird": {"u": "auditor"},
		},
		serverScopes: map[string]map[string][]string{"acc-scoped": {"u": {"charli"}}},
	}
	fmet := &fakeMetrics{m: map[string]serverstats.Sample{
		"alpha": {TickLive: true, Players: 3},
		// Fresh sample but NOT live (e.g. a Vanilla/Fabric core with no tick
		// command) — exercises the "&& smp.TickLive" honesty gate, which a
		// bare "no sample at all" (ok=false) fixture cannot: Latest already
		// returns ok=false for a server with no entry at all, so removing the
		// TickLive check wouldn't be caught by that shape.
		"bravo": {TickLive: false, Players: 7},
	}}
	s := &Service{cache: fc, members: fm, metrics: fmet}
	return s, fm
}

func myServerIDs(list []*pb.MyServer) []string {
	out := []string{}
	for _, v := range list {
		out = append(out, v.Id)
	}
	return out
}

func TestListMyServersVisibility(t *testing.T) {
	s, _ := myServersFixture()
	r, err := s.ListMyServers(appCtx("u"), &pb.ListMyServersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := myServerIDs(r.My); len(got) != 1 || got[0] != "alpha" {
		t.Fatalf("my = %v", got)
	}
	if got := myServerIDs(r.Shared); len(got) != 2 || got[0] != "bravo" || got[1] != "charli" {
		t.Fatalf("shared = %v (limited must see only its scope [charli, not delta], stranger nothing, unknown role nothing)", got)
	}
	a := r.My[0]
	if a.Address != "alpha.truetick.gg:25565" || a.Role != "owner" || a.PlayersOnline == nil || *a.PlayersOnline != 3 {
		t.Fatalf("alpha = %+v", a)
	}
	if a.Region != "eu" {
		t.Fatalf("alpha.Region = %q, want %q (from NodeID eu-1)", a.Region, "eu")
	}
	if a.State != "running" || a.Type != "PAPER" || a.Version != "1.21.4" {
		t.Fatalf("alpha state/type/version pass-through = %+v", a)
	}
	bravo, charli := r.Shared[0], r.Shared[1]
	if bravo.Role != "member" {
		t.Fatalf("bravo.Role = %q, want %q", bravo.Role, "member")
	}
	if charli.Role != "limited" {
		t.Fatalf("charli.Role = %q, want %q", charli.Role, "limited")
	}
	if bravo.PlayersOnline != nil {
		t.Fatalf("bravo.PlayersOnline = %v, want nil (fresh sample but not TickLive)", *bravo.PlayersOnline)
	}
}

func TestListMyServersDropsRemovedMembership(t *testing.T) {
	s, fm := myServersFixture()
	delete(fm.roles["acc-team"], "u")
	r, err := s.ListMyServers(appCtx("u"), &pb.ListMyServersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range r.Shared {
		if v.Id == "bravo" {
			t.Fatal("removed member still sees the account's server")
		}
	}
}

func TestListMyServersRequiresUser(t *testing.T) {
	s, _ := myServersFixture()
	_, err := s.ListMyServers(context.Background(), &pb.ListMyServersRequest{})
	if err == nil {
		t.Fatal("no user → must fail")
	}
	if code := status.Code(err); code != codes.PermissionDenied {
		t.Fatalf("code = %v, want %v", code, codes.PermissionDenied)
	}
}

// TestMyServerCarriesNoOwnerIdentity: accounts.name is the owner's signup
// email, so MyServer must carry nothing about the owning account — a launcher
// would otherwise collect the email of every owner who invited the player
// (ADR-0084 final review, C1). Checked both on the schema (no such field can
// come back) and on a live response built from memberships whose names ARE
// emails.
func TestMyServerCarriesNoOwnerIdentity(t *testing.T) {
	fields := (&pb.MyServer{}).ProtoReflect().Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		name := string(fields.Get(i).Name())
		for _, bad := range []string{"account", "owner", "email"} {
			if strings.Contains(name, bad) {
				t.Errorf("MyServer.%s names the owning account (%q)", name, bad)
			}
		}
	}
	s, _ := myServersFixture()
	r, err := s.ListMyServers(appCtx("u"), &pb.ListMyServersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := protojson.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "@") {
		t.Fatalf("ListMyServers response carries an email-like value: %s", raw)
	}
}

// TestListMyServersPrivateNetworkBackendHasNoAddress: a network member with
// PublicJoinDisabled is not joinable by its hostname (registry.Resolve answers
// it like a missing server), so handing its hostname out as "address" would be
// a lie — address is empty and players join through the network's proxy.
func TestListMyServersPrivateNetworkBackendHasNoAddress(t *testing.T) {
	s, _ := myServersFixture()
	fc := s.cache.(*fakeCache)
	fc.m["hotel"] = store.Server{ID: "hotel", AccountID: "acc-u", Hostname: "hotel.truetick.gg", State: "running", PublicJoinDisabled: true}
	r, err := s.ListMyServers(appCtx("u"), &pb.ListMyServersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*pb.MyServer{}
	for _, v := range r.My {
		byID[v.Id] = v
	}
	if h := byID["hotel"]; h == nil || h.Address != "" {
		t.Fatalf("private backend hotel = %+v, want present with empty address", h)
	}
	if a := byID["alpha"]; a == nil || a.Address != "alpha.truetick.gg:25565" {
		t.Fatalf("public server alpha = %+v, want its hostname address", a)
	}
}
