package provision

import (
	"context"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

func netherNetProvisioner(advertiseIP string) *Provisioner {
	return New(nil, nil, Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.21.11", RconPassword: "x",
		CpusPerServer: 1, RconPortOffset: 1000,
		ExtraPortBaseOffset: 2000, ExtraPortStride: 500, MaxExtraPortsPerServer: 10,
		BedrockAdvertiseIP: advertiseIP,
	}, nil)
}

// crossplayServer mirrors play on prod (2026-10-30): voice on slot 0, the
// bundle's Bedrock row on slot 1.
func crossplayServer() store.Server {
	return store.Server{
		ID: "s1", Container: "mc_s1", RamMB: 4096, Plan: "flat", Type: "PAPER",
		BedrockCrossplay: true,
		Ports: []store.ServerPort{
			{ServerID: "s1", Slot: 0, Proto: "udp", ContainerPort: 24454, Label: "Voice"},
			{ServerID: "s1", Slot: 1, Proto: "udp", ContainerPort: 19132, Label: "Bedrock"},
		},
	}
}

func findPort(ports []lifecycle.PortMapping, proto string, containerPort int) *lifecycle.PortMapping {
	for i := range ports {
		if ports[i].Proto == proto && ports[i].ContainerPort == containerPort {
			return &ports[i]
		}
	}
	return nil
}

func TestSpecPublishesBedrockSignalingOverTCPOnTheSameHostPort(t *testing.T) {
	spec, err := netherNetProvisioner("203.0.113.5").Spec(context.Background(), crossplayServer(), 25718, false)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	udp := findPort(spec.ExtraPorts, "udp", 19132)
	tcp := findPort(spec.ExtraPorts, "tcp", 19132)
	if udp == nil || tcp == nil {
		t.Fatalf("want 19132 published as udp AND tcp, got %+v", spec.ExtraPorts)
	}
	// 25718 + 2000 + 1*500: the host port players already saved.
	if udp.HostPort != 28218 || tcp.HostPort != udp.HostPort {
		t.Fatalf("tcp must share the udp host port 28218: udp=%d tcp=%d", udp.HostPort, tcp.HostPort)
	}
	if tcp.HostIP != "0.0.0.0" {
		t.Fatalf("signaling must be public, got HostIP %q", tcp.HostIP)
	}
}

func TestSpecForcesNetherNetAndAdvertisesTheHostPort(t *testing.T) {
	spec, err := netherNetProvisioner("203.0.113.5").Spec(context.Background(), crossplayServer(), 25718, false)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	opts := spec.Env["JVM_OPTS"]
	for _, want := range []string{
		"-DgeyserTransport=nethernet", "-DgeyserUdpPort=19132", "-DgeyserUdpAddress=0.0.0.0",
		"-DgeyserAdvertiseAddresses=203.0.113.5:28218",
	} {
		if !strings.Contains(opts, want) {
			t.Fatalf("JVM_OPTS %q lacks %q", opts, want)
		}
	}
}

func TestSpecNetherNetWithoutAdvertiseIPStillForcesTransport(t *testing.T) {
	spec, err := netherNetProvisioner("").Spec(context.Background(), crossplayServer(), 25718, false)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	opts := spec.Env["JVM_OPTS"]
	if !strings.Contains(opts, "-DgeyserTransport=nethernet") {
		t.Fatalf("JVM_OPTS %q lacks the transport", opts)
	}
	if strings.Contains(opts, "geyserAdvertiseAddresses") {
		t.Fatalf("no IP configured, yet JVM_OPTS advertises one: %q", opts)
	}
}

func TestSpecNetherNetKeepsHeapAgentOpts(t *testing.T) {
	p := netherNetProvisioner("203.0.113.5")
	srv := crossplayServer()
	env := map[string]string{"JVM_OPTS": "-javaagent:/heap/agent.jar=9404:/heap/config.yaml"}
	ports := []lifecycle.PortMapping{{ContainerPort: 19132, Proto: "udp", HostPort: 28218, HostIP: "0.0.0.0"}}
	ports = applyBedrockNetherNet(srv, p.cfg, env, ports)
	if !strings.HasPrefix(env["JVM_OPTS"], "-javaagent:/heap/agent.jar=9404:/heap/config.yaml ") {
		t.Fatalf("heap agent flag lost or moved: %q", env["JVM_OPTS"])
	}
	if findPort(ports, "tcp", 19132) == nil {
		t.Fatalf("tcp mapping missing: %+v", ports)
	}
}

func TestSpecNoNetherNetWhenCrossplayOff(t *testing.T) {
	srv := crossplayServer()
	srv.BedrockCrossplay = false
	spec, err := netherNetProvisioner("203.0.113.5").Spec(context.Background(), srv, 25718, false)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	if findPort(spec.ExtraPorts, "tcp", 19132) != nil {
		t.Fatalf("a hand-added Geyser row is the owner's: no tcp twin, got %+v", spec.ExtraPorts)
	}
	if strings.Contains(spec.Env["JVM_OPTS"], "geyser") {
		t.Fatalf("crossplay off, yet JVM_OPTS carries Geyser flags: %q", spec.Env["JVM_OPTS"])
	}
}

func TestSpecNoNetherNetWithoutTheBedrockRow(t *testing.T) {
	srv := crossplayServer()
	srv.Ports = srv.Ports[:1] // voice only
	spec, err := netherNetProvisioner("203.0.113.5").Spec(context.Background(), srv, 25718, false)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	if findPort(spec.ExtraPorts, "tcp", 19132) != nil || strings.Contains(spec.Env["JVM_OPTS"], "geyser") {
		t.Fatalf("no Bedrock row to share a host port with, yet got ports %+v opts %q", spec.ExtraPorts, spec.Env["JVM_OPTS"])
	}
}

// The rollout path: a crossplay container created before this change (RakNet
// era: no Geyser flags, no tcp twin) must be recreated by EnsureCurrent, and
// it is only the JVM_OPTS drift that makes it so — the twin itself rides no
// managed env key.
func TestEnsureCurrentRecreatesARakNetEraCrossplayContainer(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.21.11", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
		ExtraPortBaseOffset: 2000, ExtraPortStride: 500, MaxExtraPortsPerServer: 10,
		BedrockAdvertiseIP: "203.0.113.5",
	}, &fixedMods{})
	srv := crossplayServer()
	srv.Version, srv.State = "1.21.11", "hibernated"
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	port, err := HostPort(addr)
	if err != nil {
		t.Fatal(err)
	}

	old, err := p.Spec(context.Background(), srv, port, false)
	if err != nil {
		t.Fatal(err)
	}
	delete(old.Env, "JVM_OPTS")
	var kept []lifecycle.PortMapping
	for _, m := range old.ExtraPorts {
		if m.Proto != "tcp" {
			kept = append(kept, m)
		}
	}
	old.ExtraPorts = kept
	if err := eng.Remove(context.Background(), srv.Container); err != nil {
		t.Fatal(err)
	}
	if err := eng.Create(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	creates := eng.Creates(srv.Container)

	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if eng.Creates(srv.Container) != creates+1 {
		t.Fatal("RakNet-era container must be recreated")
	}
	spec, _ := eng.Created(srv.Container)
	if findPort(spec.ExtraPorts, "tcp", 19132) == nil || !strings.Contains(spec.Env["JVM_OPTS"], "-DgeyserTransport=nethernet") {
		t.Fatalf("recreated without NetherNet: ports %+v opts %q", spec.ExtraPorts, spec.Env["JVM_OPTS"])
	}
}
