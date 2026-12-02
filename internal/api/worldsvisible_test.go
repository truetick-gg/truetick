package api

import (
	"context"
	"os"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
)

// TestListServerWorldsFlagsMissingActiveWorld: the server's level-name names a
// directory that is not on disk, so starting generates a brand new empty world
// while the real one sits right there under a different name. That is the
// lindensmp 2026-08-26 class (level-name "Spawnss3", directory "SpawnSS3" — ext4
// is case-sensitive), and the panel said nothing about it.
func TestListServerWorldsFlagsMissingActiveWorld(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "Spawnss3"}
	fc.m["s1"] = srv

	fr := importRouter([]string{"SpawnSS3", "plugins"}, nil, "SpawnSS3")

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListServerWorlds: %v", err)
	}

	if out.ActiveName != "Spawnss3" {
		t.Errorf("ActiveName = %q, want Spawnss3 — the panel has to name what the server boots", out.ActiveName)
	}
	if !out.ActiveMissing {
		t.Error("ActiveMissing = false; the active world's directory is not on disk, so the next start generates an empty one")
	}
}

// TestListServerWorldsActivePresentIsNotMissing: the ordinary case — the world
// the server boots is on disk. No warning, or the warning means nothing.
func TestListServerWorldsActivePresentIsNotMissing(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := importRouter([]string{"world", "plugins"}, nil, "world")

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListServerWorlds: %v", err)
	}

	if out.ActiveName != "world" {
		t.Errorf("ActiveName = %q, want world", out.ActiveName)
	}
	if out.ActiveMissing {
		t.Error("ActiveMissing = true for a world that is on disk")
	}
}

// TestListServerWorldsFreshServerIsNotMissing: a server that just started has
// its world DIRECTORY but has not flushed a level.dat into it yet. Warning
// there would cry wolf on every fresh server, so the flag keys on the
// directory's existence, not on level.dat.
func TestListServerWorldsFreshServerIsNotMissing(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")

	// "world" is listed as a directory but has no level.dat yet.
	fr := importRouter([]string{"world"}, nil)

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListServerWorlds: %v", err)
	}

	if out.ActiveMissing {
		t.Error("ActiveMissing = true for a freshly started server whose level.dat is not flushed yet")
	}
}

// nestedRouter serves a data root where "saves" is a directory containing its
// own entries — the layout itzg leaves behind when a modpack's overrides ship
// the map (essenceevents 2026-08-25: saves/The Harpy Express).
func nestedRouter(root []string, saves []string, worlds ...string) *worldsRouter {
	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, path string) ([]cluster.FileEntry, error) {
		var names []string
		switch path {
		case "":
			names = root
		case "saves":
			names = saves
		default:
			return nil, os.ErrNotExist
		}
		out := make([]cluster.FileEntry, 0, len(names))
		for _, n := range names {
			out = append(out, cluster.FileEntry{Name: n, IsDir: true})
		}
		return out, nil
	}
	has := make(map[string]bool, len(worlds))
	for _, w := range worlds {
		has[w+"/level.dat"] = true
	}
	fr.readFile = func(_ context.Context, _, p string) ([]byte, bool, error) {
		if has[p] {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	return fr
}

// TestListServerWorldsFindsModpackWorldInSaves: a modpack ships its map in
// saves/<name>/, because that is the client-side layout of the pack's
// overrides and itzg copies overrides verbatim. The server never boots from
// there, and until now the Worlds tab could not even see it — so the owner of
// essenceevents had no in-panel way to reach the map his own modpack brought.
func TestListServerWorldsFindsModpackWorldInSaves(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := nestedRouter(
		[]string{"world", "saves", "mods"},
		[]string{"The Harpy Express"},
		"world", "saves/The Harpy Express",
	)

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListServerWorlds: %v", err)
	}

	var nested *pb.ServerWorld
	for _, w := range out.Worlds {
		if w.Name == "The Harpy Express" {
			nested = w
		}
	}
	if nested == nil {
		t.Fatalf("the modpack's world is not listed; got %v", worldNames(out.Worlds))
	}
	if nested.Path != "saves/The Harpy Express" {
		t.Errorf("Path = %q, want saves/The Harpy Express — the panel needs where it actually lives", nested.Path)
	}
	if nested.Active {
		t.Error("a world under saves/ cannot be active: the server does not boot from there")
	}
}

func worldNames(ws []*pb.ServerWorld) []string {
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, w.Name)
	}
	return out
}

// renameCapture records RenamePath calls so a test can assert the move that
// promotes a modpack's world out of saves/.
type renameCapture struct {
	*worldsRouter
	calls [][2]string
	err   error
}

func (r *renameCapture) RenamePath(_ context.Context, _, from, to string) error {
	r.calls = append(r.calls, [2]string{from, to})
	if r.err != nil {
		return r.err
	}
	return nil
}

// TestSetActiveWorldPromotesWorldOutOfSaves: the server boots one folder at the
// data root, so making a modpack's saves/<name> world active means moving it
// there first. Same filesystem → a rename, not a 287 MB copy.
func TestSetActiveWorldPromotesWorldOutOfSaves(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	base := nestedRouter(
		[]string{"world", "saves"},
		[]string{"The Harpy Express"},
		"world", "saves/The Harpy Express",
	)
	fr := &renameCapture{worldsRouter: base}

	s := worldsSvc(fc, fr)
	_, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "The Harpy Express"})
	if err != nil {
		t.Fatalf("SetActiveWorld: %v", err)
	}

	if len(fr.calls) != 1 || fr.calls[0] != [2]string{"saves/The Harpy Express", "The Harpy Express"} {
		t.Fatalf("RenamePath calls = %v, want one saves/The Harpy Express → The Harpy Express", fr.calls)
	}
	if got := fc.m["s1"].Properties["level-name"]; got != "The Harpy Express" {
		t.Errorf("level-name = %q, want The Harpy Express", got)
	}
}

