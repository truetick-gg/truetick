package registry_test

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/registry"
	"mchost/internal/store"
)

// wireStream is the node's end of WatchServers: it keeps every event sent.
// WatchServers uses only Send and Context; the embedded ServerStream is nil.
type wireStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent []*clusterv1.ServerSliceEvent
}

func (w *wireStream) Send(ev *clusterv1.ServerSliceEvent) error {
	w.sent = append(w.sent, ev)
	return nil
}

func (w *wireStream) Context() context.Context { return w.ctx }

// replaySource is the real cache as WatchServers reads it, with the live
// deltas replaced by the events one setter call already emitted and no
// connect snapshot. Replaying them keeps the conversion on this goroutine:
// nothing reads the store while a setter writes it.
type replaySource struct {
	*registry.Cache
	events []registry.CacheEvent
}

func (replaySource) ListForNode(string) []lifecycle.ServerRecord { return nil }

func (r replaySource) Subscribe(string) (<-chan registry.CacheEvent, func()) {
	ch := make(chan registry.CacheEvent, len(r.events))
	for _, ev := range r.events {
		ch <- ev
	}
	close(ch)
	return ch, func() {}
}

// specPushRows is s1, a sleeping server on agent node eu-1, and px, the
// Velocity proxy of network net-1 on the same node, whose spec a network
// change re-sends too. Every value a case writes differs from these.
func specPushRows() map[string]store.Server {
	return map[string]store.Server{
		"s1": {
			ID: "s1", Hostname: "s1.example.gg", Container: "mc_s1", NodeID: "eu-1",
			AccountID: "acc-1", State: "hibernated", Plan: "flat", RamMB: 4096,
			Motd: "Old MOTD", Properties: map[string]string{"max-players": "20"},
			Type: "PAPER", Version: "1.21.1", HostnameAliases: []string{"old.example.gg"},
		},
		"px": {
			ID: "px", Hostname: "px.example.gg", Container: "mc_px", NodeID: "eu-1",
			AccountID: "acc-1", State: "hibernated", Type: "VELOCITY", NetworkID: "net-1",
		},
	}
}

// wirePUTs runs call on a cache over specPushRows (after prep, if any, on the
// store) and returns the PUTs WatchServers sends the nodes for it.
func wirePUTs(t *testing.T, prep func(ctx context.Context, st registry.ServerStore), call func(ctx context.Context, c *registry.Cache) error) []*clusterv1.ServerSliceEvent {
	t.Helper()
	ctx := context.Background()
	st := registry.NewMemStoreForTest(specPushRows())
	if prep != nil {
		prep(ctx, st)
	}
	c, err := registry.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := c.Subscribe("") // every node: a flip or a rename also talks to another one
	if err := call(ctx, c); err != nil {
		cancel()
		t.Fatalf("call: %v", err)
	}
	var events []registry.CacheEvent
	for drained := false; !drained; {
		select {
		case ev := <-ch:
			events = append(events, ev)
		default:
			drained = true
		}
	}
	cancel()

	stream := &wireStream{ctx: ctx}
	srv := clustersvc.NewControlServer(nil, nil, nil, replaySource{Cache: c, events: events}, nil, nil, nil)
	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil {
		t.Fatalf("WatchServers: %v", err)
	}
	var puts []*clusterv1.ServerSliceEvent
	for _, ev := range stream.sent {
		if ev.Kind == clusterv1.ServerSliceEvent_PUT {
			puts = append(puts, ev)
		}
	}
	return puts
}

