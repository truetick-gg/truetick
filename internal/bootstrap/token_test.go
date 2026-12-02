package bootstrap

import "testing"

func TestMintTokenIsRandomAndHashMatches(t *testing.T) {
	raw1, hash1, err := MintToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw1) != 64 { // hex of 32 bytes
		t.Fatalf("raw len = %d, want 64", len(raw1))
	}
	if HashToken(raw1) != hash1 {
		t.Fatal("hash does not match HashToken(raw)")
	}
	raw2, _, _ := MintToken()
	if raw1 == raw2 {
		t.Fatal("two mints produced the same token")
	}
}

func TestValidNodeID(t *testing.T) {
	good := []string{"eu-1", "na-burst-7", "eu-burst-12", "a1"}
	bad := []string{"", "EU-1", "eu_1", "eu 1", "*.evil", "eu.1", "-eu", "x", "eu/1"}
	for _, g := range good {
		if !ValidNodeID(g) {
			t.Errorf("ValidNodeID(%q) = false, want true", g)
		}
	}
	for _, b := range bad {
		if ValidNodeID(b) {
			t.Errorf("ValidNodeID(%q) = true, want false", b)
		}
	}
}
