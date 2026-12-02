package lifecycle

import (
	"context"
	"testing"
	"time"
)

// TestOnTransitionFiresOnWakeAndSleep verifies the OnTransition hook fires once
// for RUNNING (wake) and once for HIBERNATED (sleep), in that order.
func TestOnTransitionFiresOnWakeAndSleep(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 1024, Baked: true})

	var got []State
	cfg := ControllerConfig{
		StartTimeout:  2 * time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		OnTransition:  func(_ string, to State) { got = append(got, to) },
	}
	c := NewController(st, NewFakeEngine(), alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := c.Hibernate(context.Background(), "s1"); err != nil {
		t.Fatalf("hibernate: %v", err)
	}
	// Expect exactly one RUNNING and one HIBERNATED transition reported, in order.
	if len(got) != 2 || got[0] != StateRunning || got[1] != StateHibernated {
		t.Fatalf("transitions = %v, want [%v %v]", got, StateRunning, StateHibernated)
	}
}
