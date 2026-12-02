package serverstats

import "testing"

// TestDipDetectorFiresWithoutAnyWebhook is the whole point of this type. The
// Alerter refuses to look at a sample when webhookURL is empty
// (alerter.go:87), so a dip on a server with no Discord configured was
// invisible to everything downstream. Auto-snapshots must not inherit that.
func TestDipDetectorFiresWithoutAnyWebhook(t *testing.T) {
	d := NewDipDetector()
	low := Sample{TPS: 12, TPSSource: TPSSourceMeasured}
	if got := d.Observe("s1", low); got != DipNone {
		t.Fatalf("sample 1: got %v, want DipNone", got)
	}
	if got := d.Observe("s1", low); got != DipNone {
		t.Fatalf("sample 2: got %v, want DipNone", got)
	}
	if got := d.Observe("s1", low); got != DipDown {
		t.Fatalf("sample 3: got %v, want DipDown", got)
	}
}

// TestDipDetectorIgnoresUnspecifiedSource: TPSSourceUnspecified is the honest
// zero an agent node sends when it never took a reading. Acting on it would
// diagnose a server that is simply fine (alerter.go:96-99).
func TestDipDetectorIgnoresUnspecifiedSource(t *testing.T) {
	d := NewDipDetector()
	for i := 0; i < 5; i++ {
		if got := d.Observe("s1", Sample{TPS: 0}); got != DipNone {
			t.Fatalf("sample %d: got %v, want DipNone on an unspecified source", i, got)
		}
	}
}

// TestDipDetectorRecoveryNeedsBothConditions mirrors the Alerter's hysteresis:
// a TPS that bounced back means little while the core still says "lagging".
func TestDipDetectorRecoveryNeedsBothConditions(t *testing.T) {
	d := NewDipDetector()
	low := Sample{TPS: 12, TPSSource: TPSSourceMeasured}
	d.Observe("s1", low)
	d.Observe("s1", low)
	if got := d.Observe("s1", low); got != DipDown {
		t.Fatalf("got %v, want DipDown", got)
	}
	stillLagging := Sample{TPS: 19.5, TPSSource: TPSSourceMeasured, TickStatus: "lagging"}
	if got := d.Observe("s1", stillLagging); got != DipNone {
		t.Fatalf("core still lagging: got %v, want DipNone", got)
	}
	if got := d.Observe("s1", Sample{TPS: 19.5, TPSSource: TPSSourceMeasured}); got != DipRecovered {
		t.Fatalf("got %v, want DipRecovered", got)
	}
}

// TestDipDetectorEvictClearsStreakForNonRunningServers mirrors
// TestAlerterEvictClearsStateForNonRunningServers (alerter_test.go): a
// two-low streak short of firing must not survive an evict — a slept server
// starts a fresh streak on wake instead of completing a stale one across the
// gap.
func TestDipDetectorEvictClearsStreakForNonRunningServers(t *testing.T) {
	d := NewDipDetector()
	low := Sample{TPS: 12, TPSSource: TPSSourceMeasured}
	// Build up a 2-low streak (but do not fire).
	if got := d.Observe("s1", low); got != DipNone {
		t.Fatalf("sample 1: got %v, want DipNone", got)
	}
	if got := d.Observe("s1", low); got != DipNone {
		t.Fatalf("sample 2: got %v, want DipNone (no fire yet)", got)
	}
	d.Evict(map[string]bool{"s1": false})
	// One more low sample: the streak should have restarted (count=1), so
	// this alone must not fire either — if evict failed to reset it, this
	// would be sample 3 of the original streak and would fire DipDown.
	if got := d.Observe("s1", low); got != DipNone {
		t.Fatalf("after evict + 1 low: got %v, want DipNone (streak restarted)", got)
	}
}

// TestDipDetectorEvictClearsDippingState mirrors
// TestAlerterEvictClearsAlertingState (alerter_test.go): evicting a server
// mid-dip must drop the "dipping" latch too, not just the streak counter — a
// recovery-shaped sample right after evict must not fire DipRecovered, since
// as far as the detector is concerned this server was never dipping.
func TestDipDetectorEvictClearsDippingState(t *testing.T) {
	d := NewDipDetector()
	low := Sample{TPS: 12, TPSSource: TPSSourceMeasured}
	d.Observe("s1", low)
	d.Observe("s1", low)
	if got := d.Observe("s1", low); got != DipDown {
		t.Fatalf("got %v, want DipDown", got)
	}
	// Evict while dipping.
	d.Evict(map[string]bool{"s1": false})
	// A recovery-shaped sample: no DipRecovered, because eviction cleared the
	// latch this would otherwise have flipped off.
	high := Sample{TPS: 19.5, TPSSource: TPSSourceMeasured}
	if got := d.Observe("s1", high); got != DipNone {
		t.Fatalf("after evict (dipping cleared) + high: got %v, want DipNone (no recovery to fire)", got)
	}
}
