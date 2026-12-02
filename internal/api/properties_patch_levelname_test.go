package api

import (
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// Two changes to SetServerProperties meet on level-name. RV-ISO-1 exempts a
// level-name sent back exactly as stored from validation, so a row stored
// before B01 refused path-like names (worlds/survival, a nested world folder)
// stays saveable. B08 made the RPC a patch: a key the request leaves out keeps
// its stored value. Together, a legacy row takes a patch that never mentions
// level-name and keeps it untouched — the value is not re-validated, not
// dropped — while a patch that SETS a different path-like level-name, or clears
// it, is refused and writes nothing.

func TestSetServerPropertiesPatchLeavesALegacyLevelNameItDoesNotMention(t *testing.T) {
	svc, fc := levelNameSvc(map[string]string{"level-name": "worlds/survival", "gamemode": "survival", "pvp": "false"})

	if _, err := svc.SetServerProperties(ownerCtx("a"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"gamemode": "creative"},
	}); err != nil {
		t.Fatalf("a patch that leaves the legacy level-name out was refused: %v", err)
	}
	want := map[string]string{"level-name": "worlds/survival", "gamemode": "creative", "pvp": "false"}
	if got := fc.m["s1"].Properties; !reflect.DeepEqual(got, want) {
		t.Fatalf("stored properties = %v, want %v — gamemode set, level-name and pvp untouched", got, want)
	}
}

func TestSetServerPropertiesPatchRefusesANewPathLikeLevelNameOnALegacyRow(t *testing.T) {
	for _, sent := range []string{"worlds/other", "../victim", "..", `worlds\survival`, ""} {
		svc, fc := levelNameSvc(map[string]string{"level-name": "worlds/survival", "pvp": "false"})
		_, err := svc.SetServerProperties(ownerCtx("a"), &pb.SetServerPropertiesRequest{
			Id:         "s1",
			Properties: map[string]string{"level-name": sent, "pvp": "true"},
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("level-name %q over the stored worlds/survival: want InvalidArgument, got %v", sent, err)
		}
		want := map[string]string{"level-name": "worlds/survival", "pvp": "false"}
		if got := fc.m["s1"].Properties; !reflect.DeepEqual(got, want) {
			t.Fatalf("a refused patch (level-name %q) wrote %v, want %v", sent, got, want)
		}
	}
}
