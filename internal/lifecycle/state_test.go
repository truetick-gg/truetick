package lifecycle

import "testing"

func TestInstallStates(t *testing.T) {
	if s, err := ParseState("installing"); err != nil || s != StateInstalling {
		t.Fatalf("ParseState(installing) = %v, %v", s, err)
	}
	if s, err := ParseState("install_failed"); err != nil || s != StateInstallFailed {
		t.Fatalf("ParseState(install_failed) = %v, %v", s, err)
	}
	if StateInstalling.DBString() != "installing" || StateInstallFailed.DBString() != "install_failed" {
		t.Fatal("DBString mismatch")
	}
	cases := []struct {
		from, to State
		want     bool
	}{
		{StateInstalling, StateHibernated, true},
		{StateInstalling, StateInstallFailed, true},
		{StateInstallFailed, StateInstalling, true},
		{StateInstalling, StateRunning, false},
		{StateInstallFailed, StateStarting, false},
		{StateHibernated, StateInstalling, true}, // create-with-modpack & legacy rows
	}
	for _, c := range cases {
		if got := CanTransition(c.from, c.to); got != c.want {
			t.Errorf("CanTransition(%v,%v) = %v, want %v", c.from, c.to, got, c.want)
		}
	}
}

func TestValidTransitions(t *testing.T) {
	ok := [][2]State{
		{StateHibernated, StateStarting},
		{StateStarting, StateRunning},
		{StateRunning, StateStopping},
		{StateStopping, StateHibernated},
		{StateStarting, StateHibernated}, // start failed -> back to sleep
	}
	for _, p := range ok {
		if !CanTransition(p[0], p[1]) {
			t.Errorf("expected %v->%v allowed", p[0], p[1])
		}
	}
	bad := [][2]State{
		{StateHibernated, StateRunning},
		{StateRunning, StateStarting},
		{StateHibernated, StateStopping},
	}
	for _, p := range bad {
		if CanTransition(p[0], p[1]) {
			t.Errorf("expected %v->%v forbidden", p[0], p[1])
		}
	}
}

func TestParseStateRoundTrip(t *testing.T) {
	for _, s := range []State{StateHibernated, StateStarting, StateRunning, StateStopping} {
		got, err := ParseState(s.DBString())
		if err != nil || got != s {
			t.Fatalf("roundtrip %v: got %v err %v", s, got, err)
		}
	}
	if _, err := ParseState("bogus"); err == nil {
		t.Fatal("expected error for bogus state")
	}
}
