package registry

import (
	"context"
	"errors"
	"testing"

	"mchost/internal/store"
)

// Cache.PatchServerProperties is the key-level properties write the API uses
// (2026-09-23 review of B08, I1). Its patch names only the keys it changes, so
// the cached fields derived from properties — MaxPlayers for the sleeping
// ping, IdleTimeoutMinutes for the seed loop — come from the row the store
// returns, exactly as SetServerProperties does: that row carries what other
// writers stored too, which the patch knows nothing about.
func TestPatchServerPropertiesMirrorsTheReturnedRow(t *testing.T) {
	ctx := context.Background()
	st := &memStore{m: map[string]store.Server{
		"s1": {
			ID: "s1", Hostname: "s1.example.gg", Container: "mc_s1", NodeID: "eu-1",
			AccountID: "acc-1", State: "hibernated",
			Properties: map[string]string{"max-players": "42"}, IdleTimeoutMinutes: 15,
		},
	}}
	c, err := New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	// Another writer changes the row behind this cache (memStore is the store).
	row := st.m["s1"]
	row.Properties = map[string]string{"max-players": "50"}
	row.IdleTimeoutMinutes = 30
	st.m["s1"] = row

	got, err := c.PatchServerProperties(ctx, "s1", map[string]string{"difficulty": "hard"}, nil, nil)
	if err != nil {
		t.Fatalf("PatchServerProperties: %v", err)
	}
	if got.Properties["max-players"] != "50" || got.Properties["difficulty"] != "hard" || got.IdleTimeoutMinutes != 30 {
		t.Fatalf("returned row = %v idle %d, want max-players=50 kept, difficulty=hard set, idle 30 kept", got.Properties, got.IdleTimeoutMinutes)
	}
	b, ok := c.ResolveByID("s1")
	if !ok {
		t.Fatal("s1 left the cache")
	}
	if b.MaxPlayers != 50 || b.IdleTimeoutMinutes != 30 {
		t.Fatalf("cached MaxPlayers=%d IdleTimeoutMinutes=%d, want 50 and 30 from the returned row", b.MaxPlayers, b.IdleTimeoutMinutes)
	}

	// Clearing max-players: the returned row has none, so the cache falls
	// back to Minecraft's default; the timeout, not in the patch, stays.
	if _, err := c.PatchServerProperties(ctx, "s1", nil, []string{"max-players"}, nil); err != nil {
		t.Fatalf("PatchServerProperties(clear max-players): %v", err)
	}
	b, _ = c.ResolveByID("s1")
	if b.MaxPlayers != defaultMaxPlayers || b.IdleTimeoutMinutes != 30 {
		t.Fatalf("after clearing max-players: cached MaxPlayers=%d IdleTimeoutMinutes=%d, want %d and 30", b.MaxPlayers, b.IdleTimeoutMinutes, defaultMaxPlayers)
	}
	if _, ok := st.m["s1"].Properties["max-players"]; ok {
		t.Fatalf("stored properties = %v, want max-players removed", st.m["s1"].Properties)
	}
}

// A store error leaves the cache as it was and pushes nothing, like every
// other write-through setter.
func TestPatchServerPropertiesStoreErrorKeepsTheCache(t *testing.T) {
	ctx := context.Background()
	st := specRepushFixture()
	c, err := New(ctx, failPatchStore{st})
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := c.Subscribe("eu-1")
	defer cancel()

	idle := 45
	if _, err := c.PatchServerProperties(ctx, "s1", map[string]string{"max-players": "99"}, nil, &idle); err == nil {
		t.Fatal("PatchServerProperties: want the store's error")
	}
	b, _ := c.ResolveByID("s1")
	if b.MaxPlayers != 20 || b.IdleTimeoutMinutes != 0 {
		t.Fatalf("cached MaxPlayers=%d IdleTimeoutMinutes=%d after a failed write, want the fixture's 20 and 0", b.MaxPlayers, b.IdleTimeoutMinutes)
	}
	if puts := drainPuts(ch, "s1"); len(puts) != 0 {
		t.Fatalf("a failed write pushed %d spec(s) to the node", len(puts))
	}
}

// failPatchStore is memStore with every PatchServerProperties write failing.
type failPatchStore struct{ *memStore }

func (failPatchStore) PatchServerProperties(context.Context, string, map[string]string, []string, *int) (store.Server, error) {
	return store.Server{}, errors.New("patch failed")
}
