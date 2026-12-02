package registry

import (
	"context"
	"errors"
	"testing"

	"mchost/internal/store"
)

// Смена ноды должна снять спеку со СТАРОЙ ноды и положить на НОВУЮ.
// Без remove старая нода держит спеку вечно; без put новая про сервер не знает.
func TestSetServerNodeEmitsRemoveToOldAndPutToNew(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", NodeID: "na-1"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	oldCh, cancelOld := c.Subscribe("na-1")
	defer cancelOld()
	newCh, cancelNew := c.Subscribe("na-2")
	defer cancelNew()

	if _, err := c.SetServerNode(ctx, "s1", "na-2"); err != nil {
		t.Fatalf("SetServerNode: %v", err)
	}

	// Кэш — источник маршрутизации: он обязан указывать на новую ноду.
	if b, ok := c.ResolveByID("s1"); !ok || b.NodeID != "na-2" {
		t.Fatalf("cached NodeID must be na-2, got %+v ok=%v", b, ok)
	}
	select {
	case ev := <-oldCh:
		if ev.Kind != "remove" || ev.ID != "s1" {
			t.Fatalf("old node must get remove, got %+v", ev)
		}
	default:
		t.Fatal("old node got no event: its agent would keep a stale spec forever")
	}
	select {
	case ev := <-newCh:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("new node must get put, got %+v", ev)
		}
	default:
		t.Fatal("new node got no event: it would never learn the server exists")
	}
}

// Ошибка записи в БД не должна двигать кэш: иначе маршрутизация уедет на ноду,
// которой в БД не записано.
func TestSetServerNodeKeepsCacheOnStoreError(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", NodeID: "na-1"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ms.failSetServerNode = true
	if _, err := c.SetServerNode(ctx, "s1", "na-2"); err == nil {
		t.Fatal("want error from the store, got nil")
	}
	if b, ok := c.ResolveByID("s1"); !ok || b.NodeID != "na-1" {
		t.Fatalf("cache must stay on na-1 after a failed write, got %+v", b)
	}
}

// commitThenCancelStore is the store's shape when the caller's context is
// cancelled while the node UPDATE is in flight (pgx: the client gives up and
// closes the connection, Postgres commits the autocommit statement anyway): the
// write LANDS and still reports the cancellation. Its GetServer honours ctx the
// way a real query does, so a re-read on the same cancelled context learns
// nothing (orphan-guard review, I-1).
type commitThenCancelStore struct{ *memStore }

func (s commitThenCancelStore) SetServerNode(ctx context.Context, id, nodeID string) error {
	if err := s.memStore.SetServerNode(context.Background(), id, nodeID); err != nil {
		return err
	}
	return ctx.Err()
}

func (s commitThenCancelStore) GetServer(ctx context.Context, id string) (store.Server, error) {
	if err := ctx.Err(); err != nil {
		return store.Server{}, err
	}
	return s.memStore.GetServer(ctx, id)
}

// A write that reports an error may still have committed. Leaving the cache
// untouched then splits the two sources: Postgres says the target, while the
// cache — which Router.clientFor and WatchServers route by — says the source,
// until a restart. A later move built on the store's answer passes its "still
// on fromNode" check and clears the node the server really runs on. So on a
// write error SetServerNode re-reads the row, detached from the (possibly
// cancelled) caller's context, and when it already names the target it brings
// the cache and the per-node events in line and reports the flip as unverified.
func TestSetServerNodeFlipAppliedWhenTheWriteErrsButCommitted(t *testing.T) {
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", NodeID: "na-1"},
	}}
	c, err := New(context.Background(), commitThenCancelStore{ms})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	oldCh, cancelOld := c.Subscribe("na-1")
	defer cancelOld()
	newCh, cancelNew := c.Subscribe("na-2")
	defer cancelNew()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the request that ran the move has already given up
	_, err = c.SetServerNode(ctx, "s1", "na-2")
	if !errors.Is(err, ErrNodeFlipUnverified) {
		t.Fatalf("err = %v, want ErrNodeFlipUnverified: the row names the target, so this is not a clean pre-flip failure", err)
	}
	if b, ok := c.ResolveByID("s1"); !ok || b.NodeID != "na-2" {
		t.Fatalf("the store says na-2, so the cache must too: got %+v ok=%v", b, ok)
	}
	select {
	case ev := <-oldCh:
		if ev.Kind != "remove" || ev.ID != "s1" {
			t.Fatalf("old node must get remove, got %+v", ev)
		}
	default:
		t.Fatal("old node got no event: its agent would keep serving the server it no longer owns")
	}
	select {
	case ev := <-newCh:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("new node must get put, got %+v", ev)
		}
	default:
		t.Fatal("new node got no event: it would never learn the server moved to it")
	}
}

// The other half: the write failed AND the row still names the old node — a
// clean pre-flip failure. The cache stays, and the error must not claim the
// flip might have landed.
func TestSetServerNodeWriteErrorWithTheRowUnchangedIsPreFlip(t *testing.T) {
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", NodeID: "na-1"},
	}}
	c, err := New(context.Background(), ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ms.failSetServerNode = true
	_, err = c.SetServerNode(context.Background(), "s1", "na-2")
	if err == nil || errors.Is(err, ErrNodeFlipUnverified) {
		t.Fatalf("err = %v, want the plain write error: the row still says na-1", err)
	}
	if b, ok := c.ResolveByID("s1"); !ok || b.NodeID != "na-1" {
		t.Fatalf("cache must stay on na-1, got %+v", b)
	}
}

// TestSetServerNodeFlipAppliedWhenVerifyReadFails is the whole-branch
// review's IMPORTANT 5. SetServerNode is two store calls: the write, then a
// re-read to return the fresh row. If the WRITE succeeds and only the re-read
// fails, the node assignment HAS changed — Postgres says target — but the old
// code returned early having updated neither the cache nor emitted any event,
// so Router.clientFor and WatchServers both kept pointing at the source. The
// divergence survived until a control-plane restart, after which routing
// flipped to a node holding a snapshot-old copy while the never-cleaned
// source held the current one.
//
// The write-through must therefore complete from the known intent, and the
// error must be distinguishable so a caller can say "flip state unknown"
// instead of "still pre-flip".
func TestSetServerNodeFlipAppliedWhenVerifyReadFails(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", NodeID: "na-1"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	oldCh, cancelOld := c.Subscribe("na-1")
	defer cancelOld()
	newCh, cancelNew := c.Subscribe("na-2")
	defer cancelNew()

	ms.failGetServer = true
	_, err = c.SetServerNode(ctx, "s1", "na-2")
	if err == nil {
		t.Fatal("want an error: the verification read failed")
	}
	if !errors.Is(err, ErrNodeFlipUnverified) {
		t.Fatalf("err = %v, want errors.Is(err, ErrNodeFlipUnverified) so callers can tell this apart from a pre-flip failure", err)
	}
	if b, ok := c.ResolveByID("s1"); !ok || b.NodeID != "na-2" {
		t.Fatalf("the store write landed, so the cache must agree: got %+v ok=%v", b, ok)
	}
	select {
	case ev := <-oldCh:
		if ev.Kind != "remove" || ev.ID != "s1" {
			t.Fatalf("old node must get remove, got %+v", ev)
		}
	default:
		t.Fatal("old node got no event: its agent would keep a stale spec forever")
	}
	select {
	case ev := <-newCh:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("new node must get put, got %+v", ev)
		}
	default:
		t.Fatal("new node got no event: it would never learn the server moved to it")
	}
}
