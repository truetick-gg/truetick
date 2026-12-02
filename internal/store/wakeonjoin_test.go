package store

import (
	"context"
	"testing"
)

// Integration: needs TEST_DATABASE_URL (compose Postgres). Mirrors store_test.go skip pattern.
func TestSetWakeOnJoinRoundtrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	srv, err := s.CreateServer(ctx, Server{ID: "woj1", Hostname: "woj1.test", Container: "c-woj1"})
	if err != nil {
		t.Fatal(err)
	}
	if !srv.WakeOnJoin {
		t.Fatal("new server must default to wake_on_join=true")
	}
	off, err := s.SetWakeOnJoin(ctx, "woj1", false)
	if err != nil {
		t.Fatal(err)
	}
	if off.WakeOnJoin {
		t.Fatal("SetWakeOnJoin(false) must persist")
	}
	got, err := s.GetServer(ctx, "woj1")
	if err != nil {
		t.Fatal(err)
	}
	if got.WakeOnJoin {
		t.Fatal("GetServer must read back wake_on_join=false")
	}
}
