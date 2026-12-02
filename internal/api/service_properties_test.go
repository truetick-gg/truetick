package api

import (
	"context"
	"os"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// SetServerProperties is a partial update (best-hosting review 2026-09-22,
// srv-01 / tri-01 / comm-11). It used to REPLACE the stored map with whatever
// the caller sent, and the panel sent the map it had loaded with the page: every
// Settings save deleted level-name (not a Settings field, written by Worlds and
// by world import) and wrote the whitelist back to its page-load value (written
// by the Players tab through the same map).

func TestSetPropertiesKeepsLevelNameAfterSetActiveWorld(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	fr := &worldsRouter{}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path == "smp/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	s := worldsSvc(fc, fr)

	if _, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "smp"}); err != nil {
		t.Fatalf("SetActiveWorld: %v", err)
	}
	if _, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"difficulty": "hard"},
	}); err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}

	stored := fc.m["s1"].Properties
	if stored["level-name"] != "smp" {
		t.Fatalf("level-name = %q, want smp — a save that never mentions level-name must not switch the active world back to \"world\"", stored["level-name"])
	}
	if stored["difficulty"] != "hard" {
		t.Fatalf("difficulty = %q, want hard", stored["difficulty"])
	}
}

func TestSetPropertiesKeepsWhitelistAfterToggle(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	fr := &playersRouter{}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on a sleeping server (cmd=%q)", cmd)
		return "", nil
	}
	s := playersSvc(fc, fr)

	if _, err := s.SetWhitelistEnforced(ownerCtx("acct"), &pb.SetWhitelistEnforcedRequest{Id: "s1", Enforced: true}); err != nil {
		t.Fatalf("SetWhitelistEnforced: %v", err)
	}
	if _, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"difficulty": "hard"},
	}); err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}

	if got := fc.m["s1"].Properties["white-list"]; got != "true" {
		t.Fatalf("white-list = %q, want true — a save that never mentions white-list must not undo the Players tab's toggle", got)
	}
}

func TestSetPropertiesEmptyValueClears(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"pvp": "false", "difficulty": "hard"}}
	s := playersSvc(fc, &fakeRouter{})

	if _, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"pvp": ""},
	}); err != nil {
		t.Fatalf("SetServerProperties(pvp=\"\"): %v", err)
	}

	stored := fc.m["s1"].Properties
	if v, ok := stored["pvp"]; ok {
		t.Fatalf("pvp = %q still stored, want the key cleared", v)
	}
	if stored["difficulty"] != "hard" {
		t.Fatalf("difficulty = %q, want hard — clearing one key must leave the others", stored["difficulty"])
	}
}

func TestSetPropertiesRejectsClearingAnUnknownKey(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	s := playersSvc(fc, &fakeRouter{})

	_, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"not-a-prop": ""},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("clear an unknown key: want InvalidArgument, got %v", err)
	}
}

// "" would recreate by request the state this fix removes: the stored
// level-name gone, the API reporting "world" active, the real world offered
// for deletion while the server keeps loading it (itzg leaves server.properties
// alone once LEVEL is unset). Switching worlds is SetActiveWorld's job.
func TestSetPropertiesRefusesClearingLevelName(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"level-name": "smp", "pvp": "false"}}
	s := playersSvc(fc, &fakeRouter{})

	_, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"level-name": "", "pvp": "true"},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("clear level-name: want InvalidArgument, got %v", err)
	}
	got := fc.m["s1"].Properties
	if got["level-name"] != "smp" || got["pvp"] != "false" {
		t.Fatalf("properties = %v, want the refused patch to change nothing", got)
	}
}

// Only the idle timeout: the panel sends exactly this when "Hibernate after N
// minutes empty" is the one field changed.
func TestSetPropertiesWithNoPropertiesKeepsTheMap(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"pvp": "false", "level-name": "smp"}}
	s := playersSvc(fc, &fakeRouter{})

	if _, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{Id: "s1", IdleTimeoutMinutes: proto.Int32(30)}); err != nil {
		t.Fatalf("SetServerProperties(idle only): %v", err)
	}

	got := fc.m["s1"]
	if got.Properties["pvp"] != "false" || got.Properties["level-name"] != "smp" || len(got.Properties) != 2 {
		t.Fatalf("properties = %v, want them unchanged", got.Properties)
	}
	if got.IdleTimeoutMinutes != 30 {
		t.Fatalf("idle = %d, want 30", got.IdleTimeoutMinutes)
	}
}

// Only properties: the SDK's setProperties and the MCP set_server_properties
// tool both treat idleTimeoutMinutes as optional, and a call that leaves it out
// must not touch the owner's idle timeout (2026-09-23 review of B08, I3).
// Before, the field could not be absent: the zero value was written, which
// means the node's global default — the server then slept on the default
// instead of the owner's own choice, and billed awake minutes to match.
func TestSetPropertiesWithoutIdleKeepsTheStoredTimeout(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"pvp": "false"}, IdleTimeoutMinutes: 30}
	s := playersSvc(fc, &fakeRouter{})

	if _, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"difficulty": "hard"},
	}); err != nil {
		t.Fatalf("SetServerProperties(properties only): %v", err)
	}

	got := fc.m["s1"]
	if got.IdleTimeoutMinutes != 30 {
		t.Fatalf("idle = %d, want the stored 30 — the request did not mention the timeout", got.IdleTimeoutMinutes)
	}
	if got.Properties["difficulty"] != "hard" || got.Properties["pvp"] != "false" {
		t.Fatalf("properties = %v, want difficulty=hard applied and pvp=false kept", got.Properties)
	}
}

