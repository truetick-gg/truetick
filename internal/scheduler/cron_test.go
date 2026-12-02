package scheduler

import (
	"testing"
	"time"
)

func TestValidateCron(t *testing.T) {
	for _, ok := range []string{"0 4 * * *", "*/15 * * * *", "@daily", "@hourly", "0 0 1 * *"} {
		if err := ValidateCron(ok); err != nil {
			t.Errorf("ValidateCron(%q) unexpected err %v", ok, err)
		}
	}
	for _, bad := range []string{"", "not a cron", "99 * * * *", "* * *"} {
		if err := ValidateCron(bad); err == nil {
			t.Errorf("ValidateCron(%q) expected err", bad)
		}
	}
}

func TestNextRun(t *testing.T) {
	base := time.Date(2026, 6, 25, 3, 30, 0, 0, time.UTC)
	got, err := NextRun("0 4 * * *", base) // next 04:00 UTC
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 6, 25, 4, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("NextRun=%v want %v", got, want)
	}
	if _, err := NextRun("bad", base); err == nil {
		t.Fatal("expected err for bad expr")
	}
}
