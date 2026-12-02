package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// worldsRouter wraps fakeRouter and lets tests override ListFiles, ReadFile,
// and DeleteFile via swappable func fields, mirroring the playersRouter pattern.
type worldsRouter struct {
	fakeRouter
	listFiles  func(ctx context.Context, id, path string) ([]cluster.FileEntry, error)
	readFile   func(ctx context.Context, id, path string) ([]byte, bool, error)
	deleteFile func(ctx context.Context, id, path string) error
	renamePath func(ctx context.Context, id, from, to string) error
}

func (f *worldsRouter) RenamePath(ctx context.Context, id, from, to string) error {
	if f.renamePath != nil {
		return f.renamePath(ctx, id, from, to)
	}
	return f.fakeRouter.RenamePath(ctx, id, from, to)
}

func (f *worldsRouter) ListFiles(ctx context.Context, id, path string) ([]cluster.FileEntry, error) {
	if f.listFiles != nil {
		return f.listFiles(ctx, id, path)
	}
	return f.fakeRouter.ListFiles(ctx, id, path)
}

func (f *worldsRouter) ReadFile(ctx context.Context, id, path string) ([]byte, bool, error) {
	if f.readFile != nil {
		return f.readFile(ctx, id, path)
	}
	return f.fakeRouter.ReadFile(ctx, id, path)
}

func (f *worldsRouter) DeleteFile(ctx context.Context, id, path string) error {
	if f.deleteFile != nil {
		return f.deleteFile(ctx, id, path)
	}
	return f.fakeRouter.DeleteFile(ctx, id, path)
}

// worldsSvc builds a Service wired to the given cache and router.
func worldsSvc(fc *fakeCache, r RouterPort) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, r)
}

// TestListServerWorlds: dirs world, world_nether, world2, plugins + a file
// server.properties; level.dat present for world, world_nether and world2 → result has
// world (active) and world2. plugins has no level.dat and server.properties is a file so
// both are excluded; world_nether is a Bukkit dimension folder of "world" and is folded
// into it (TestListServerWorldsFoldsDimensions covers that explicitly).
func TestListServerWorlds(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
		return []cluster.FileEntry{
			{Name: "world", IsDir: true},
			{Name: "world_nether", IsDir: true},
			{Name: "world2", IsDir: true},
			{Name: "plugins", IsDir: true},
			{Name: "server.properties", IsDir: false},
		}, nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		switch path {
		case "world/level.dat", "world_nether/level.dat", "world2/level.dat":
			return []byte("NBT"), false, nil
		default:
			return nil, false, os.ErrNotExist
		}
	}

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Worlds) != 2 {
		t.Fatalf("want 2 worlds, got %d: %+v", len(out.Worlds), out.Worlds)
	}
	// world must be active (default level-name = "world").
	got := map[string]bool{}
	for _, w := range out.Worlds {
		got[w.Name] = w.Active
	}
	if !got["world"] {
		t.Fatalf("world must be active, worlds=%+v", out.Worlds)
	}
	if got["world_nether"] {
		t.Fatalf("world_nether must NOT be active, worlds=%+v", out.Worlds)
	}
	if _, ok := got["plugins"]; ok {
		t.Fatalf("plugins must be excluded (no level.dat), worlds=%+v", out.Worlds)
	}
	if _, ok := got["server.properties"]; ok {
		t.Fatalf("server.properties (file) must be excluded, worlds=%+v", out.Worlds)
	}
}

// TestListServerWorldsFoldsDimensions: a world plus its _nether / _the_end dimension
// folders lists only the base world — the dimensions are folded in, not surfaced as
// separately manageable worlds.
func TestListServerWorldsFoldsDimensions(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
		return []cluster.FileEntry{
			{Name: "world", IsDir: true},
			{Name: "world_nether", IsDir: true},
			{Name: "world_the_end", IsDir: true},
		}, nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		switch path {
		case "world/level.dat", "world_nether/level.dat", "world_the_end/level.dat":
			return []byte("NBT"), false, nil
		default:
			return nil, false, os.ErrNotExist
		}
	}

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, w := range out.Worlds {
		got[w.Name] = true
	}
	if len(out.Worlds) != 1 || !got["world"] {
		t.Fatalf("want only the base world listed, got %+v", out.Worlds)
	}
	if got["world_nether"] || got["world_the_end"] {
		t.Fatalf("dimension folders must be folded into the base world, got %+v", out.Worlds)
	}
}

