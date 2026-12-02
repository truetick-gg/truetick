package players

import (
	"testing"
	"time"
)

func TestOfflineUUID(t *testing.T) {
	// java.util.UUID.nameUUIDFromBytes("OfflinePlayer:Notch") — fixed vector.
	got := OfflineUUID("Notch")
	want := "b50ad385-829d-3141-a216-7e7d7539ba7f"
	if got != want {
		t.Fatalf("OfflineUUID(Notch)=%s want %s", got, want)
	}
}

func TestValidateName(t *testing.T) {
	for _, ok := range []string{"Notch", "abc", "A_b_9", "sixteen_chars_16"} {
		if err := ValidateName(ok); err != nil {
			t.Errorf("ValidateName(%q) unexpected err %v", ok, err)
		}
	}
	for _, bad := range []string{"", "ab", "this_name_is_way_too_long", "has space", "emoji😀", "dash-no"} {
		if err := ValidateName(bad); err == nil {
			t.Errorf("ValidateName(%q) expected err", bad)
		}
	}
}

func TestValidateIP(t *testing.T) {
	got, err := ValidateIP("192.168.001.1")
	if err != nil || got != "192.168.1.1" {
		t.Fatalf("ValidateIP canonical got=%q err=%v", got, err)
	}
	if _, err := ValidateIP("not-an-ip"); err == nil {
		t.Fatal("expected err for bad ip")
	}
}

func TestMarshalEmpty(t *testing.T) {
	b, err := Marshal([]WhitelistEntry(nil))
	if err != nil || string(b) != "[]\n" {
		t.Fatalf("Marshal(nil)=%q err=%v", b, err)
	}
}

func TestParseWhitelistRoundTrip(t *testing.T) {
	in := `[{"uuid":"b50ad385-829d-3141-a216-7e7d7539ba7f","name":"Notch"}]`
	got, err := ParseWhitelist([]byte(in))
	if err != nil || len(got) != 1 || got[0].Name != "Notch" {
		t.Fatalf("ParseWhitelist got=%+v err=%v", got, err)
	}
	if e, _ := ParseWhitelist([]byte("  ")); e != nil {
		t.Fatalf("empty input should parse to nil, got %+v", e)
	}
}

func TestFormatTime(t *testing.T) {
	ts := time.Date(2026, 6, 25, 12, 0, 0, 0, time.UTC)
	if got := FormatTime(ts); got != "2026-06-25 12:00:00 +0000" {
		t.Fatalf("FormatTime=%q", got)
	}
}

func TestParseOnline(t *testing.T) {
	out := "There are 2 of a max of 20 players online: Alice, Bob"
	got := ParseOnline(out)
	if len(got) != 2 || got[0] != "Alice" || got[1] != "Bob" {
		t.Fatalf("ParseOnline=%v", got)
	}
	if g := ParseOnline("There are 0 of a max of 20 players online:"); g != nil {
		t.Fatalf("empty online should be nil, got %v", g)
	}
	if g := ParseOnline("There are 0 of a max of 20 players online: "); g != nil {
		t.Fatalf("trailing-space empty online should be nil, got %v", g)
	}
}

// A server may truncate a long /list itself and mark the cut with a literal "...".
// Verbatim 137-byte response from prod (elmsmp, 2026-07-16), whose owner runs a
// fake-player plugin: 63 claimed, 14 names, then the marker. Splitting on "," used
// to surface "..." as a player — the panel rendered a non-existent player with a
// working Kick button and counted it, reporting a permanent "15 online" (ADR-0048).
func TestParseOnlineDropsTruncationMarker(t *testing.T) {
	out := "There are 63 of a max of 100 players online: bot, bot2, bot3, bot4, bot5, bot6, bot7, bot8, bot9, bot10, bot11, bot12, bot13, bot14, ..."
	got := ParseOnline(out)
	if len(got) != 14 {
		t.Fatalf("want 14 real names, got %d: %v", len(got), got)
	}
	for _, n := range got {
		if n == "..." {
			t.Fatalf("truncation marker leaked into the player list: %v", got)
		}
	}
	if got[0] != "bot" || got[13] != "bot14" {
		t.Fatalf("names mangled: %v", got)
	}
}

// Bedrock players reach a Java server through Floodgate, which prefixes their
// username (default "."). The truncation filter must not mistake that prefix for
// junk and drop real players the owner needs to kick.
func TestParseOnlineKeepsFloodgatePrefixedNames(t *testing.T) {
	got := ParseOnline("There are 2 of a max of 20 players online: .BedrockGuy, Alice")
	if len(got) != 2 || got[0] != ".BedrockGuy" || got[1] != "Alice" {
		t.Fatalf("Floodgate-prefixed name must survive, got %v", got)
	}
}

// Guard the filter's edges: a lone marker rune and an over-long token are not names.
func TestParseOnlineRejectsNonNames(t *testing.T) {
	for _, out := range []string{
		"There are 1 of a max of 20 players online: …",
		"There are 1 of a max of 20 players online: ThisNameIsFarTooLongForMinecraft",
	} {
		if g := ParseOnline(out); g != nil {
			t.Fatalf("%q should yield no names, got %v", out, g)
		}
	}
}