// A given timeout behaves as it did before the field became optional: a
// value is written, 0 included (the node's global default), and a value
// outside 0..1440 is refused with nothing written.
func TestSetPropertiesWritesAGivenIdleTimeout(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"pvp": "false"}, IdleTimeoutMinutes: 30}
	s := playersSvc(fc, &fakeRouter{})

	for _, want := range []int32{45, 0} {
		if _, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{Id: "s1", IdleTimeoutMinutes: proto.Int32(want)}); err != nil {
			t.Fatalf("SetServerProperties(idle %d): %v", want, err)
		}
		if got := fc.m["s1"].IdleTimeoutMinutes; got != int(want) {
			t.Fatalf("idle = %d, want %d", got, want)
		}
	}
	for _, bad := range []int32{-1, 1441} {
		_, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
			Id: "s1", Properties: map[string]string{"difficulty": "hard"}, IdleTimeoutMinutes: proto.Int32(bad),
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("idle %d: want InvalidArgument, got %v", bad, err)
		}
		if got := fc.m["s1"]; got.IdleTimeoutMinutes != 0 || got.Properties["difficulty"] != "" {
			t.Fatalf("idle %d: a refused call changed the row to %v idle %d", bad, got.Properties, got.IdleTimeoutMinutes)
		}
	}
}

func TestSetPropertiesRefusesAnotherAccountsServer(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"white-list": "true"}}
	s := playersSvc(fc, &fakeRouter{})

	_, err := s.SetServerProperties(ownerCtx("intruder"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"white-list": ""},
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("another account's server: want NotFound, got %v", err)
	}
	if fc.m["s1"].Properties["white-list"] != "true" {
		t.Fatalf("stored white-list = %q, want the owner's true untouched", fc.m["s1"].Properties["white-list"])
	}
}

// writeKeysBeforeUs makes fc's next properties write find keys already stored
// over the row: another writer — the world-import handler activating a world,
// the Players tab — whose write landed after this call read the row and
// before its own write reached the store.
func writeKeysBeforeUs(fc *fakeCache, keys map[string]string) {
	fc.beforePropsWrite = func(id string) {
		srv := fc.m[id]
		props := make(map[string]string, len(srv.Properties)+len(keys))
		for k, v := range srv.Properties {
			props[k] = v
		}
		for k, v := range keys {
			props[k] = v
		}
		srv.Properties = props
		fc.m[id] = srv
	}
}

// A key another writer stores after this call read the row survives the call:
// the write names only the keys the patch changes, and the store applies them
// to the row as it is at write time (2026-09-23 review of B08, I1).
//
// Until that review this was TestSetPropertiesMergesOntoTheRowReadUnderTheLock:
// the call read the row and wrote the merged map back inside
// s.ctl.WithServerLock (asserted as locked == [s1]), and the lock was what kept
// the import's level-name. A boot holds the same lock through its readiness
// loop, so Settings could not be saved while a server started; the contract is
// now the opposite — no lifecycle lock, a key-level write. The stored-map
// assertion is unchanged.
//
// pvp is what makes the test tell a key-level write from a whole-map one
// (2026-09-23 review of B08's fix, M4): the row this call reads has pvp=false,
// the other writer then stores pvp=true, and the patch never mentions pvp. A
// level-name the read did not have could not do that — writing the patch
// merged onto the read (Merge(srv.Properties, patch)) keeps it too — but that
// write puts pvp=false back.
func TestSetPropertiesKeepsAKeyWrittenAfterItsRead(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"pvp": "false"}}
	writeKeysBeforeUs(fc, map[string]string{"level-name": "imported", "pvp": "true"})
	ctl := &fakeCtl{}
	s := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	if _, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
		Id:         "s1",
		Properties: map[string]string{"difficulty": "hard"},
	}); err != nil {
		t.Fatalf("SetServerProperties: %v", err)
	}

	if len(ctl.locked) != 0 {
		t.Fatalf("WithServerLock ids = %v, want none — the lifecycle lock is held through a whole boot, and a Settings save must not queue behind it", ctl.locked)
	}
	stored := fc.m["s1"].Properties
	if stored["level-name"] != "imported" || stored["difficulty"] != "hard" {
		t.Fatalf("properties = %v, want level-name=imported kept and difficulty=hard applied", stored)
	}
	if stored["pvp"] != "true" {
		t.Fatalf("pvp = %q, want the other writer's true — the patch never mentions pvp, so the false this call read must not be written back", stored["pvp"])
	}
}

// Saving Settings must not wait for the server's lifecycle lock (2026-09-23
// review of B08, I1). The readiness loop holds it for a whole boot (up to
// startTimeout, 10 minutes for a modded wake), the first-boot bake holds it
// through EnsureRunning, and Hibernate through a stop; the panel gives up on
// this call after 20 s and says "Could not save settings". blockingLockCtl is
// that lock, held by someone else for the whole test.
func TestSetPropertiesDoesNotWaitOnTheServerLock(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) }) // never leave the fake holder blocked
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "starting", Properties: map[string]string{"pvp": "false"}}
	s := NewService(fc, &blockingLockCtl{release: release}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	done := make(chan error, 1)
	go func() {
		_, err := s.SetServerProperties(ownerCtx("acct"), &pb.SetServerPropertiesRequest{
			Id:         "s1",
			Properties: map[string]string{"difficulty": "hard"},
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SetServerProperties while the lock is held: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SetServerProperties is still waiting after 5 s on a lock a booting server holds — the panel gives up after 20 s and shows \"Could not save settings\"")
	}
	stored := fc.m["s1"].Properties
	if stored["difficulty"] != "hard" || stored["pvp"] != "false" {
		t.Fatalf("properties = %v, want difficulty=hard applied and pvp=false kept", stored)
	}
}
