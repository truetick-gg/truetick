package serverprops

import (
	"reflect"
	"strings"
	"testing"
)

// SetServerProperties is a partial update: a key with a value sets it, a key
// with "" clears it, a key left out keeps what is stored. ValidatePatch is the
// check for that shape; Validate stays the check for a full map.

func TestValidatePatchAcceptsEmptyValueAsClear(t *testing.T) {
	if err := ValidatePatch(map[string]string{"pvp": "", "difficulty": "hard"}); err != nil {
		t.Fatalf("ValidatePatch(pvp=\"\") = %v, want nil — \"\" clears the key", err)
	}
}

// Clearing level-name only stops the platform setting LEVEL; itzg leaves
// server.properties alone, so the server keeps loading the same world while
// the API falls back to "world" — and the Worlds tab then offers to delete the
// world the server is running on. Switching worlds is SetActiveWorld's job.
// Before patches existed "" was refused for every key, so no caller loses this.
func TestValidatePatchRefusesClearingLevelName(t *testing.T) {
	err := ValidatePatch(map[string]string{"level-name": ""})
	if err == nil {
		t.Fatal("ValidatePatch(level-name=\"\") = nil, want error — clearing it makes the API disagree with the world the server loads")
	}
	if !strings.Contains(err.Error(), "SetActiveWorld") {
		t.Fatalf("error %q should point at SetActiveWorld, the way to switch worlds", err)
	}
	if err := ValidatePatch(map[string]string{"level-name": "smp"}); err != nil {
		t.Fatalf("ValidatePatch(level-name=smp) = %v, want nil — setting it is unchanged", err)
	}
}

func TestValidatePatchRejectsUnknownKeyEvenWhenEmpty(t *testing.T) {
	if err := ValidatePatch(map[string]string{"not-a-prop": ""}); err == nil {
		t.Fatal("ValidatePatch(not-a-prop=\"\") = nil, want error — clearing a key the registry doesn't know is still an unknown key")
	}
}

func TestValidatePatchStillChecksValuesItSets(t *testing.T) {
	for _, bad := range []map[string]string{
		{"gamemode": "god"},
		{"max-players": "0"},
		{"pvp": "yes"},
		{"level-name": "a\nb"},
	} {
		if err := ValidatePatch(bad); err == nil {
			t.Errorf("ValidatePatch(%v) = nil, want error", bad)
		}
	}
}

// A patch that sets level-name is held to the same single-folder rule as a full
// map (B01: level-name=".." then a world reset RemoveAll'd the data root). The
// API exempts only a level-name sent back exactly as stored, and does that
// before calling ValidatePatch (internal/api withoutUnchangedLevelName).
func TestValidatePatchRefusesAPathLikeLevelName(t *testing.T) {
	for _, v := range []string{"..", ".", "../victim", "sub/world", `a\b`, "world/"} {
		if err := ValidatePatch(map[string]string{"level-name": v}); err == nil {
			t.Errorf("ValidatePatch(level-name=%q) = nil, want error — a path-like level-name is refused in a patch too", v)
		}
	}
	if err := ValidatePatch(map[string]string{"level-name": "smp"}); err != nil {
		t.Errorf("ValidatePatch(level-name=smp) = %v, want nil", err)
	}
}

// A full map (CreateServer) has no use for "": leaving a key out is how it asks
// for the default. Pinned so the patch rule above never leaks into Validate.
func TestValidateStillRejectsEmptyValue(t *testing.T) {
	if err := Validate(map[string]string{"pvp": ""}); err == nil {
		t.Fatal("Validate(pvp=\"\") = nil, want error")
	}
}

func TestMergeSetsClearsAndKeeps(t *testing.T) {
	stored := map[string]string{"level-name": "smp", "white-list": "true", "pvp": "false", "difficulty": "easy"}
	patch := map[string]string{"difficulty": "hard", "pvp": ""}

	got := Merge(stored, patch)

	want := map[string]string{"level-name": "smp", "white-list": "true", "difficulty": "hard"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Merge = %v, want %v", got, want)
	}
}

func TestMergeDoesNotWriteIntoTheStoredMap(t *testing.T) {
	stored := map[string]string{"pvp": "false", "difficulty": "easy"}

	Merge(stored, map[string]string{"difficulty": "hard", "pvp": ""})

	want := map[string]string{"pvp": "false", "difficulty": "easy"}
	if !reflect.DeepEqual(stored, want) {
		t.Fatalf("stored map changed to %v, want %v — the caller's row must not be edited in place", stored, want)
	}
}

// Split is Merge's key-level form: the store applies set and clear to the row
// as it is when the UPDATE runs, instead of the caller writing back a whole map
// it read earlier (2026-09-23 review of B08, I1). Applied to the same stored
// map, the two must agree key for key.
func TestSplitAgreesWithMerge(t *testing.T) {
	stored := map[string]string{"level-name": "smp", "white-list": "true", "pvp": "false", "difficulty": "easy"}
	for _, patch := range []map[string]string{
		{"difficulty": "hard", "pvp": ""},
		{"gamemode": "creative"},
		{"pvp": "", "white-list": ""},
		{"not-stored": ""},
		{},
		nil,
	} {
		set, clear := Split(patch)
		got := make(map[string]string, len(stored))
		for k, v := range stored {
			got[k] = v
		}
		for _, k := range clear {
			delete(got, k)
		}
		for k, v := range set {
			got[k] = v
		}
		if want := Merge(stored, patch); !reflect.DeepEqual(got, want) {
			t.Errorf("patch %v: stored with set %v and clear %v applied = %v, want Merge's %v", patch, set, clear, got, want)
		}
		for k, v := range set {
			if v == "" {
				t.Errorf("patch %v: set carries %q with an empty value — \"\" is a clear", patch, k)
			}
		}
	}
}

// The clear list is sorted, so the same patch always reaches the store (and a
// log line) as the same statement.
func TestSplitClearIsSorted(t *testing.T) {
	_, clear := Split(map[string]string{"pvp": "", "difficulty": "", "white-list": "", "gamemode": "creative"})
	if want := []string{"difficulty", "pvp", "white-list"}; !reflect.DeepEqual(clear, want) {
		t.Fatalf("clear = %v, want %v", clear, want)
	}
}

func TestMergeOntoNothingStored(t *testing.T) {
	if got := Merge(nil, map[string]string{"difficulty": "hard", "pvp": ""}); !reflect.DeepEqual(got, map[string]string{"difficulty": "hard"}) {
		t.Fatalf("Merge(nil, …) = %v, want map[difficulty:hard]", got)
	}
	if got := Merge(nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("Merge(nil, nil) = %#v, want an empty non-nil map", got)
	}
}
