package store

import (
	"context"
	"testing"
	"time"
)

// Integration: needs TEST_DATABASE_URL (compose Postgres). Mirrors wakeonjoin_test.go's pattern.
func TestRequestBuildUpdateRoundtrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	srv, err := s.CreateServer(ctx, Server{ID: "bu1", Hostname: "bu1.test", Container: "c-bu1"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.BuildUpdateRequestedAt != nil {
		t.Fatal("new server must default to build_update_requested_at=NULL")
	}

	before := time.Now()
	updated, err := s.RequestBuildUpdate(ctx, "bu1")
	if err != nil {
		t.Fatal(err)
	}
	if updated.BuildUpdateRequestedAt == nil {
		t.Fatal("RequestBuildUpdate must set build_update_requested_at")
	}
	if d := updated.BuildUpdateRequestedAt.Sub(before); d < -time.Minute || d > time.Minute {
		t.Fatalf("build_update_requested_at not recent: got %v, before=%v (delta %v)", *updated.BuildUpdateRequestedAt, before, d)
	}

	got, err := s.GetServer(ctx, "bu1")
	if err != nil {
		t.Fatal(err)
	}
	if got.BuildUpdateRequestedAt == nil {
		t.Fatal("GetServer must read back a non-nil build_update_requested_at")
	}
}

// Integration: needs TEST_DATABASE_URL. Mirrors TestRequestBuildUpdateRoundtrip.
//
// ClearBuildUpdate exists to undo a marker StartServer/RestartServer opened
// when the router call right after it turns out to refuse the start (e.g.
// ErrOverQuota) — those admission gates are transient, so a stale open marker
// would let a LATER unrelated start (a player's wake) take the networked
// install path this feature exists to avoid (review finding on Task 4).
func TestClearBuildUpdateRoundtrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	srv, err := s.CreateServer(ctx, Server{ID: "bu2", Hostname: "bu2.test", Container: "c-bu2"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.BuildUpdateRequestedAt != nil {
		t.Fatal("new server must default to build_update_requested_at=NULL")
	}

	if _, err := s.RequestBuildUpdate(ctx, "bu2"); err != nil {
		t.Fatal(err)
	}
	mid, err := s.GetServer(ctx, "bu2")
	if err != nil {
		t.Fatal(err)
	}
	if mid.BuildUpdateRequestedAt == nil {
		t.Fatal("precondition: RequestBuildUpdate must set build_update_requested_at")
	}

	cleared, err := s.ClearBuildUpdate(ctx, "bu2")
	if err != nil {
		t.Fatal(err)
	}
	if cleared.BuildUpdateRequestedAt != nil {
		t.Fatal("ClearBuildUpdate must reset build_update_requested_at to NULL")
	}

	got, err := s.GetServer(ctx, "bu2")
	if err != nil {
		t.Fatal(err)
	}
	if got.BuildUpdateRequestedAt != nil {
		t.Fatal("GetServer must read back a nil build_update_requested_at after clearing")
	}
}