// TestSetActiveWorldKeepsLevelNameWhenPromotionFails: if the move fails the
// world is still under saves/, where the server cannot boot it. Writing
// level-name anyway would point the server at nothing and generate an empty
// world on the next start — trading one silent failure for a worse one.
func TestSetActiveWorldKeepsLevelNameWhenPromotionFails(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	base := nestedRouter(
		[]string{"world", "saves"},
		[]string{"The Harpy Express"},
		"world", "saves/The Harpy Express",
	)
	fr := &renameCapture{worldsRouter: base, err: os.ErrPermission}

	s := worldsSvc(fc, fr)
	_, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "The Harpy Express"})
	if err == nil {
		t.Fatal("expected an error when the promotion fails")
	}
	// Pin the reason: InvalidArgument here would mean the world was never
	// found under saves/ at all, and the test would be passing for a reason
	// that has nothing to do with the failed move.
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal (the move failed, the world exists)", status.Code(err))
	}
	if got, ok := fc.m["s1"].Properties["level-name"]; ok {
		t.Errorf("level-name was written (%q) even though the world never reached the data root", got)
	}
}

// TestSetActiveWorldRefusesPromotionOntoExistingDir: a world of that name
// already sits at the data root. Renaming onto it would either fail or destroy
// it depending on the platform, so refuse and say so.
func TestSetActiveWorldRefusesPromotionOntoExistingDir(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	// "Voyage" exists BOTH at the root and under saves/.
	base := nestedRouter(
		[]string{"Voyage", "saves"},
		[]string{"Voyage"},
		"Voyage", "saves/Voyage",
	)
	fr := &renameCapture{worldsRouter: base}

	s := worldsSvc(fc, fr)
	// The root copy is a perfectly good world, so this must simply activate it
	// without touching saves/ at all.
	if _, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "Voyage"}); err != nil {
		t.Fatalf("SetActiveWorld: %v", err)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("RenamePath called %v; the world at the root needed no move", fr.calls)
	}
	if got := fc.m["s1"].Properties["level-name"]; got != "Voyage" {
		t.Errorf("level-name = %q, want Voyage", got)
	}
}

// TestListServerWorldsNeverStartedServerIsNotMissing: a server provisioned but
// never started has a data directory with no world in it. level-name points at
// nothing — but nothing is wrong: that is what "not started yet" looks like.
// Warning here would fire on every new server and teach owners to ignore the
// one warning that matters.
func TestListServerWorldsNeverStartedServerIsNotMissing(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := importRouter([]string{"plugins", "config"}, []string{"eula.txt"})

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListServerWorlds: %v", err)
	}

	if len(out.Worlds) != 0 {
		t.Fatalf("expected no worlds, got %v", worldNames(out.Worlds))
	}
	if out.ActiveMissing {
		t.Error("ActiveMissing = true on a server with no worlds at all; there is nothing to pick and nothing wrong")
	}
}

// TestListServerWorldsHidesSavesCopyShadowedByRoot: after a world is imported
// or promoted, the modpack's own copy is still sitting under saves/ under the
// SAME name — itzg reinstates it on any pack reinstall. Listing both produces
// two rows with one name and two identical "Set active" buttons, and the
// nested one cannot even be promoted because the root name is taken. Measured
// on essenceevents in prod, 2026-08-27.
func TestListServerWorldsHidesSavesCopyShadowedByRoot(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := nestedRouter(
		[]string{"world", "The Harpy Express", "saves"},
		[]string{"The Harpy Express"},
		"world", "The Harpy Express", "saves/The Harpy Express",
	)

	s := worldsSvc(fc, fr)
	out, err := s.ListServerWorlds(ownerCtx("acct"), &pb.ListServerWorldsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListServerWorlds: %v", err)
	}

	n := 0
	for _, w := range out.Worlds {
		if w.Name == "The Harpy Express" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d rows named The Harpy Express, want 1: %v", n, worldPaths(out.Worlds))
	}
	for _, w := range out.Worlds {
		if w.Path == "saves/The Harpy Express" {
			t.Error("the shadowed saves/ copy is still listed; its Set active button would be a duplicate of the row above")
		}
	}
}

func worldPaths(ws []*pb.ServerWorld) []string {
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, w.Path)
	}
	return out
}

// Promoting a world out of saves/ moves the world — all three directories. It
// moved only the base name, so an activated world arrived without its nether
// and end: they stayed under saves/, invisible to the listing (which only walks
// the data root), and the server generated fresh empty dimensions on the next
// start. The overworld's builds survive; everything the players made through a
// portal appears to be gone.
func TestSetActiveWorldPromotesAllDimensionsOutOfSaves(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	var renamed [][2]string
	fr := &worldsRouter{}
	fr.renamePath = func(_ context.Context, _, from, to string) error {
		renamed = append(renamed, [2]string{from, to})
		return nil
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		switch path {
		case "saves/smp/level.dat", "saves/smp_nether/level.dat", "saves/smp_the_end/level.dat":
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}

	s := worldsSvc(fc, fr)
	if _, err := s.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "smp"}); err != nil {
		t.Fatalf("SetActiveWorld: %v", err)
	}

	for _, want := range [][2]string{
		{"saves/smp", "smp"},
		{"saves/smp_nether", "smp_nether"},
		{"saves/smp_the_end", "smp_the_end"},
	} {
		found := false
		for _, got := range renamed {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s → %s was not moved (moves: %v) — the dimension is left behind and regenerates empty",
				want[0], want[1], renamed)
		}
	}
}
