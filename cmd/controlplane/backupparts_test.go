package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// deadPart writes <root>/<server>/<name>.tar.gz.part, last written two hours
// ago: what a tar leaves when its process dies mid-write.
func deadPart(t *testing.T, root, server, name string) string {
	t.Helper()
	path := filepath.Join(root, server, name+".tar.gz.part")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("half a tar"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitRemoved(t *testing.T, path, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A deploy recreates the control container, and an agent restarts, while a
// tar may be in flight. The partial archive it leaves is only minutes old when
// the new process starts, so a sweep at startup alone would never reclaim it.
// The sweep runs at startup (for leftovers of older deaths) and again on every
// tick (for the one this start just caused).
func TestSweepStaleBackupPartsAtStartAndOnEveryTick(t *testing.T) {
	root := t.TempDir()
	first := deadPart(t, root, "s1", "first")
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); sweepStaleBackupParts(ctx, root, ticks) }()
	defer func() { cancel(); <-done }()

	waitRemoved(t, first, "a dead partial archive survived the sweep at startup")
	// In a server directory the first sweep had not listed: only a later
	// sweep can find it.
	second := deadPart(t, root, "s2", "second")
	ticks <- time.Now()
	waitRemoved(t, second, "a dead partial archive survived the sweep on the next tick")
}
