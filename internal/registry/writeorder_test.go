package registry

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"mchost/internal/store"
)

// Write order (2026-09-23 review of B08, M1). A write-through method writes one
// row and then updates the cached Backend from that write: its returned row,
// its argument, or a re-read of the row. Two such calls on one server could
// commit A then B but update the cache B then A, and the cache then keeps A
// while the row says B until something else touches the server. The
// reconciler re-seeds the control node's idle monitor from this cache (plan and
// idle timeout: a metered server sleeping on the wrong timer is billed for it),
// the edge reads wake-on-join from it and admission counts its RAM.
//
// orderedStore produces exactly that interleaving. The first call of the store
// method named in holdOn does its work and then waits — up to a second — for
// the test's second write-through call to return before returning itself.
// Without a per-id lock the second call commits and updates the cache inside
// that wait, and the first then overwrites the cache with its older value.
// With the lock the second call cannot begin its write until the first has
// updated the cache, and the wait simply runs out.
type orderedStore struct {
	*memStore
	holdOn         string
	held           atomic.Bool
	firstDone      chan struct{} // closed once the held call has done its store work
	secondReturned chan struct{} // closed by the test once the second call has returned
}

func newOrderedStore(m *memStore, holdOn string) *orderedStore {
	return &orderedStore{memStore: m, holdOn: holdOn, firstDone: make(chan struct{}), secondReturned: make(chan struct{})}
}

func (s *orderedStore) hold(method string) {
	if method != s.holdOn || !s.held.CompareAndSwap(false, true) {
		return
	}
	close(s.firstDone)
	select {
	case <-s.secondReturned:
	case <-time.After(time.Second):
	}
}

func (s *orderedStore) PatchServerProperties(ctx context.Context, id string, set map[string]string, clear []string, idle *int) (store.Server, error) {
	r, err := s.memStore.PatchServerProperties(ctx, id, set, clear, idle)
	s.hold("PatchServerProperties")
	return r, err
}

func (s *orderedStore) SetServerProperties(ctx context.Context, id string, props map[string]string, idle int) (store.Server, error) {
	r, err := s.memStore.SetServerProperties(ctx, id, props, idle)
	s.hold("SetServerProperties")
	return r, err
}

func (s *orderedStore) SetServerPlan(ctx context.Context, id, plan string) (store.Server, error) {
	r, err := s.memStore.SetServerPlan(ctx, id, plan)
	s.hold("SetServerPlan")
	return r, err
}

func (s *orderedStore) SetServerRam(ctx context.Context, id string, ramMb int) (store.Server, error) {
	r, err := s.memStore.SetServerRam(ctx, id, ramMb)
	s.hold("SetServerRam")
	return r, err
}

func (s *orderedStore) ResizeServerWithCharge(ctx context.Context, eventID, note, accountID, serverID string, micros, listMicros int64, ramMb int) (store.Server, error) {
	r, err := s.memStore.ResizeServerWithCharge(ctx, eventID, note, accountID, serverID, micros, listMicros, ramMb)
	s.hold("ResizeServerWithCharge")
	return r, err
}

func (s *orderedStore) SetServerAlertWebhook(ctx context.Context, id, url string) (store.Server, error) {
	r, err := s.memStore.SetServerAlertWebhook(ctx, id, url)
	s.hold("SetServerAlertWebhook")
	return r, err
}

func (s *orderedStore) SetServerMotd(ctx context.Context, id, motd string) (store.Server, error) {
	r, err := s.memStore.SetServerMotd(ctx, id, motd)
	s.hold("SetServerMotd")
	return r, err
}

func (s *orderedStore) SetServerTypeVersion(ctx context.Context, id, typ, version string) (store.Server, error) {
	r, err := s.memStore.SetServerTypeVersion(ctx, id, typ, version)
	s.hold("SetServerTypeVersion")
	return r, err
}

func (s *orderedStore) SetWakeOnJoin(ctx context.Context, id string, enabled bool) (store.Server, error) {
	r, err := s.memStore.SetWakeOnJoin(ctx, id, enabled)
	s.hold("SetWakeOnJoin")
	return r, err
}

func (s *orderedStore) SetServerDiskQuota(ctx context.Context, id string, mb int64) (store.Server, error) {
	r, err := s.memStore.SetServerDiskQuota(ctx, id, mb)
	s.hold("SetServerDiskQuota")
	return r, err
}

