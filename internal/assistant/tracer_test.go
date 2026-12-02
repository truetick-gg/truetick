package assistant

import (
	"reflect"
	"testing"
)

func TestTracerPassesNumbersFoundInToolResults(t *testing.T) {
	src := []string{`{"throttledPct":1.2,"tickingEntities":2871,"mobCaps":[{"category":"creature","current":1416,"cap":205}]}`}
	got := UntracedNumbers("Throttling was 1.2%. There are 2,871 ticking entities; creatures 1416 against a cap of 205.", src)
	if len(got) != 0 {
		t.Fatalf("untraced = %v, want none", got)
	}
}

func TestTracerFlagsANumberNoToolProduced(t *testing.T) {
	got := UntracedNumbers("Your TPS dropped to 13.5 and GC took 40%.", []string{`{"tps":19.8,"gcWallPct":0.7}`})
	if !reflect.DeepEqual(got, []string{"13.5", "40"}) {
		t.Fatalf("untraced = %v, want [13.5 40]", got)
	}
}

// Rounding the tool's precision is not invention: 0.734 shown as 0.73 or 0.7.
func TestTracerAcceptsRoundingOfAToolNumber(t *testing.T) {
	if got := UntracedNumbers("GC was 0.7% of wall time.", []string{`{"gcWallPct":0.734}`}); len(got) != 0 {
		t.Fatalf("untraced = %v", got)
	}
}

func TestTracerAcceptsNumbersTheUserSaid(t *testing.T) {
	if got := UntracedNumbers("With 30 players online…", []string{"it lags when 30 people join"}); len(got) != 0 {
		t.Fatalf("untraced = %v", got)
	}
}

// JSON-aware extraction: UUID and timestamp strings don't contribute numbers.
func TestTracerIgnoresNumbersInUUIDsAndTimestamps(t *testing.T) {
	// serverId contains "e29b" (would contribute 29), createdAt contains "10:15:30" (would contribute 15)
	src := []string{`{"serverId":"550e8400-e29b-41d4-a716-446655440000","createdAt":"2026-09-22T10:15:30Z","tps":0}`}
	got := UntracedNumbers("Memory usage is around 29 MB and there are 15 warnings", src)
	if !reflect.DeepEqual(got, []string{"29", "15"}) {
		t.Fatalf("untraced = %v, want [29 15]", got)
	}
}

// JSON string leaves that are not skippable IDs contribute their numbers.
func TestTracerAcceptsNumbersFromJSONStrings(t *testing.T) {
	src := []string{`{"version":"1.21.11"}`}
	got := UntracedNumbers("Running version 1.21.11", src)
	if len(got) != 0 {
		t.Fatalf("untraced = %v, want none", got)
	}
}

// Float precision: protojson may emit 19.999999999999996 which rounds to 20.
func TestTracerAcceptsFloatPrecisionRounding(t *testing.T) {
	src := []string{`{"tps":19.999999999999996}`}
	got := UntracedNumbers("Server TPS is 20", src)
	if len(got) != 0 {
		t.Fatalf("untraced = %v, want none", got)
	}
}

// A file name is not an id: its version numbers trace (DEV, 2026-09-28: the
// answer quoted LuckPerms-Bukkit-5.5.71.jar and "5.5", "71" came back flagged).
func TestTracerAcceptsNumbersFromFileNames(t *testing.T) {
	src := []string{`{"entries":[{"name":"LuckPerms-Bukkit-5.5.71.jar","isDir":false}]}`}
	if got := UntracedNumbers("The only plugin is LuckPerms 5.5.71.", src); len(got) != 0 {
		t.Fatalf("untraced = %v, want none", got)
	}
}

// Long hex ids (no dot) still contribute nothing.
func TestTracerStillIgnoresHexIDs(t *testing.T) {
	src := []string{`{"hash":"49CECB66FA1FD22A133039A490E9C1E5"}`}
	if got := UntracedNumbers("There are 49 warnings.", src); !reflect.DeepEqual(got, []string{"49"}) {
		t.Fatalf("untraced = %v, want [49]", got)
	}
}

// Bytes shown as MB/GiB are a conversion, not an invention — but only with a
// size unit after the number, and a sum of several tool numbers still flags.
func TestTracerAcceptsSizeUnitConversions(t *testing.T) {
	src := []string{`{"bytes":"14516207"}`, `{"bytes":"2203267"}`, `{"diskUsageMb":"3072"}`}
	got := UntracedNumbers("The world is 14.5 MB, the nether 2.2MB, disk 3 GiB, 13.8 MiB binary; together 16.7 MB.", src)
	if !reflect.DeepEqual(got, []string{"16.7"}) {
		t.Fatalf("untraced = %v, want [16.7]", got)
	}
}

// Without a size unit the conversion is not tried.
func TestTracerSizeConversionNeedsAUnit(t *testing.T) {
	if got := UntracedNumbers("TPS is 14.5 now.", []string{`{"bytes":"14516207"}`}); !reflect.DeepEqual(got, []string{"14.5"}) {
		t.Fatalf("untraced = %v, want [14.5]", got)
	}
}

// Plain-text (non-JSON) sources still use regex extraction.
func TestTracerHandlesPlainTextSources(t *testing.T) {
	src := []string{"There are 3 of a max of 20 players online"}
	got := UntracedNumbers("We have 3 players out of a 20-slot server", src)
	if len(got) != 0 {
		t.Fatalf("untraced = %v, want none", got)
	}
}
