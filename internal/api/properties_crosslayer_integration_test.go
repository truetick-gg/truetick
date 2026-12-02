//go:build dbintegration

package api

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// deletedBeforeWrite is the rig's real cache with the server's row deleted
// right before a properties write reaches the store: a DeleteServer that
// landed after the RPC's ownership check (2026-09-23 review of B08's fix, M7).
type deletedBeforeWrite struct {
	Cache
	st *store.Store
	t  *testing.T
}

func (c deletedBeforeWrite) PatchServerProperties(ctx context.Context, id string, set map[string]string, clear []string, idle *int) (store.Server, error) {
	if _, err := c.st.DeleteServer(ctx, id); err != nil {
		c.t.Fatalf("delete %s: %v", id, err)
	}
	return c.Cache.PatchServerProperties(ctx, id, set, clear, idle)
}

// The whole chain on real Postgres: the UPDATE matches no row, the store
// returns pgx.ErrNoRows, registry.Cache passes it on, and the RPC answers
// NotFound rather than "internal error".
//
//	TEST_DATABASE_URL=... go test -tags dbintegration ./internal/api/ -run PropertiesCrossLayer
func TestPropertiesCrossLayerWriteToADeletedRowIsNotFound(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(svc *Service) error
	}{
		{"SetServerProperties", func(svc *Service) error {
			_, err := svc.SetServerProperties(ownerCtx("default"), &pb.SetServerPropertiesRequest{
				Id: "maple", Properties: map[string]string{"difficulty": "hard"},
			})
			return err
		}},
		{"SetWhitelistEnforced", func(svc *Service) error {
			_, err := svc.SetWhitelistEnforced(ownerCtx("default"), &pb.SetWhitelistEnforcedRequest{Id: "maple", Enforced: true})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCrossLayer(t)
			c.svc.cache = deletedBeforeWrite{Cache: c.cache, st: c.st, t: t}
			if err := tc.call(c.svc); status.Code(err) != codes.NotFound {
				t.Fatalf("err = %v, want NotFound — the row was deleted between the ownership check and the write", err)
			}
		})
	}
}

// Settings saves on real Postgres while another holder keeps the server's
// lifecycle lock for the whole test — a start's readiness loop, which is what
// the panel's 20 s timeout ran into (2026-09-23 review of B08, I1). Saves of
// different keys run at once, together with the Players tab's whitelist
// toggle: every call returns, and every key lands next to what the row already
// held. A whole-map write puts back a copy of the map read before the other
// writers' keys existed.
//
//	TEST_DATABASE_URL=... go test -tags dbintegration ./internal/api/ -run PropertiesCrossLayer
func TestPropertiesCrossLayerConcurrentSavesLandWhileTheLockIsHeld(t *testing.T) {
	c := newCrossLayer(t)
	ctx := context.Background()
	c.exec(t, `UPDATE servers SET properties = '{"level-name":"smp","white-list":"false"}'::jsonb, idle_timeout_minutes = 20 WHERE id = 'maple'`)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	c.svc.ctl = &blockingLockCtl{release: release}

	saves := []map[string]string{
		{"difficulty": "hard"}, {"gamemode": "creative"}, {"pvp": "false"},
		{"max-players": "42"}, {"view-distance": "12"}, {"allow-flight": "true"},
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, len(saves)+1)
	for _, p := range saves {
		wg.Add(1)
		go func(p map[string]string) {
			defer wg.Done()
			<-start
			if _, err := c.svc.SetServerProperties(ownerCtx("default"), &pb.SetServerPropertiesRequest{
				Id: "maple", Properties: p, IdleTimeoutMinutes: proto.Int32(20),
			}); err != nil {
				errs <- fmt.Errorf("save %v: %w", p, err)
			}
		}(p)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		// The server sleeps: no RCON, only the stored white-list changes.
		if _, err := c.svc.SetWhitelistEnforced(ownerCtx("default"), &pb.SetWhitelistEnforcedRequest{Id: "maple", Enforced: true}); err != nil {
			errs <- fmt.Errorf("whitelist toggle: %w", err)
		}
	}()
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the saves are still waiting after 20 s while the lifecycle lock is held elsewhere — the panel gives up at 20 s")
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	row, err := c.st.GetServer(ctx, "maple")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"level-name": "smp", "white-list": "true"}
	for _, p := range saves {
		for k, v := range p {
			want[k] = v
		}
	}
	if !reflect.DeepEqual(row.Properties, want) {
		t.Fatalf("stored properties = %v, want %v — every save's key, the toggle's white-list and the untouched level-name", row.Properties, want)
	}
	if row.IdleTimeoutMinutes != 20 {
		t.Fatalf("idle_timeout_minutes = %d, want 20", row.IdleTimeoutMinutes)
	}
}