// A spec push for a server the node already holds must reach it with no
// state. The agent applies a PUT's state over its own (cmd/controlplane
// applyWatchEvent), and the control plane's copy lags the agent by design: the
// agent reports only RUNNING and HIBERNATED as they happen, and a start's
// STARTING, a failed start and every install state reach the control plane
// with the next heartbeat, up to 10 s later. A setter run in that window
// (B07's seven — MOTD, properties, the alert webhook, plan, RAM, resize,
// version — or any other spec push) put the lagging state back on the agent:
// a booting server fell out of the node's admission count, a finished install
// was read as orphaned and its container removed, and a live server whose
// RUNNING report had not landed was stopped by the reconciler (final review
// 2026-09-23, B07-state-echo). The agent keeps its own state on a PUT without
// one, and the heartbeat carries it back.
//
// A PUT keeps its state only where the node may not hold the server yet: the
// connect snapshot (TestWatchServersInitialSnapshot), a new server, the node
// flip and a rename, which all hand the node an id it has not seen.
func TestSpecPushesReachTheNodeWithoutState(t *testing.T) {
	const hook = "https://discord.com/api/webhooks/1/new"
	addDomain := func(ctx context.Context, st registry.ServerStore) {
		if _, err := st.AddServerDomain(ctx, store.ServerDomain{Domain: "play.example.com", ServerID: "s1", AccountID: "acc-1", State: store.DomainPending}); err != nil {
			panic(err)
		}
	}
	attach := func(ctx context.Context, st registry.ServerStore) {
		if err := st.SetServerNetwork(ctx, "s1", "net-1", false); err != nil {
			panic(err)
		}
	}
	cases := []struct {
		name string
		prep func(ctx context.Context, st registry.ServerStore)
		call func(ctx context.Context, c *registry.Cache) error
	}{
		// B07: the spec-field setters (Cache.mirrorAndPush).
		{"SetServerPlan", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerPlan(ctx, "s1", "metered")
			return err
		}},
		{"SetServerRam", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerRam(ctx, "s1", 8192)
			return err
		}},
		{"ResizeServerWithCharge", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.ResizeServerWithCharge(ctx, "flat-resize:s1:1", "resize 4096→8192 MB", "acc-1", "s1", 200_000, 200_000, 8192)
			return err
		}},
		{"SetServerAlertWebhook", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerAlertWebhook(ctx, "s1", hook)
			return err
		}},
		{"SetServerMotd", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerMotd(ctx, "s1", "New MOTD")
			return err
		}},
		{"SetServerProperties", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerProperties(ctx, "s1", map[string]string{"max-players": "42"}, 15)
			return err
		}},
		{"PatchServerProperties", nil, func(ctx context.Context, c *registry.Cache) error {
			idle := 15
			_, err := c.PatchServerProperties(ctx, "s1", map[string]string{"max-players": "42"}, nil, &idle)
			return err
		}},
		{"SetServerTypeVersion", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerTypeVersion(ctx, "s1", "FABRIC", "1.21.4")
			return err
		}},
		{"SetWakeOnJoin", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetWakeOnJoin(ctx, "s1", false)
			return err
		}},
		// repushSpec: ports, SFTP, the network fan-out.
		{"SetServerSftp", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerSftp(ctx, "s1", true, "hash")
			return err
		}},
		{"AddServerPort", nil, func(ctx context.Context, c *registry.Cache) error {
			return c.AddServerPort(ctx, store.ServerPort{ServerID: "s1", Slot: 1, Proto: "udp", ContainerPort: 24454, Label: "voice"})
		}},
		{"DeleteServerPort", func(ctx context.Context, st registry.ServerStore) {
			if err := st.AddServerPort(ctx, store.ServerPort{ServerID: "s1", Slot: 1, Proto: "udp", ContainerPort: 24454}); err != nil {
				panic(err)
			}
		}, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.DeleteServerPort(ctx, "s1", 1)
			return err
		}},
		{"RepushServerSpecs", nil, func(ctx context.Context, c *registry.Cache) error {
			c.RepushServerSpecs(ctx, []string{"s1"})
			return nil
		}},
		{"AttachServerToNetwork", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.AttachServerToNetwork(ctx, "s1", "net-1", false, 40000, 40010)
			return err
		}},
		{"DetachAllFromNetwork", attach, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.DetachAllFromNetwork(ctx, "net-1")
			return err
		}},
		{"DeleteNetworkCascade", attach, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.DeleteNetworkCascade(ctx, "net-1", "acc-1")
			return err
		}},
		{"ResendServerSpecs", nil, func(ctx context.Context, c *registry.Cache) error {
			c.ResendServerSpecs([]string{"s1"})
			return nil
		}},
		// The other pushes for a server the node holds.
		{"SetServerNetwork", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerNetwork(ctx, "s1", "net-1", true)
			return err
		}},
		{"SetBedrockCrossplay", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetBedrockCrossplay(ctx, "s1", true)
			return err
		}},
		{"SetExternalBackend", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetExternalBackend(ctx, "s1", true, 30000, 30010)
			return err
		}},
		{"UpdateHostname", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.UpdateHostname(ctx, "s1", "s1b.example.gg", []string{"s1.example.gg"})
			return err
		}},
		{"ReleaseNameHold", nil, func(ctx context.Context, c *registry.Cache) error {
			released, _, err := c.ReleaseNameHold(ctx, "old", "s1")
			if err == nil && !released {
				return errors.New("the fixture's hold on \"old\" was not released")
			}
			return err
		}},
		{"AddServerDomain", nil, func(ctx context.Context, c *registry.Cache) error {
			_, err := c.AddServerDomain(ctx, store.ServerDomain{Domain: "play.example.com", ServerID: "s1", AccountID: "acc-1", State: store.DomainPending})
			return err
		}},
		{"SetServerDomainState", addDomain, func(ctx context.Context, c *registry.Cache) error {
			return c.SetServerDomainState(ctx, "s1", "play.example.com", store.DomainVerified, "")
		}},
		{"RemoveServerDomain", addDomain, func(ctx context.Context, c *registry.Cache) error {
			return c.RemoveServerDomain(ctx, "s1", "play.example.com")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			puts := wirePUTs(t, tc.prep, tc.call)
			sawS1 := false
			for _, ev := range puts {
				sawS1 = sawS1 || ev.Spec.GetId() == "s1"
				if ev.State != "" {
					t.Errorf("%s: the PUT of %s carries state %q; the agent would apply it over its own", tc.name, ev.Spec.GetId(), ev.State)
				}
			}
			if !sawS1 {
				t.Fatalf("%s sent no PUT for s1 (%d PUTs): the agent keeps its old spec", tc.name, len(puts))
			}
		})
	}
}

