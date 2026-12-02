package registry

import (
	"context"
	"errors"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// tri-02 (B07): an agent node is DB-less, and wake-on-join there starts the
// container from the agent's OWN copy of the spec (PreStart ->
// EnsureCurrent(agentStore.Spec(id))). That copy moves only on a "put" cache
// event (WatchServers re-reads the row and sends it), a reconnect snapshot, or
// a panel Start/Restart. These seven setters wrote the store and this cache
// and emitted nothing, so a sleeping server switched flat->metered woke on its
// agent still seeded as flat (never idled, billed metered around the clock),
// and a resized one woke with the old memory limit while billed for the new.

// specRepushFixture is one hibernated flat server on agent node eu-1, with
// every field the setters below write set to a value none of them writes.
func specRepushFixture() *memStore {
	return &memStore{m: map[string]store.Server{
		"s1": {
			ID: "s1", Hostname: "s1.example.gg", Container: "mc_s1", NodeID: "eu-1",
			AccountID: "acc-1", State: "hibernated", Plan: "flat", RamMB: 4096,
			Motd: "Old MOTD", Properties: map[string]string{"max-players": "20"},
			Type: "PAPER", Version: "1.21.1",
		},
	}}
}

// specSetterCase drives one setter of a ServerSpec field. backend reports
// whether a put's Backend carries the value call wrote (the fields Backend
// mirrors); row reports whether the row WatchServers re-reads for that put —
// the spec the agent actually receives — carries it.
type specSetterCase struct {
	name    string
	call    func(ctx context.Context, c *Cache) error
	backend func(b Backend) bool
	row     func(s store.Server) bool
}

func specSetterCases() []specSetterCase {
	const hook = "https://discord.com/api/webhooks/1/new"
	return []specSetterCase{
		{
			name: "SetServerPlan",
			call: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerPlan(ctx, "s1", "metered")
				return err
			},
			backend: func(b Backend) bool { return b.Plan == "metered" },
			row:     func(s store.Server) bool { return s.Plan == "metered" },
		},
		{
			name: "SetServerRam",
			call: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerRam(ctx, "s1", 8192)
				return err
			},
			backend: func(b Backend) bool { return b.RamMB == 8192 },
			row:     func(s store.Server) bool { return s.RamMB == 8192 },
		},
		{
			name: "ResizeServerWithCharge",
			call: func(ctx context.Context, c *Cache) error {
				_, err := c.ResizeServerWithCharge(ctx, "flat-resize:s1:1", "resize 4096→8192 MB", "acc-1", "s1", 200_000, 200_000, 8192)
				return err
			},
			backend: func(b Backend) bool { return b.RamMB == 8192 },
			row:     func(s store.Server) bool { return s.RamMB == 8192 },
		},
		{
			name: "SetServerMotd",
			call: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerMotd(ctx, "s1", "New MOTD")
				return err
			},
			backend: func(b Backend) bool { return b.MOTD == "New MOTD" },
			row:     func(s store.Server) bool { return s.Motd == "New MOTD" },
		},
		{
			name: "SetServerProperties",
			call: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerProperties(ctx, "s1", map[string]string{"max-players": "42"}, 15)
				return err
			},
			backend: func(b Backend) bool { return b.MaxPlayers == 42 && b.IdleTimeoutMinutes == 15 },
			row: func(s store.Server) bool {
				return s.Properties["max-players"] == "42" && s.IdleTimeoutMinutes == 15
			},
		},
		{
			// The key-level write the API uses (2026-09-23 review of B08, I1):
			// the same spec push as SetServerProperties.
			name: "PatchServerProperties",
			call: func(ctx context.Context, c *Cache) error {
				idle := 15
				_, err := c.PatchServerProperties(ctx, "s1", map[string]string{"max-players": "42"}, nil, &idle)
				return err
			},
			backend: func(b Backend) bool { return b.MaxPlayers == 42 && b.IdleTimeoutMinutes == 15 },
			row: func(s store.Server) bool {
				return s.Properties["max-players"] == "42" && s.IdleTimeoutMinutes == 15
			},
		},
		{
			name: "SetServerTypeVersion",
			call: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerTypeVersion(ctx, "s1", "FABRIC", "1.21.4")
				return err
			},
			// Backend carries no type/version, only what they derive: a Fabric
			// core is modded and cannot read a PROXY v2 header.
			backend: func(b Backend) bool { return b.Modded && !b.ProxyProtoCapable },
			row:     func(s store.Server) bool { return s.Type == "FABRIC" && s.Version == "1.21.4" },
		},
		{
			name: "SetServerAlertWebhook",
			call: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerAlertWebhook(ctx, "s1", hook)
				return err
			},
			backend: func(b Backend) bool { return b.AlertWebhookURL == hook },
			row:     func(s store.Server) bool { return s.AlertWebhookURL == hook },
		},
	}
}

