package servermove

import "testing"

func TestInflightBeginIsExclusive(t *testing.T) {
	i := NewInflight()
	if !i.Begin("s1") {
		t.Fatal("first Begin must win")
	}
	if i.Begin("s1") {
		t.Fatal("second Begin must lose: two concurrent moves of one server would race on its data")
	}
	if !i.Moving("s1") {
		t.Fatal("Moving must report true while in flight")
	}
	i.End("s1")
	if i.Moving("s1") {
		t.Fatal("Moving must report false after End")
	}
	if !i.Begin("s1") {
		t.Fatal("Begin must be reusable after End")
	}
}

// TestInflightNilReceiverIsSafe covers review finding 9 (task 5 review) and
// its reversal for Begin in task 6 review finding 1: a nil *Inflight must
// never panic. Moving fails OPEN (false — "no gate", matching every other
// nil-able permission check in this codebase, so a not-yet-wired gate never
// blocks a legitimate wake). Begin fails CLOSED (false — refuses to move
// anything) because it is the exclusivity latch itself: a nil receiver has
// no map to arbitrate two concurrent movers with, so "always wins" would let
// them both proceed unguarded, defeating the very race the latch exists to
// prevent. End is always a safe no-op either way.
func TestInflightNilReceiverIsSafe(t *testing.T) {
	var i *Inflight
	if i.Moving("s1") {
		t.Fatal("nil *Inflight.Moving must report false")
	}
	if i.Begin("s1") {
		t.Fatal("nil *Inflight.Begin must report false — it cannot guard exclusivity with no map, so it must refuse rather than silently let two movers both win")
	}
	i.End("s1") // must not panic
}

// TestInflightZeroValueBeginDoesNotPanic covers the other half of task
// 6 review finding 1: &Inflight{} (a non-nil pointer whose ids map was never
// initialized, unlike NewInflight()) must not panic writing into a nil map —
// Begin must lazily initialize it and still enforce exclusivity correctly.
func TestInflightZeroValueBeginDoesNotPanic(t *testing.T) {
	i := &Inflight{}
	if !i.Begin("s1") {
		t.Fatal("first Begin on a zero-value Inflight must win")
	}
	if i.Begin("s1") {
		t.Fatal("second Begin on the same server must still lose after lazy-init")
	}
	if !i.Moving("s1") {
		t.Fatal("Moving must report true after Begin on a zero-value Inflight")
	}
}