// TestListServerWorldsActiveWithoutLevelDat: a freshly started server has not yet
// flushed its active world's level.dat to disk. The active world must still appear
// in the list (Active) instead of vanishing until the first save.
func TestListServerWorldsActiveWithoutLevelDat(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "myworld"}
	fc.m["s1"] = srv

	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
		return []cluster.FileEntry{
			{Name: "myworld", IsDir: true},
			{Name: "otherworld", IsDir: true},
		}, nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		// myworld's level.dat is not flushed yet; otherworld's is present.
		if path == "otherworld/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, w := range out.Worlds {
		got[w.Name] = w.Active
	}
	if active, ok := got["myworld"]; !ok || !active {
		t.Fatalf("active world myworld must be listed (active) without level.dat, worlds=%+v", out.Worlds)
	}
	if _, ok := got["otherworld"]; !ok {
		t.Fatalf("otherworld (has level.dat) must be listed, worlds=%+v", out.Worlds)
	}
}

// TestListServerWorldsStandaloneDimensionKept: a dimension-suffixed directory with no
// matching base world is a legitimately named standalone world, not a dimension, so it
// must be kept (the fold only applies when the base world is present).
func TestListServerWorldsStandaloneDimensionKept(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated") // level-name absent → active = "world" (not present)

	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
		return []cluster.FileEntry{
			{Name: "world_nether", IsDir: true},
		}, nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path == "world_nether/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Worlds) != 1 || out.Worlds[0].Name != "world_nether" {
		t.Fatalf("standalone world_nether (no base world) must be kept, got %+v", out.Worlds)
	}
}

// TestListServerWorldsEmpty: ListFiles returns os.ErrNotExist → empty list (fresh server).
func TestListServerWorldsEmpty(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
		return nil, os.ErrNotExist
	}

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Worlds) != 0 {
		t.Fatalf("want empty worlds list, got %+v", out.Worlds)
	}
}

// TestSetActiveWorldNoWake: hibernated server, SetActiveWorld(id,"world_nether") with
// readFile success → cache.SetServerProperties gets level-name=world_nether AND no
// wake (started field stays empty) AND server stays hibernated.
func TestSetActiveWorldNoWake(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	ctl := &fakeCtl{}
	fr := &worldsRouter{}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path == "world_nether/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}

	s := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)

	out, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "world_nether"})
	if err != nil {
		t.Fatal(err)
	}

	// No wake: ctl.started must be empty.
	if ctl.started != "" {
		t.Fatalf("SetActiveWorld must NOT wake the server, got started=%q", ctl.started)
	}
	// No RCON: RunCommand on fakeRouter is not overridden; test relies on fakeRouter
	// default (no-op) — fakeCtl.started == "" is the definitive no-wake check.

	// Verify cache updated with level-name=world_nether.
	stored := fc.m["s1"]
	if stored.Properties["level-name"] != "world_nether" {
		t.Fatalf("level-name prop=%q, want world_nether", stored.Properties["level-name"])
	}
	// Server stays hibernated in response.
	if out.State != "hibernated" {
		t.Fatalf("server state should remain hibernated, got %q", out.State)
	}
}

// TestSetActiveWorldNonExistentWorld: world with no level.dat → InvalidArgument.
func TestSetActiveWorldNonExistentWorld(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &worldsRouter{}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}

	s := worldsSvc(fc, fr)
	_, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "ghost"})
	if err == nil {
		t.Fatal("expected error for non-existent world")
	}
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code=%v, want InvalidArgument", status.Code(err))
	}
}

// TestSetActiveWorldTraversal: traversal name "../x" → InvalidArgument, no router calls.
func TestSetActiveWorldTraversal(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &worldsRouter{}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		t.Fatalf("readFile must not be called for traversal name (path=%q)", path)
		return nil, false, nil
	}

	s := worldsSvc(fc, fr)
	_, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "../x"})
	if err == nil {
		t.Fatal("expected error for traversal name")
	}
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code=%v, want InvalidArgument", status.Code(err))
	}
}