func (s *orderedStore) SetQuotaExceeded(ctx context.Context, id string, exceeded bool) error {
	err := s.memStore.SetQuotaExceeded(ctx, id, exceeded)
	s.hold("SetQuotaExceeded")
	return err
}

func (s *orderedStore) SetServerDiskUsage(ctx context.Context, id string, mb int64) error {
	err := s.memStore.SetServerDiskUsage(ctx, id, mb)
	s.hold("SetServerDiskUsage")
	return err
}

func (s *orderedStore) SetServerAddr(ctx context.Context, id, addr string) (store.Server, error) {
	r, err := s.memStore.SetServerAddr(ctx, id, addr)
	s.hold("SetServerAddr")
	return r, err
}

func (s *orderedStore) CreateServer(ctx context.Context, srv store.Server) (store.Server, error) {
	r, err := s.memStore.CreateServer(ctx, srv)
	s.hold("CreateServer")
	return r, err
}

// GetServer is the re-read of the methods that put the whole row back into
// the cache after their write (repushSpec, SetBedrockCrossplay,
// SetExternalBackend): held after the read, its result is the older row.
func (s *orderedStore) GetServer(ctx context.Context, id string) (store.Server, error) {
	r, err := s.memStore.GetServer(ctx, id)
	s.hold("GetServer")
	return r, err
}

// orderCase is one pair of write-through calls on the same server. first is
// held inside the store method holdOn; agree reports how the cached Backend
// differs from the stored row once both calls have returned ("" = it agrees).
type orderCase struct {
	name, holdOn, id string
	first, second    func(ctx context.Context, c *Cache) error
	agree            func(b Backend, row store.Server) string
}

func patchIdle(id string, maxPlayers string, idle int) func(ctx context.Context, c *Cache) error {
	return func(ctx context.Context, c *Cache) error {
		_, err := c.PatchServerProperties(ctx, id, map[string]string{"max-players": maxPlayers}, nil, &idle)
		return err
	}
}

func agreeOnPropsFields(b Backend, row store.Server) string {
	if b.IdleTimeoutMinutes != row.IdleTimeoutMinutes || b.MaxPlayers != maxPlayersFromProps(row.Properties) {
		return fmt.Sprintf("cached idle %d / max-players %d, stored idle %d / max-players %d",
			b.IdleTimeoutMinutes, b.MaxPlayers, row.IdleTimeoutMinutes, maxPlayersFromProps(row.Properties))
	}
	return ""
}