// The idle timeout on real Postgres (2026-09-23 review of B08, I3): a request
// that leaves it out keeps the stored value; 0 and a number are written as
// before.
//
//	TEST_DATABASE_URL=... go test -tags dbintegration ./internal/api/ -run PropertiesCrossLayer
func TestPropertiesCrossLayerIdleTimeoutIsKeptWhenLeftOut(t *testing.T) {
	c := newCrossLayer(t)
	ctx := context.Background()
	c.exec(t, `UPDATE servers SET properties = '{"pvp":"false"}'::jsonb, idle_timeout_minutes = 30 WHERE id = 'maple'`)

	for _, step := range []struct {
		name string
		idle *int32
		want int
	}{
		{"left out", nil, 30},
		{"45", proto.Int32(45), 45},
		{"left out again", nil, 45},
		{"0: the node's global default", proto.Int32(0), 0},
	} {
		if _, err := c.svc.SetServerProperties(ownerCtx("default"), &pb.SetServerPropertiesRequest{
			Id: "maple", Properties: map[string]string{"difficulty": "hard"}, IdleTimeoutMinutes: step.idle,
		}); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		row, err := c.st.GetServer(ctx, "maple")
		if err != nil {
			t.Fatal(err)
		}
		if row.IdleTimeoutMinutes != step.want {
			t.Fatalf("%s: idle_timeout_minutes = %d, want %d", step.name, row.IdleTimeoutMinutes, step.want)
		}
		if row.Properties["pvp"] != "false" || row.Properties["difficulty"] != "hard" {
			t.Fatalf("%s: properties = %v", step.name, row.Properties)
		}
	}
}

// SetServerProperties as a patch, across the real layers (the crossLayer rig:
// Postgres, registry.Cache, api.Service). The row carries a legacy level-name
// — a nested folder written straight into the jsonb, as rows stored before B01
// refused path-like names can — and the patch never mentions it. The store
// applies the patch's keys to the jsonb in one UPDATE (since the 2026-09-23
// review of B08, I1; before, the merged object was written back whole); the
// unit tests (properties_patch_levelname_test.go) fake that write.
//
//	TEST_DATABASE_URL=... go test -tags dbintegration ./internal/api/ -run PropertiesCrossLayer
func TestPropertiesCrossLayerPatchKeepsALegacyLevelNameOnRealPostgres(t *testing.T) {
	c := newCrossLayer(t)
	ctx := context.Background()
	c.exec(t, `UPDATE servers SET properties = '{"level-name":"worlds/survival","gamemode":"survival","pvp":"false"}'::jsonb, idle_timeout_minutes = 20 WHERE id = 'maple'`)

	// A patch that leaves level-name out: applied, level-name kept as stored.
	if _, err := c.svc.SetServerProperties(ownerCtx("default"), &pb.SetServerPropertiesRequest{
		Id:                 "maple",
		Properties:         map[string]string{"gamemode": "creative", "pvp": ""},
		IdleTimeoutMinutes: proto.Int32(20),
	}); err != nil {
		t.Fatalf("patch without level-name on a legacy row: %v", err)
	}
	row, err := c.st.GetServer(ctx, "maple")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"level-name": "worlds/survival", "gamemode": "creative"}
	if !reflect.DeepEqual(row.Properties, want) {
		t.Fatalf("stored properties = %v, want %v — gamemode set, pvp cleared, level-name untouched", row.Properties, want)
	}
	if row.IdleTimeoutMinutes != 20 {
		t.Fatalf("idle_timeout_minutes = %d, want 20", row.IdleTimeoutMinutes)
	}

	// A patch that sets a different path-like level-name: refused, row unchanged.
	_, err = c.svc.SetServerProperties(ownerCtx("default"), &pb.SetServerPropertiesRequest{
		Id:                 "maple",
		Properties:         map[string]string{"level-name": "worlds/other", "gamemode": "adventure"},
		IdleTimeoutMinutes: proto.Int32(20),
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("new path-like level-name: want InvalidArgument, got %v", err)
	}
	row, err = c.st.GetServer(ctx, "maple")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(row.Properties, want) {
		t.Fatalf("a refused patch changed the row to %v, want %v", row.Properties, want)
	}
}