// TestDeleteServerWorldGuards tests all guard conditions on DeleteServerWorld.
func TestDeleteServerWorldGuards(t *testing.T) {
	// --- deleting the active world → FailedPrecondition, deleteFile NOT called ---
	t.Run("active world rejected", func(t *testing.T) {
		fc := newFakeCache()
		fc.put("s1", "acct", "hibernated")
		// Default level-name is absent → active = "world".

		fr := &worldsRouter{}
		fr.deleteFile = func(_ context.Context, _, path string) error {
			t.Fatalf("deleteFile must not be called when deleting active world (path=%q)", path)
			return nil
		}
		fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
			if path == "world/level.dat" {
				return []byte("NBT"), false, nil
			}
			return nil, false, os.ErrNotExist
		}

		s := worldsSvc(fc, fr)
		_, err := s.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "world"})
		if err == nil {
			t.Fatal("expected FailedPrecondition for active world")
		}
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("code=%v, want FailedPrecondition", status.Code(err))
		}
	})

	// --- delete on running server → FailedPrecondition ---
	t.Run("running server rejected", func(t *testing.T) {
		fc := newFakeCache()
		fc.put("s1", "acct", "running")
		srv := fc.m["s1"]
		srv.Properties = map[string]string{"level-name": "world"}
		fc.m["s1"] = srv

		fr := &worldsRouter{}
		fr.deleteFile = func(_ context.Context, _, path string) error {
			t.Fatalf("deleteFile must not be called on running server (path=%q)", path)
			return nil
		}

		s := worldsSvc(fc, fr)
		_, err := s.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "world_nether"})
		if err == nil {
			t.Fatal("expected FailedPrecondition for running server")
		}
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("code=%v, want FailedPrecondition", status.Code(err))
		}
	})

	// --- delete non-active world on stopped server → deleteFile called ---
	t.Run("valid delete calls deleteFile", func(t *testing.T) {
		fc := newFakeCache()
		fc.put("s1", "acct", "hibernated")
		srv := fc.m["s1"]
		srv.Properties = map[string]string{"level-name": "world"}
		fc.m["s1"] = srv

		fr := &worldsRouter{}
		var deletedPath string
		fr.deleteFile = func(_ context.Context, _, path string) error {
			deletedPath = path
			return nil
		}
		fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
			if path == "world_nether/level.dat" {
				return []byte("NBT"), false, nil
			}
			return nil, false, os.ErrNotExist
		}
		fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
			return []cluster.FileEntry{
				{Name: "world", IsDir: true},
			}, nil
		}

		s := worldsSvc(fc, fr)
		out, err := s.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "world_nether"})
		if err != nil {
			t.Fatal(err)
		}
		if deletedPath != "world_nether" {
			t.Fatalf("deleteFile called with %q, want %q", deletedPath, "world_nether")
		}
		// Re-listed result should contain only the remaining world.
		_ = out // result is the refreshed list; we verified deleteFile was called.
	})

	// --- non-owner → NotFound ---
	t.Run("non-owner gets NotFound", func(t *testing.T) {
		fc := newFakeCache()
		fc.put("s1", "acct", "hibernated")

		fr := &worldsRouter{}
		fr.deleteFile = func(_ context.Context, _, path string) error {
			t.Fatalf("deleteFile must not be called for non-owner (path=%q)", path)
			return nil
		}

		s := worldsSvc(fc, fr)
		_, err := s.DeleteServerWorld(ownerCtx("other"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "world_nether"})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("code=%v, want NotFound", status.Code(err))
		}
	})

	// --- traversal name → InvalidArgument, deleteFile NOT called ---
	t.Run("traversal name rejected", func(t *testing.T) {
		fc := newFakeCache()
		fc.put("s1", "acct", "hibernated")

		fr := &worldsRouter{}
		fr.deleteFile = func(_ context.Context, _, path string) error {
			t.Fatalf("deleteFile must not be called for traversal name (path=%q)", path)
			return nil
		}

		s := worldsSvc(fc, fr)
		_, err := s.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "../secret"})
		if err == nil {
			t.Fatal("expected InvalidArgument for traversal name")
		}
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("code=%v, want InvalidArgument", status.Code(err))
		}
	})
}