func orderCases() []orderCase {
	const hookA, hookB = "https://discord.com/api/webhooks/1/a", "https://discord.com/api/webhooks/1/b"
	return []orderCase{
		{
			name: "PatchServerProperties", holdOn: "PatchServerProperties", id: "s1",
			first: patchIdle("s1", "30", 15), second: patchIdle("s1", "50", 45),
			agree: agreeOnPropsFields,
		},
		{
			name: "SetServerProperties", holdOn: "SetServerProperties", id: "s1",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerProperties(ctx, "s1", map[string]string{"max-players": "30"}, 15)
				return err
			},
			second: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerProperties(ctx, "s1", map[string]string{"max-players": "50"}, 45)
				return err
			},
			agree: agreeOnPropsFields,
		},
		{
			name: "SetServerPlan", holdOn: "SetServerPlan", id: "s1",
			first: func(ctx context.Context, c *Cache) error { _, err := c.SetServerPlan(ctx, "s1", "metered"); return err },
			second: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerPlan(ctx, "s1", "flat")
				return err
			},
			agree: func(b Backend, row store.Server) string {
				if b.Plan != row.Plan {
					return fmt.Sprintf("cached plan %q, stored %q", b.Plan, row.Plan)
				}
				return ""
			},
		},
		{
			name: "SetServerRam", holdOn: "SetServerRam", id: "s1",
			first:  func(ctx context.Context, c *Cache) error { _, err := c.SetServerRam(ctx, "s1", 8192); return err },
			second: func(ctx context.Context, c *Cache) error { _, err := c.SetServerRam(ctx, "s1", 6144); return err },
			agree:  agreeOnRam,
		},
		{
			name: "ResizeServerWithCharge", holdOn: "ResizeServerWithCharge", id: "s1",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.ResizeServerWithCharge(ctx, "flat-resize:s1:1", "resize", "acc-1", "s1", 0, 0, 8192)
				return err
			},
			second: func(ctx context.Context, c *Cache) error {
				_, err := c.ResizeServerWithCharge(ctx, "flat-resize:s1:2", "resize", "acc-1", "s1", 0, 0, 6144)
				return err
			},
			agree: agreeOnRam,
		},
		{
			name: "SetServerAlertWebhook", holdOn: "SetServerAlertWebhook", id: "s1",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerAlertWebhook(ctx, "s1", hookA)
				return err
			},
			second: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerAlertWebhook(ctx, "s1", hookB)
				return err
			},
			agree: func(b Backend, row store.Server) string {
				if b.AlertWebhookURL != row.AlertWebhookURL {
					return fmt.Sprintf("cached webhook %q, stored %q", b.AlertWebhookURL, row.AlertWebhookURL)
				}
				return ""
			},
		},
		{
			name: "SetServerMotd", holdOn: "SetServerMotd", id: "s1",
			first:  func(ctx context.Context, c *Cache) error { _, err := c.SetServerMotd(ctx, "s1", "First"); return err },
			second: func(ctx context.Context, c *Cache) error { _, err := c.SetServerMotd(ctx, "s1", "Second"); return err },
			agree: func(b Backend, row store.Server) string {
				if b.MOTD != row.Motd {
					return fmt.Sprintf("cached MOTD %q, stored %q", b.MOTD, row.Motd)
				}
				return ""
			},
		},
		{
			name: "SetServerTypeVersion", holdOn: "SetServerTypeVersion", id: "s1",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerTypeVersion(ctx, "s1", "FABRIC", "1.21.4")
				return err
			},
			second: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerTypeVersion(ctx, "s1", "PAPER", "1.21.4")
				return err
			},
			agree: func(b Backend, row store.Server) string {
				if b.Modded != moddedServer(row) || b.ProxyProtoCapable != paperFamilyType(row) {
					return fmt.Sprintf("cached modded=%v proxy=%v, stored type %q", b.Modded, b.ProxyProtoCapable, row.Type)
				}
				return ""
			},
		},
		{
			name: "SetWakeOnJoin", holdOn: "SetWakeOnJoin", id: "s1",
			first:  func(ctx context.Context, c *Cache) error { _, err := c.SetWakeOnJoin(ctx, "s1", true); return err },
			second: func(ctx context.Context, c *Cache) error { _, err := c.SetWakeOnJoin(ctx, "s1", false); return err },
			agree: func(b Backend, row store.Server) string {
				if b.WakeOnJoin != row.WakeOnJoin {
					return fmt.Sprintf("cached wake-on-join %v, stored %v", b.WakeOnJoin, row.WakeOnJoin)
				}
				return ""
			},
		},
		{
			name: "SetServerDiskQuota", holdOn: "SetServerDiskQuota", id: "s1",
			first:  func(ctx context.Context, c *Cache) error { _, err := c.SetServerDiskQuota(ctx, "s1", 1000); return err },
			second: func(ctx context.Context, c *Cache) error { _, err := c.SetServerDiskQuota(ctx, "s1", 2000); return err },
			agree: func(b Backend, row store.Server) string {
				if b.DiskQuotaMB != row.DiskQuotaMB {
					return fmt.Sprintf("cached disk quota %d, stored %d", b.DiskQuotaMB, row.DiskQuotaMB)
				}
				return ""
			},
		},
		{
			name: "SetQuotaExceeded", holdOn: "SetQuotaExceeded", id: "s1",
			first:  func(ctx context.Context, c *Cache) error { return c.SetQuotaExceeded(ctx, "s1", true) },
			second: func(ctx context.Context, c *Cache) error { return c.SetQuotaExceeded(ctx, "s1", false) },
			agree: func(b Backend, row store.Server) string {
				if b.QuotaExceeded != row.QuotaExceeded {
					return fmt.Sprintf("cached quota-exceeded %v, stored %v", b.QuotaExceeded, row.QuotaExceeded)
				}
				return ""
			},
		},
		{
			name: "SetServerDiskUsage", holdOn: "SetServerDiskUsage", id: "s1",
			first:  func(ctx context.Context, c *Cache) error { return c.SetServerDiskUsage(ctx, "s1", 100) },
			second: func(ctx context.Context, c *Cache) error { return c.SetServerDiskUsage(ctx, "s1", 200) },
			agree: func(b Backend, row store.Server) string {
				if b.DiskUsageMB == nil || row.DiskUsageMB == nil || *b.DiskUsageMB != *row.DiskUsageMB {
					return fmt.Sprintf("cached disk usage %v, stored %v", derefMB(b.DiskUsageMB), derefMB(row.DiskUsageMB))
				}
				return ""
			},
		},
		{
			name: "SetAddr", holdOn: "SetServerAddr", id: "s1",
			first:  func(ctx context.Context, c *Cache) error { return c.SetAddr(ctx, "s1", "10.0.0.1:25001") },
			second: func(ctx context.Context, c *Cache) error { return c.SetAddr(ctx, "s1", "10.0.0.2:25002") },
			agree: func(b Backend, row store.Server) string {
				if b.Addr != row.Addr {
					return fmt.Sprintf("cached addr %q, stored %q", b.Addr, row.Addr)
				}
				return ""
			},
		},
		// A patch that reaches a row CreateServer has inserted but not cached
		// yet: its mirror finds nothing to update, and CreateServer then caches
		// the row as inserted.
		{
			name: "CreateServer then PatchServerProperties", holdOn: "CreateServer", id: "s2",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.CreateServer(ctx, store.Server{ID: "s2", Hostname: "s2.example.gg", Container: "mc_s2", NodeID: "eu-1", AccountID: "acc-1", Type: "PAPER"})
				return err
			},
			second: patchIdle("s2", "50", 45),
			agree:  agreeOnPropsFields,
		},
		// Re-read-and-put methods: the row they put back was read before the
		// patch committed.
		{
			name: "SetBedrockCrossplay then PatchServerProperties", holdOn: "GetServer", id: "s1",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.SetBedrockCrossplay(ctx, "s1", true)
				return err
			},
			second: patchIdle("s1", "50", 45),
			agree:  agreeOnPropsFields,
		},
		{
			name: "SetExternalBackend then PatchServerProperties", holdOn: "GetServer", id: "s1",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.SetExternalBackend(ctx, "s1", true, 30000, 30010)
				return err
			},
			second: patchIdle("s1", "50", 45),
			agree:  agreeOnPropsFields,
		},
		{
			name: "SetServerSftp (repushSpec) then PatchServerProperties", holdOn: "GetServer", id: "s1",
			first: func(ctx context.Context, c *Cache) error {
				_, err := c.SetServerSftp(ctx, "s1", true, "hash")
				return err
			},
			second: patchIdle("s1", "50", 45),
			agree:  agreeOnPropsFields,
		},
	}
}

