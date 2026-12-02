package sftp

import (
	"testing"
	"time"
)

func TestFailLimiter(t *testing.T) {
	l := newFailLimiter(3, time.Minute)
	ip := "1.2.3.4"
	for i := 0; i < 3; i++ {
		if !l.allow(ip) {
			t.Fatalf("attempt %d should be allowed", i)
		}
		l.fail(ip)
	}
	if l.allow(ip) {
		t.Fatal("4th attempt after 3 failures should be blocked")
	}
	if !l.allow("9.9.9.9") {
		t.Fatal("a different IP must not be affected")
	}
}

// TestCheckSlots: the node-wide bound on password checks in flight never
// waits — a check over the cap is refused at once, and a released slot is
// available again.
func TestCheckSlots(t *testing.T) {
	c := newCheckSlots(2)
	if !c.tryAcquire() || !c.tryAcquire() {
		t.Fatal("the first two checks should get a slot")
	}
	if c.tryAcquire() {
		t.Fatal("a third check over the cap of 2 got a slot")
	}
	c.release()
	if !c.tryAcquire() {
		t.Fatal("a released slot was not available again")
	}
}

func TestSessionCap(t *testing.T) {
	c := newSessionCap(2)
	if !c.acquire("s1") || !c.acquire("s1") {
		t.Fatal("first two sessions should acquire")
	}
	if c.acquire("s1") {
		t.Fatal("third session over cap must fail")
	}
	c.release("s1")
	if !c.acquire("s1") {
		t.Fatal("after release a slot should free")
	}
	if !c.acquire("s2") {
		t.Fatal("a different server is independent")
	}
}
