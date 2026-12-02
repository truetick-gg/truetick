package provision

import "testing"

func TestImportLimiter_PerAccountDoubleAcquire(t *testing.T) {
	l := NewImportLimiter(4)
	if ok, _ := l.Acquire("a"); !ok {
		t.Fatal("first acquire for account should succeed")
	}
	if ok, reason := l.Acquire("a"); ok || reason != "account" {
		t.Fatalf("second acquire for same account: got ok=%v reason=%q, want false/account", ok, reason)
	}
	l.Release("a")
	if ok, _ := l.Acquire("a"); !ok {
		t.Fatal("re-acquire after release should succeed")
	}
}

func TestImportLimiter_GlobalCap(t *testing.T) {
	l := NewImportLimiter(2)
	if ok, _ := l.Acquire("a"); !ok {
		t.Fatal("acquire a should succeed")
	}
	if ok, _ := l.Acquire("b"); !ok {
		t.Fatal("acquire b should succeed")
	}
	if ok, reason := l.Acquire("c"); ok || reason != "global" {
		t.Fatalf("acquire c over global cap: got ok=%v reason=%q, want false/global", ok, reason)
	}
	// Release a global slot; the third account can now get in.
	l.Release("a")
	if ok, reason := l.Acquire("c"); !ok {
		t.Fatalf("acquire c after release should succeed, got reason=%q", reason)
	}
}

func TestImportLimiter_ReleaseUnheldIsNoop(t *testing.T) {
	l := NewImportLimiter(2)
	l.Release("never-acquired") // must not panic or corrupt global count
	if ok, _ := l.Acquire("x"); !ok {
		t.Fatal("acquire after spurious release should succeed")
	}
	if ok, _ := l.Acquire("y"); !ok {
		t.Fatal("global count should be intact after spurious release")
	}
}