func agreeOnRam(b Backend, row store.Server) string {
	if b.RamMB != row.RamMB {
		return fmt.Sprintf("cached RAM %d MB, stored %d MB", b.RamMB, row.RamMB)
	}
	return ""
}

func derefMB(p *int64) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

// Once both calls have returned, the cached Backend agrees with the row: the
// cache ends on the write that committed last.
func TestWriteThroughCacheEndsOnTheLastCommit(t *testing.T) {
	for _, tc := range orderCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := newOrderedStore(specRepushFixture(), tc.holdOn)
			c, err := New(ctx, st)
			if err != nil {
				t.Fatal(err)
			}

			errs := make(chan error, 2)
			go func() { errs <- tc.first(ctx, c) }()
			select {
			case <-st.firstDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("the first call never reached %s", tc.holdOn)
			}
			go func() {
				err := tc.second(ctx, c)
				close(st.secondReturned)
				errs <- err
			}()
			for i := 0; i < 2; i++ {
				if err := <-errs; err != nil {
					t.Fatalf("write-through call: %v", err)
				}
			}

			b, ok := c.ResolveByID(tc.id)
			if !ok {
				t.Fatalf("%s is not in the cache", tc.id)
			}
			if msg := tc.agree(b, st.m[tc.id]); msg != "" {
				t.Fatalf("the cache kept an older write than the row holds: %s", msg)
			}
		})
	}
}