// The contrast: where the node may not hold the server yet, the PUT still
// carries the state it needs to start from.
func TestPutsForAnIdNewToTheNodeKeepTheirState(t *testing.T) {
	cases := []struct {
		name string
		id   string
		call func(ctx context.Context, c *registry.Cache) error
	}{
		{"CreateServer", "s2", func(ctx context.Context, c *registry.Cache) error {
			_, err := c.CreateServer(ctx, store.Server{ID: "s2", Hostname: "s2.example.gg", Container: "mc_s2", NodeID: "eu-1", AccountID: "acc-1", Type: "PAPER"})
			return err
		}},
		{"SetServerNode", "s1", func(ctx context.Context, c *registry.Cache) error {
			_, err := c.SetServerNode(ctx, "s1", "eu-2")
			return err
		}},
		{"RenameServer", "s1new", func(ctx context.Context, c *registry.Cache) error {
			_, err := c.RenameServer(ctx, store.RenameParams{OldID: "s1", NewID: "s1new", NewHostname: "s1new.example.gg"})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got *clusterv1.ServerSliceEvent
			for _, ev := range wirePUTs(t, nil, tc.call) {
				if ev.Spec.GetId() == tc.id {
					got = ev
				}
			}
			if got == nil {
				t.Fatalf("%s sent no PUT for %s", tc.name, tc.id)
			}
			if got.State != "hibernated" {
				t.Fatalf("%s: the PUT of %s carries state %q, want the cache's hibernated", tc.name, tc.id, got.State)
			}
		})
	}
}
