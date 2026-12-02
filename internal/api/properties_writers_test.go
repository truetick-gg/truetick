package api

import (
	"context"
	"os"
	"reflect"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// SetWhitelistEnforced, SetActiveWorld, world import and CreateServer each
// change one or a few properties keys. They used to write back the whole map
// they had read, and the idle timeout they had read with it, so a Settings save
// that landed between their read and their write was undone by it. Once
// SetServerProperties stopped taking the lifecycle lock (2026-09-23 review of
// B08, I1) nothing kept a save out of that window at all. They now write their
// own keys only, and leave the idle timeout alone.

// settingsSaveBeforeUs makes fc's next properties write find a Settings save
// already stored — difficulty=hard and a 45-minute idle timeout — as if it
// landed after the caller read the row.
func settingsSaveBeforeUs(fc *fakeCache) {
	fc.beforePropsWrite = func(id string) {
		srv := fc.m[id]
		props := make(map[string]string, len(srv.Properties)+1)
		for k, v := range srv.Properties {
			props[k] = v
		}
		props["difficulty"] = "hard"
		srv.Properties = props
		srv.IdleTimeoutMinutes = 45
		fc.m[id] = srv
	}
}

func assertSettingsSaveKept(t *testing.T, fc *fakeCache, id string) {
	t.Helper()
	got := fc.m[id]
	if got.Properties["difficulty"] != "hard" || got.IdleTimeoutMinutes != 45 {
		t.Fatalf("difficulty = %q, idle timeout = %d, want the Settings save's hard and 45 kept — this write only changes its own key", got.Properties["difficulty"], got.IdleTimeoutMinutes)
	}
}

func TestSetWhitelistEnforcedKeepsASaveMadeAfterItsRead(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"difficulty": "easy"}, IdleTimeoutMinutes: 20}
	settingsSaveBeforeUs(fc)
	fr := &playersRouter{}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on a sleeping server (cmd=%q)", cmd)
		return "", nil
	}
	s := playersSvc(fc, fr)

	lists, err := s.SetWhitelistEnforced(ownerCtx("acct"), &pb.SetWhitelistEnforcedRequest{Id: "s1", Enforced: true})
	if err != nil {
		t.Fatalf("SetWhitelistEnforced: %v", err)
	}
	if got := fc.m["s1"].Properties["white-list"]; got != "true" {
		t.Fatalf("stored white-list = %q, want true", got)
	}
	assertSettingsSaveKept(t, fc, "s1")
	if !lists.WhitelistEnforced {
		t.Fatal("the answer says the whitelist is off right after turning it on")
	}
}

func TestSetActiveWorldKeepsASaveMadeAfterItsRead(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"difficulty": "easy"}, IdleTimeoutMinutes: 20}
	settingsSaveBeforeUs(fc)
	fr := &worldsRouter{}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path == "smp/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	s := worldsSvc(fc, fr)

	got, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "smp"})
	if err != nil {
		t.Fatalf("SetActiveWorld: %v", err)
	}
	if lvl := fc.m["s1"].Properties["level-name"]; lvl != "smp" {
		t.Fatalf("stored level-name = %q, want smp", lvl)
	}
	assertSettingsSaveKept(t, fc, "s1")
	if got.Properties["difficulty"] != "hard" || got.Properties["level-name"] != "smp" {
		t.Fatalf("the answer carries %v, want the row as stored after the write", got.Properties)
	}
}

// The world-import handler reads the row, streams the archive in (minutes for
// a big one) and only then activates the world it found, passing the row it
// read at the start. A Settings save made while the archive streamed — which
// no longer waits for the lock the handler holds — must survive the activation.
func TestActivateImportedWorldKeepsASaveMadeDuringTheImport(t *testing.T) {
	fc := newFakeCache()
	readAtStart := store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"difficulty": "easy"}, IdleTimeoutMinutes: 20}
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
		Properties: map[string]string{"difficulty": "hard", "white-list": "true"}, IdleTimeoutMinutes: 45}
	fr := importRouter([]string{"The Harpy Express", "plugins"}, []string{"server.properties"}, "The Harpy Express")
	s := worldsSvc(fc, fr)

	out, err := s.ActivateImportedWorld(context.Background(), readAtStart)
	if err != nil {
		t.Fatalf("ActivateImportedWorld: %v", err)
	}
	if out.Activated != "The Harpy Express" {
		t.Fatalf("Activated = %q, want The Harpy Express", out.Activated)
	}
	got := fc.m["s1"]
	want := map[string]string{"level-name": "The Harpy Express", "difficulty": "hard", "white-list": "true"}
	if !reflect.DeepEqual(got.Properties, want) || got.IdleTimeoutMinutes != 45 {
		t.Fatalf("stored properties = %v idle %d, want %v idle 45 — the activation sets level-name and nothing else", got.Properties, got.IdleTimeoutMinutes, want)
	}
}

// CreateServer writes the perf preset and the request's properties onto the
// row it has just created. It holds the lifecycle lock for that, but a
// SetServerProperties call no longer waits on that lock, so one that reaches
// the new row first keeps its key.
func TestCreateServerPropertiesWriteKeepsAKeyStoredMeanwhile(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fc.beforePropsWrite = func(id string) {
		srv := fc.m[id]
		props := map[string]string{"white-list": "true"}
		for k, v := range srv.Properties {
			props[k] = v
		}
		srv.Properties = props
		fc.m[id] = srv
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	if _, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 4096, AccountId: "a", Type: "PAPER",
		Properties: map[string]string{"difficulty": "hard"},
	}); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	got := fc.m["s1"].Properties
	if got["white-list"] != "true" || got["difficulty"] != "hard" {
		t.Fatalf("properties = %v, want white-list=true kept next to the request's difficulty=hard", got)
	}
}
