package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSetServerProperties(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "p.host", Container: "mc_s1", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	props := map[string]string{"gamemode": "creative", "pvp": "false"}
	got, err := s.SetServerProperties(ctx, "s1", props, 15)
	if err != nil {
		t.Fatal(err)
	}
	if got.Properties["gamemode"] != "creative" || got.IdleTimeoutMinutes != 15 {
		t.Fatalf("got %+v", got)
	}
	again, err := s.GetServer(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if again.Properties["pvp"] != "false" || again.IdleTimeoutMinutes != 15 {
		t.Fatalf("reread = %+v", again)
	}
}

func TestSetServerPropertiesNilStoresEmptyObject(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "s2", Hostname: "p2.host", Container: "mc_s2", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	got, err := s.SetServerProperties(ctx, "s2", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Properties == nil || len(got.Properties) != 0 {
		t.Fatalf("nil map should round-trip as empty (not null/nil), got %#v", got.Properties)
	}
}

// PatchServerProperties is the key-level write behind SetServerProperties,
// SetWhitelistEnforced, SetActiveWorld and world import (2026-09-23 review of
// B08, I1). One UPDATE sets the keys in set and removes the keys in clear;
// every other key keeps the value the row has when the UPDATE runs — not a
// copy the caller read earlier, which is what a whole-map write puts back.

// patchFixture creates server id with the given stored properties and idle
// timeout, written through the whole-map SetServerProperties.
func patchFixture(t *testing.T, s *Store, id string, props map[string]string, idle int) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.CreateServer(ctx, Server{ID: id, Hostname: id + ".host", Container: "mc_" + id, AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetServerProperties(ctx, id, props, idle); err != nil {
		t.Fatal(err)
	}
}

func TestPatchServerPropertiesSetsClearsAndKeepsTheRest(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	patchFixture(t, s, "s1", map[string]string{"level-name": "smp", "white-list": "true", "pvp": "false", "difficulty": "easy"}, 20)

	got, err := s.PatchServerProperties(ctx, "s1", map[string]string{"difficulty": "hard", "gamemode": "creative"}, []string{"pvp"}, nil)
	if err != nil {
		t.Fatalf("PatchServerProperties: %v", err)
	}
	want := map[string]string{"level-name": "smp", "white-list": "true", "difficulty": "hard", "gamemode": "creative"}
	if !reflect.DeepEqual(got.Properties, want) {
		t.Fatalf("returned properties = %v, want %v — difficulty and gamemode set, pvp removed, the rest untouched", got.Properties, want)
	}
	if got.IdleTimeoutMinutes != 20 {
		t.Fatalf("returned idle = %d, want 20 — a nil idle keeps the stored timeout", got.IdleTimeoutMinutes)
	}
	again, err := s.GetServer(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Properties, want) || again.IdleTimeoutMinutes != 20 {
		t.Fatalf("reread = %v idle %d, want %v idle 20", again.Properties, again.IdleTimeoutMinutes, want)
	}
}

// A given idle timeout is written — 0 included, which means the node's global
// default, as it always has; a nil one leaves the stored timeout alone.
func TestPatchServerPropertiesWritesTheIdleTimeoutOnlyWhenGiven(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	patchFixture(t, s, "s1", map[string]string{"pvp": "false"}, 20)

	for _, step := range []struct {
		idle *int
		want int
	}{
		{intPtr(45), 45},
		{nil, 45},
		{intPtr(0), 0},
		{nil, 0},
	} {
		got, err := s.PatchServerProperties(ctx, "s1", nil, nil, step.idle)
		if err != nil {
			t.Fatalf("PatchServerProperties(idle %v): %v", describeIdle(step.idle), err)
		}
		if got.IdleTimeoutMinutes != step.want {
			t.Fatalf("idle %s: stored timeout = %d, want %d", describeIdle(step.idle), got.IdleTimeoutMinutes, step.want)
		}
		if got.Properties["pvp"] != "false" || len(got.Properties) != 1 {
			t.Fatalf("idle %s: properties = %v, want them untouched", describeIdle(step.idle), got.Properties)
		}
	}
}

// nil set and nil clear are "nothing to change", not NULL: a NULL array or
// jsonb in the UPDATE would null the whole column. Clearing a key the row does
// not hold is no error either.
func TestPatchServerPropertiesWithNothingToChangeKeepsTheRow(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	stored := map[string]string{"level-name": "smp", "white-list": "true"}
	patchFixture(t, s, "s1", stored, 20)

	got, err := s.PatchServerProperties(ctx, "s1", nil, nil, nil)
	if err != nil {
		t.Fatalf("PatchServerProperties(nil, nil, nil): %v", err)
	}
	if !reflect.DeepEqual(got.Properties, stored) || got.IdleTimeoutMinutes != 20 {
		t.Fatalf("empty patch changed the row to %v idle %d, want %v idle 20", got.Properties, got.IdleTimeoutMinutes, stored)
	}
	got, err = s.PatchServerProperties(ctx, "s1", map[string]string{}, []string{"pvp"}, nil)
	if err != nil {
		t.Fatalf("clearing a key the row does not hold: %v", err)
	}
	if !reflect.DeepEqual(got.Properties, stored) {
		t.Fatalf("clearing an absent key changed the row to %v, want %v", got.Properties, stored)
	}
}

// Writers that patch different keys at the same moment all land. Each UPDATE
// applies its own keys to the row as the others left it — a concurrent UPDATE
// waits on the row lock and then works on the new row version — so no writer
// puts back a stale copy of a key it never meant to change.
func TestPatchServerPropertiesConcurrentPatchesOfDifferentKeysAllSurvive(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	patchFixture(t, s, "s1", map[string]string{"level-name": "smp"}, 20)

	patches := map[string]string{
		"gamemode": "creative", "difficulty": "hard", "pvp": "false", "hardcore": "false",
		"max-players": "42", "view-distance": "12", "simulation-distance": "8",
		"spawn-protection": "4", "allow-nether": "false", "allow-flight": "true",
		"white-list": "true", "spawn-monsters": "false",
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, len(patches))
	for k, v := range patches {
		wg.Add(1)
		go func(k, v string) {
			defer wg.Done()
			<-start
			if _, err := s.PatchServerProperties(ctx, "s1", map[string]string{k: v}, nil, nil); err != nil {
				errs <- fmt.Errorf("patch %s=%s: %w", k, v, err)
			}
		}(k, v)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	got, err := s.GetServer(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"level-name": "smp"}
	for k, v := range patches {
		want[k] = v
	}
	if !reflect.DeepEqual(got.Properties, want) {
		t.Fatalf("after %d concurrent single-key patches the row holds %v, want %v", len(patches), got.Properties, want)
	}
	if got.IdleTimeoutMinutes != 20 {
		t.Fatalf("idle = %d, want 20 — none of the patches carried a timeout", got.IdleTimeoutMinutes)
	}
}

func TestPatchServerPropertiesUnknownServerIsNoRows(t *testing.T) {
	s := freshStore(t)
	_, err := s.PatchServerProperties(context.Background(), "missing", map[string]string{"pvp": "false"}, nil, nil)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("patch of an unknown server: err = %v, want pgx.ErrNoRows", err)
	}
}

func intPtr(n int) *int { return &n }

func describeIdle(p *int) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}
