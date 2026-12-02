package api

import (
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// levelNameSvc is a Service over one server, s1 of account "a", whose stored
// properties are props.
func levelNameSvc(props map[string]string) (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "hibernated", Properties: props},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	return svc, fc
}

// B01 made serverprops.Validate refuse a path-like level-name, and
// SetServerProperties validated the whole incoming map, while the RPC still
// REPLACED the stored map (B08 made it a patch; read-modify-write clients still
// send the map back whole). A row stored before B01 with
// level-name=worlds/survival — a nested world folder, which Minecraft accepts —
// then refused EVERY settings save from a client that sends the map back
// whole (SDK, CLI, MCP, raw REST) until the owner changed the level-name
// (RV-ISO-1). Sending back the stored value is not setting it: the save goes
// through and the value stays.
func TestSetServerPropertiesKeepsAnUnchangedLegacyLevelName(t *testing.T) {
	svc, fc := levelNameSvc(map[string]string{"level-name": "worlds/survival", "gamemode": "survival"})

	_, err := svc.SetServerProperties(ownerCtx("a"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"level-name": "worlds/survival", "gamemode": "creative"},
	})
	if err != nil {
		t.Fatalf("saving gamemode next to the stored level-name was refused: %v", err)
	}
	if got := fc.m["s1"].Properties; got["gamemode"] != "creative" || got["level-name"] != "worlds/survival" {
		t.Fatalf("stored properties = %v, want gamemode=creative with level-name kept", got)
	}
}

// Writing a path-like level-name stays refused — B01's escape (level-name=".."
// and a world reset RemoveAll'd the data root) — whether it replaces a plain
// name, is the first one a server stores, or swaps one legacy path-like name
// for another. An empty level-name is refused as before. Nothing is written.
func TestSetServerPropertiesRefusesANewPathLikeLevelName(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stored map[string]string
		sent   string
	}{
		{"over a plain name", map[string]string{"level-name": "world"}, "../victim"},
		{"as the first one stored", nil, ".."},
		{"over another legacy name", map[string]string{"level-name": "worlds/survival"}, "worlds/other"},
		{"empty, over none", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := levelNameSvc(tc.stored)
			_, err := svc.SetServerProperties(ownerCtx("a"), &pb.SetServerPropertiesRequest{
				Id:         "s1",
				Properties: map[string]string{"level-name": tc.sent},
			})
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("level-name %q: want InvalidArgument, got %v", tc.sent, err)
			}
			if got := fc.m["s1"].Properties; !reflect.DeepEqual(got, tc.stored) {
				t.Fatalf("a refused save wrote %v (stored was %v)", got, tc.stored)
			}
		})
	}
}

// Keeping the stored level-name exempts that one value and nothing else: the
// rest of the map is validated as before.
func TestSetServerPropertiesStillValidatesTheRestNextToALegacyLevelName(t *testing.T) {
	stored := map[string]string{"level-name": "worlds/survival"}
	svc, fc := levelNameSvc(stored)
	_, err := svc.SetServerProperties(ownerCtx("a"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"level-name": "worlds/survival", "gamemode": "god"},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad gamemode next to the stored level-name: want InvalidArgument, got %v", err)
	}
	if got := fc.m["s1"].Properties; !reflect.DeepEqual(got, stored) {
		t.Fatalf("a refused save wrote %v", got)
	}
}

// Whether a level-name is accepted now depends on the stored one, so the
// answer must go to the server's own members only: a foreign caller gets the
// same NotFound whatever it sends, never an InvalidArgument that tells it
// which value another tenant has stored.
func TestSetServerPropertiesLevelNameAnswerIsOwnersOnly(t *testing.T) {
	stored := map[string]string{"level-name": "worlds/survival"}
	for _, sent := range []string{"worlds/survival", "worlds/other", "world"} {
		svc, fc := levelNameSvc(stored)
		_, err := svc.SetServerProperties(ownerCtx("someone-else"), &pb.SetServerPropertiesRequest{
			Id:         "s1",
			Properties: map[string]string{"level-name": sent},
		})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("foreign caller sending level-name %q: want NotFound, got %v", sent, err)
		}
		if got := fc.m["s1"].Properties; !reflect.DeepEqual(got, stored) {
			t.Fatalf("a foreign caller wrote %v", got)
		}
	}
}

// ResetServerWorld keeps refusing a stored path-like level-name (the delete
// cannot be confined to one folder), and its refusal has to lead somewhere:
// the Worlds tab lists only worlds at the top level of the server's files
// (and saves/), so a world in any other subfolder — the worlds/survival row —
// is not there to pick until its folder is moved up.
func TestResetServerWorldRefusalSaysHowToReachANestedWorld(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "hibernated", Properties: map[string]string{"level-name": "worlds/survival"}},
	}}
	rr := &resetWorldRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, rr)

	_, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
	if rr.resetWorldID != "" {
		t.Fatal("router ResetWorld was called for a path-like level-name")
	}
	msg := status.Convert(err).Message()
	for _, want := range []string{`"worlds/survival"`, "Set active", "top level of the server's files"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q should contain %q", msg, want)
		}
	}
}
