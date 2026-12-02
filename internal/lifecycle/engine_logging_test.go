package lifecycle

import (
	"strconv"
	"testing"

	"github.com/docker/go-connections/nat"
)

// A game container is customer-controlled: a plugin in a crash loop, or a core
// arguing with a command it does not have, writes as fast as the disk accepts.
// Prod has already seen 1.73 GB / 19.4M lines in 33 seconds from one server
// (tealsmp, 2026-08-27), and docker's default json-file driver has NO cap —
// it grows until the partition is full, taking every other tenant on the node
// down with it. dockerd's daemon.json is box-local and untracked, so the cap
// has to be set per container, here, where it ships with the code.
func TestGameContainerLogsAreCapped(t *testing.T) {
	hc := buildHostConfig(ContainerSpec{MemoryMB: 2048, CPUs: 1, HostPort: 25570}, nat.PortMap{})

	if hc.LogConfig.Type != "json-file" {
		t.Fatalf("LogConfig.Type = %q, want json-file", hc.LogConfig.Type)
	}
	maxSize, ok := hc.LogConfig.Config["max-size"]
	if !ok {
		t.Fatal("LogConfig has no max-size — container logs are unbounded")
	}
	maxFile, ok := hc.LogConfig.Config["max-file"]
	if !ok {
		t.Fatal("LogConfig has no max-file — rotation keeps every rotated file")
	}

	// The panel's console reads the tail through the same driver, so the cap has
	// to leave a useful window: too small and a crash's stack trace is already
	// rotated away by the time the owner opens the tab.
	if maxSize != "50m" {
		t.Errorf("max-size = %q, want 50m", maxSize)
	}
	n, err := strconv.Atoi(maxFile)
	if err != nil || n < 2 || n > 5 {
		t.Errorf("max-file = %q, want a small integer 2..5", maxFile)
	}
}

// The cap must not depend on anything the customer can influence: it applies to
// every container the provisioner creates, whatever its size or ports.
func TestLogCapIsUnconditional(t *testing.T) {
	specs := []ContainerSpec{
		{MemoryMB: 1024, CPUs: 0.5},
		{MemoryMB: 16384, CPUs: 4, NoRcon: true},
		{MemoryMB: 4096, CPUs: 2, ExtraPorts: []PortMapping{{ContainerPort: 24454, Proto: "udp", HostPort: 24454}}},
	}
	for i, spec := range specs {
		hc := buildHostConfig(spec, nat.PortMap{})
		if hc.LogConfig.Config["max-size"] == "" {
			t.Errorf("spec %d: no log cap", i)
		}
	}
}