// Панель показывает хардкор как ФАКТ мира, прочитанный из его level.dat, а не
// как повтор server.properties: ровно это расхождение и было багом (сервер
// fernsmp нёс hardcore=true в properties и hardcore=0 в мире).
func TestListServerWorldsReportsHardcore(t *testing.T) {
	hard, err := os.ReadFile(filepath.Join("..", "levelnbt", "testdata", "level-hardcore-generated-on.dat"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := os.ReadFile(filepath.Join("..", "levelnbt", "testdata", "level-hardcore-off.dat"))
	if err != nil {
		t.Fatal(err)
	}

	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
		return []cluster.FileEntry{
			{Name: "world", IsDir: true},
			{Name: "spare", IsDir: true},
		}, nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		switch path {
		case "world/level.dat":
			return hard, false, nil
		case "spare/level.dat":
			return plain, false, nil
		default:
			return nil, false, os.ErrNotExist
		}
	}

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, w := range out.Worlds {
		got[w.Name] = w.Hardcore
	}
	if !got["world"] {
		t.Fatalf("hardcore world reported as normal: %+v", out.Worlds)
	}
	if got["spare"] {
		t.Fatalf("normal world reported as hardcore: %+v", out.Worlds)
	}
}

// Мир, чей level.dat прочитать не удалось (или он чужого формата), не должен
// исчезать из списка и не должен приносить выдуманный флаг.
func TestListServerWorldsUnreadableLevelIsNotHardcore(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &worldsRouter{}
	// Path-scoped like a real node: only the data root lists, anything else is
	// absent. Answering every path with the same listing made this fake report
	// a phantom saves/world once the listing learned to look there.
	fr.listFiles = func(_ context.Context, _, path string) ([]cluster.FileEntry, error) {
		if path != "" {
			return nil, os.ErrNotExist
		}
		return []cluster.FileEntry{{Name: "world", IsDir: true}}, nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path != "world/level.dat" {
			return nil, false, os.ErrNotExist
		}
		return []byte("not nbt"), false, nil
	}

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Worlds) != 1 || out.Worlds[0].Name != "world" {
		t.Fatalf("world dropped from the listing: %+v", out.Worlds)
	}
	if out.Worlds[0].Hardcore {
		t.Fatal("claimed hardcore from a level.dat it could not parse")
	}
}

// Deleting a world must delete the world — all three directories. The list the
// owner sees folds <name>_nether and <name>_the_end into their overworld
// (foldDimensions), so "Delete smp" reads as "delete this world", and the
// confirm dialog says "This cannot be undone".
//
// It deleted only the base name (audit 2026-08-27). Once the overworld was
// gone the folding stopped applying, so the two dimensions reappeared on the
// next listing as two separate "worlds" the owner never created — still
// holding the bytes, which are often larger than the overworld's, against
// their disk quota.
func TestDeleteServerWorldRemovesAllDimensions(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "world"} // active is "world"
	fc.m["s1"] = srv

	var deleted []string
	fr := &worldsRouter{}
	fr.deleteFile = func(_ context.Context, _, path string) error {
		deleted = append(deleted, path)
		return nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		switch path {
		case "world/level.dat", "smp/level.dat", "smp_nether/level.dat", "smp_the_end/level.dat":
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}

	s := worldsSvc(fc, fr)
	if _, err := s.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "smp"}); err != nil {
		t.Fatalf("DeleteServerWorld: %v", err)
	}

	for _, want := range []string{"smp", "smp_nether", "smp_the_end"} {
		found := false
		for _, got := range deleted {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%q was not deleted (deleted: %v) — it comes back as a separate world and keeps eating quota", want, deleted)
		}
	}
}

// A dimension directory with no overworld (already-orphaned data) must still be
// deletable on its own, without trying to remove "smp_nether_nether".
func TestDeleteServerWorldOnAnOrphanedDimension(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "world"}
	fc.m["s1"] = srv

	var deleted []string
	fr := &worldsRouter{}
	fr.deleteFile = func(_ context.Context, _, path string) error {
		deleted = append(deleted, path)
		return nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		switch path {
		case "world/level.dat", "smp_nether/level.dat":
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}

	s := worldsSvc(fc, fr)
	if _, err := s.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "smp_nether"}); err != nil {
		t.Fatalf("DeleteServerWorld: %v", err)
	}
	if len(deleted) == 0 || deleted[0] != "smp_nether" {
		t.Fatalf("deleted = %v, want smp_nether first", deleted)
	}
	for _, got := range deleted {
		if got == "smp_nether_nether" || got == "smp_nether_the_end" {
			t.Errorf("tried to delete %q — a dimension has no dimensions of its own on disk here", got)
		}
	}
}
