package provision

import (
	"context"
	"testing"

	"mchost/internal/store"
)

func TestExtraHostPort(t *testing.T) {
	// game 25601, base 2000, stride 1000 → slot0=27601, slot1=28601.
	if got := ExtraHostPort(25601, 0, 2000, 1000); got != 27601 {
		t.Fatalf("slot0: got %d want 27601", got)
	}
	if got := ExtraHostPort(25601, 1, 2000, 1000); got != 28601 {
		t.Fatalf("slot1: got %d want 28601", got)
	}
}

func TestSpecBuildsExtraPorts(t *testing.T) {
	p := New(nil, nil, Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.21.1", RconPassword: "x",
		CpusPerServer: 1, RconPortOffset: 1000,
		ExtraPortBaseOffset: 2000, ExtraPortStride: 1000, MaxExtraPortsPerServer: 2,
	}, nil)
	srv := store.Server{
		ID: "s1", Container: "mc_s1", RamMB: 4096, Plan: "flat",
		Ports: []store.ServerPort{{ServerID: "s1", Slot: 0, Proto: "udp", ContainerPort: 19132, Label: "Geyser"}},
	}
	spec, err := p.Spec(context.Background(), srv, 25601, false)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	if len(spec.ExtraPorts) != 1 {
		t.Fatalf("want 1 extra port, got %d", len(spec.ExtraPorts))
	}
	ep := spec.ExtraPorts[0]
	if ep.HostPort != 27601 || ep.ContainerPort != 19132 || ep.Proto != "udp" || ep.HostIP != "0.0.0.0" {
		t.Fatalf("extra port wrong: %+v", ep)
	}
	if spec.Env["MCHOST_EXTRA_PORTS"] == "" {
		t.Fatal("sentinel env MCHOST_EXTRA_PORTS must be set when ports exist")
	}
}
