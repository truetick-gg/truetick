package clustersvc

import (
	"testing"
	"time"
)

// TestLivenessMarkAndDown is the canonical TDD test from the task brief.
func TestLivenessMarkAndDown(t *testing.T) {
	lv := newLiveness()
	lv.MarkAlive("eu-1", nil, nil)
	if !lv.Alive("eu-1", time.Minute) {
		t.Fatal("should be alive")
	}
	lv.seen["eu-1"] = time.Now().Add(-5 * time.Minute)
	if lv.Alive("eu-1", time.Minute) {
		t.Fatal("should be down past timeout")
	}
}

func TestLivenessNeverSeen(t *testing.T) {
	lv := newLiveness()
	if lv.Alive("no-such-node", time.Minute) {
		t.Fatal("unseen node must not be alive")
	}
}

func TestLivenessDownNodesIncludes(t *testing.T) {
	lv := newLiveness()
	lv.MarkAlive("eu-1", nil, nil)
	// Skew to past the timeout.
	lv.seen["eu-1"] = time.Now().Add(-2 * time.Minute)

	down := lv.DownNodes(time.Minute)
	found := false
	for _, id := range down {
		if id == "eu-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("DownNodes should include eu-1, got %v", down)
	}
}

func TestLivenessDownNodesExcludesRecent(t *testing.T) {
	lv := newLiveness()
	lv.MarkAlive("eu-1", nil, nil)
	// Still within timeout.
	down := lv.DownNodes(time.Minute)
	for _, id := range down {
		if id == "eu-1" {
			t.Fatalf("DownNodes must not include recently-seen eu-1, got %v", down)
		}
	}
}

func TestLivenessMultipleNodes(t *testing.T) {
	lv := newLiveness()
	lv.MarkAlive("eu-1", nil, nil)
	lv.MarkAlive("eu-2", nil, nil)
	// Skew eu-2 to past the timeout.
	lv.seen["eu-2"] = time.Now().Add(-5 * time.Minute)

	if !lv.Alive("eu-1", time.Minute) {
		t.Fatal("eu-1 should be alive")
	}
	if lv.Alive("eu-2", time.Minute) {
		t.Fatal("eu-2 should be dead")
	}

	down := lv.DownNodes(time.Minute)
	if len(down) != 1 || down[0] != "eu-2" {
		t.Fatalf("DownNodes = %v, want [eu-2]", down)
	}
}
