package store

import (
	"context"
	"testing"
)

func TestAccountFrozenRoundtrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	accountID := seedAccount(t, s) // promo_test.go: real account+wallet

	frozen, reason, err := s.AccountFrozen(ctx, accountID)
	if err != nil || frozen || reason != "" {
		t.Fatalf("fresh account must be unfrozen: %v %v %q", frozen, err, reason)
	}
	if err := s.SetAccountFrozen(ctx, accountID, "chargeback abuse", true); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	frozen, reason, _ = s.AccountFrozen(ctx, accountID)
	if !frozen || reason != "chargeback abuse" {
		t.Fatalf("frozen state: %v %q", frozen, reason)
	}
	if err := s.SetAccountFrozen(ctx, accountID, "", false); err != nil {
		t.Fatalf("unfreeze: %v", err)
	}
	frozen, reason, _ = s.AccountFrozen(ctx, accountID)
	if frozen || reason != "" {
		t.Fatalf("unfrozen state: %v %q", frozen, reason)
	}
}

func TestSetServerRam(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	srv, err := s.CreateServer(ctx, Server{
		ID:        "ramtest-" + randID(),
		Hostname:  "ramtest-" + randID() + ".host",
		Container: "mc_ramtest",
		Addr:      "127.0.0.1:25601",
	})
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	updated, err := s.SetServerRam(ctx, srv.ID, 8192)
	if err != nil || updated.RamMB != 8192 {
		t.Fatalf("set ram: %+v %v", updated, err)
	}
}