// drainPuts drains ch and returns every "put" event for id, in order.
func drainPuts(ch <-chan CacheEvent, id string) []CacheEvent {
	var out []CacheEvent
	for {
		select {
		case ev := <-ch:
			if ev.Kind == "put" && ev.ID == id {
				out = append(out, ev)
			}
		default:
			return out
		}
	}
}

// Every setter of a ServerSpec field must emit a put for the server, to its
// own node's subscription (the owning agent's WatchServers stream), carrying
// the value it just wrote.
func TestSpecFieldSettersEmitPutWithNewValue(t *testing.T) {
	for _, tc := range specSetterCases() {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c, err := New(ctx, specRepushFixture())
			if err != nil {
				t.Fatal(err)
			}
			ch, cancel := c.Subscribe("eu-1")
			defer cancel()

			if err := tc.call(ctx, c); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			puts := drainPuts(ch, "s1")
			if len(puts) == 0 {
				t.Fatalf("%s emitted no put for s1: the eu-1 agent keeps its old spec and wakes the server from it", tc.name)
			}
			for _, ev := range puts {
				if !tc.backend(ev.Backend) {
					t.Fatalf("%s: put carries %+v, want the value just written", tc.name, ev.Backend)
				}
			}
			row, ok := c.GetServer(ctx, "s1")
			if !ok || !tc.row(row) {
				t.Fatalf("%s: the row WatchServers re-reads for the put is %+v (ok=%v), want the value just written", tc.name, row, ok)
			}
		})
	}
}

// failStateWrites is memStore with every SetServerState write failing: the
// path on which Cache.SetState deliberately leaves its in-memory State ahead
// of the row, because capacity admission counts the cache (see SetState).
type failStateWrites struct{ *memStore }

func (failStateWrites) SetServerState(context.Context, string, string) (store.Server, error) {
	return store.Server{}, errors.New("state write failed")
}

// A spec push must not touch the runtime state. These setters also run on
// running and starting servers, and the agent applies a PUT's state to its own
// store (cmd/controlplane applyWatchEvent) — the echo that caused the
// 2026-07-27 livelock (see clustersvc TestHeartbeatSkipsUnchangedState). A push
// built by re-reading the row would revert a reservation this cache holds
// ahead of the row, un-count the server from admission, and push that stale
// state to the agent.
func TestSpecFieldSettersKeepCachedRuntimeState(t *testing.T) {
	for _, tc := range specSetterCases() {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c, err := New(ctx, failStateWrites{specRepushFixture()})
			if err != nil {
				t.Fatal(err)
			}
			// A wake reserved s1 in the cache; the row still says hibernated.
			c.SetState("s1", lifecycle.StateStarting)
			ch, cancel := c.Subscribe("eu-1")
			defer cancel()

			if err := tc.call(ctx, c); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			if rec, _ := c.Get("s1"); rec.State != lifecycle.StateStarting {
				t.Fatalf("%s: cached state = %v, want starting: the setter reverted the reservation to the row's state", tc.name, rec.State)
			}
			if n, _ := c.RunningAllocationForNode("eu-1"); n != 1 {
				t.Fatalf("%s: eu-1 admission counts %d active servers, want 1 (s1 is starting)", tc.name, n)
			}
			puts := drainPuts(ch, "s1")
			if len(puts) == 0 {
				t.Fatalf("%s emitted no put for s1", tc.name)
			}
			for _, ev := range puts {
				if ev.Backend.State != lifecycle.StateStarting {
					t.Fatalf("%s: put carries state %v, want starting: the agent would apply that stale state", tc.name, ev.Backend.State)
				}
			}
		})
	}
}
