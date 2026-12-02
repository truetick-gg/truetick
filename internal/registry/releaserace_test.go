package registry

import (
	"context"
	"testing"
	"time"

	"mchost/internal/store"
)

// racyReleaseStore reproduces N1 (final whole-branch re-review, final
// residual): a rename that lands ON THE SAME ROW while ReleaseNameHold's
// re-read is still in flight. The store's ReleaseNameHold and RenameServer
// each commit in their own transaction, serialized by Postgres's row lock on
// servers.id — so in production the ordering this fake forces (the release's
// store write commits, then the SAME server's rename commits and re-keys the
// cache, and only THEN does the release's re-read run) is a real interleaving,
// not a contrivance: the release was waiting on the lock the rename held.
type racyReleaseStore struct {
	*memStore
	c *Cache
}

func (r *racyReleaseStore) ReleaseNameHold(ctx context.Context, name, serverID string) (bool, store.Server, error) {
	ok, row, err := r.memStore.ReleaseNameHold(ctx, name, serverID)
	// The holder's own rename wins the race here: it commits and re-keys the
	// cache (quince -> waffle) before this call returns to
	// Cache.ReleaseNameHold, which will then re-read serverID ("quince") and
	// find it gone.
	if _, rerr := r.c.RenameServer(ctx, store.RenameParams{
		OldID:       serverID,
		NewID:       "waffle",
		NewHostname: "waffle.truetick.gg",
		HoldUntil:   time.Now().Add(time.Hour),
		Now:         time.Now(),
	}); rerr != nil {
		panic(rerr)
	}
	return ok, row, err
}

// TestReleaseNameHoldRaceWithRenameLeavesNoGhost is the regression test for
// N1: a release whose re-read loses this race must not resurrect a cache
// entry for the id the rename just retired. Before the fix, ReleaseNameHold
// fell back to the release's own `written` row and reindexHosts unconditionally
// CREATED a fresh byID/byHost entry for "quince" — a ghost that would answer
// to quince.truetick.gg forever (a node would wake it on the held name, then
// fail until a control restart flushed the cache). The fix: the release
// path's re-index may only REPLACE an existing entry for serverID, never
// create one — if a race already retired it, the rename's own re-key already
// indexed the new id with the right aliases, and this release must leave the
// cache alone.
func TestReleaseNameHoldRaceWithRenameLeavesNoGhost(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"quince": {ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", NodeID: "na-1", State: "hibernated", AccountID: "acc",
			HostnameAliases: []string{"maple.truetick.gg"}},
	}}
	rs := &racyReleaseStore{memStore: ms}
	c, err := New(ctx, rs)
	if err != nil {
		t.Fatal(err)
	}
	rs.c = c

	if _, _, err := c.ReleaseNameHold(ctx, "maple", "quince"); err != nil {
		t.Fatal(err)
	}

	if _, ghost := c.Get("quince"); ghost {
		t.Errorf("cache has a resurrected entry for quince after it renamed away to waffle")
	}
	if b, ok := c.Resolve("quince.truetick.gg"); !ok || b.ID != "waffle" {
		t.Errorf("Resolve(quince.truetick.gg) = %q, ok=%v; want waffle (the held name's new owner) unchanged by the release", b.ID, ok)
	}
}
