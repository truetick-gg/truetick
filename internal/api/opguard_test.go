package api

import "testing"

func TestOpGuardRejectsSecondAcquire(t *testing.T) {
	g := newOpGuard()
	release, ok := g.TryAcquire("srv1")
	if !ok {
		t.Fatal("first TryAcquire = false, want true")
	}
	if _, ok2 := g.TryAcquire("srv1"); ok2 {
		t.Fatal("second TryAcquire = true, want false while the first is held")
	}
	if !g.Busy("srv1") {
		t.Fatal("Busy = false, want true while held")
	}
	release()
	if g.Busy("srv1") {
		t.Fatal("Busy = true after release, want false")
	}
	if _, ok3 := g.TryAcquire("srv1"); !ok3 {
		t.Fatal("TryAcquire after release = false, want true")
	}
}

func TestOpGuardIsPerServer(t *testing.T) {
	g := newOpGuard()
	if _, ok := g.TryAcquire("srv1"); !ok {
		t.Fatal("srv1 acquire failed")
	}
	if _, ok := g.TryAcquire("srv2"); !ok {
		t.Fatal("srv2 must not be blocked by srv1")
	}
}

func TestOpGuardReleaseIsIdempotent(t *testing.T) {
	g := newOpGuard()
	release, _ := g.TryAcquire("srv1")
	release()
	release() // must not panic and must not free a later holder's slot
	if _, ok := g.TryAcquire("srv1"); !ok {
		t.Fatal("acquire after double release failed")
	}
	release() // stale release from the first holder
	if !g.Busy("srv1") {
		t.Fatal("stale release freed the current holder's slot")
	}
}
