package task

import "testing"

func TestParseNameStatus(t *testing.T) {
	out := "A\tinternal/api/capacity.go\nM\tinternal/lifecycle/controller.go\nD\tinternal/old/gone.go\nR100\tinternal/a.go\tinternal/b.go\n"
	got := ParseNameStatus(out)
	want := []FileChange{
		{Status: "A", Path: "internal/api/capacity.go"},
		{Status: "M", Path: "internal/lifecycle/controller.go"},
		{Status: "D", Path: "internal/old/gone.go"},
		{Status: "R", Path: "internal/b.go"}, // rename -> destination path, status normalized to R
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d (%+v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseNameStatusEmpty(t *testing.T) {
	if got := ParseNameStatus("\n  \n"); len(got) != 0 {
		t.Fatalf("expected no rows, got %+v", got)
	}
}

func TestParseNameStatusMalformedDoesNotPanic(t *testing.T) {
	// A tab-leading line has an empty status field; must be skipped, not panic.
	got := ParseNameStatus("\tinternal/x.go\nA\tinternal/y.go\n")
	if len(got) != 1 || got[0] != (FileChange{Status: "A", Path: "internal/y.go"}) {
		t.Fatalf("got %+v, want only the well-formed row", got)
	}
}
