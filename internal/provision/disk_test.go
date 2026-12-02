package provision

import "testing"

func TestFreeDiskMBNonNegative(t *testing.T) {
	mb, err := FreeDiskMB(".")
	if err != nil {
		t.Fatal(err)
	}
	if mb < 0 {
		t.Fatalf("free disk = %d MB, want >= 0", mb)
	}
}
