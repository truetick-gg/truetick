package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// seedAccountAndServer creates a real account (via the shared seedAccount
// helper, promo_test.go) and a server owned by it, returning both ids. Models
// the seeding style of notifications_test.go / nodes_test.go.
func seedAccountAndServer(t *testing.T, s *Store) (accountID, serverID string) {
	t.Helper()
	ctx := context.Background()
	accountID = seedAccount(t, s)
	srv, err := s.CreateServer(ctx, Server{
		ID:        "dgsrv-" + randID(),
		Hostname:  "dgsrv-" + randID() + ".host",
		Container: "mc_dgsrv",
		Addr:      "127.0.0.1:25601",
		AccountID: accountID,
	})
	if err != nil {
		t.Fatalf("seed server: %v", err)
	}
	return accountID, srv.ID
}

func TestGuildBindingCRUD(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, srv := seedAccountAndServer(t, s)
	b := GuildBinding{ServerID: srv, GuildID: "g1", AccountID: acc,
		BridgeChannelID: "chan1", WhitelistRoleIDs: []string{"r1", "r2"}, CreatedBy: "u1"}
	if err := s.UpsertGuildBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	// The happy path deletes the binding at the end; this covers mid-test
	// failure so leftovers can't pollute the global list assertions of a
	// later run (testStore does not truncate).
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), "DELETE FROM discord_guild_servers WHERE server_id = $1", srv)
	})

	got, err := s.GetGuildBinding(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	if got.GuildID != "g1" || got.BridgeChannelID != "chan1" || got.Broken ||
		len(got.WhitelistRoleIDs) != 2 || got.Hostname == "" {
		t.Fatalf("binding = %+v", got)
	}

	// broken -> re-upsert clears it
	if err := s.MarkGuildBindingBroken(ctx, srv); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetGuildBinding(ctx, srv); !got.Broken {
		t.Fatal("want broken")
	}
	if lst, _ := s.ListBridgeBindings(ctx); len(lst) != 0 {
		t.Fatal("broken must not be listed")
	}
	if err := s.UpsertGuildBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetGuildBinding(ctx, srv); got.Broken {
		t.Fatal("upsert must clear broken_at")
	}

	if lst, _ := s.ListGuildBindings(ctx, "g1"); len(lst) != 1 {
		t.Fatal("list by guild")
	}
	if lst, _ := s.ListBridgeBindings(ctx); len(lst) != 1 {
		t.Fatal("bridge list")
	}

	// delete guarded by account
	if n, _ := s.DeleteGuildBinding(ctx, srv, "00000000-0000-0000-0000-000000000000"); n != 0 {
		t.Fatal("foreign delete must be 0")
	}
	if n, _ := s.DeleteGuildBinding(ctx, srv, acc); n != 1 {
		t.Fatal("owner delete must be 1")
	}
}

// containsBinding reports whether lst has a binding for serverID (used for
// global-list assertions so they stay robust against unrelated rows).
func containsBinding(lst []GuildBinding, serverID string) bool {
	for _, b := range lst {
		if b.ServerID == serverID {
			return true
		}
	}
	return false
}

// TestGuildBindingStaleOwnerRepair covers the ownership-transfer lifecycle:
// a server changing hands makes its binding stale (GetGuildBinding returns
// ErrGuildBindingStale, both lists hide it — the bridge must never run a
// follower for a transferred server), and re-running /setup under the NEW
// owner fully repairs it (account_id re-stamped, no stale error, listed
// again).
func TestGuildBindingStaleOwnerRepair(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc1, srv := seedAccountAndServer(t, s)
	acc2 := seedAccount(t, s)
	guild := "g-stale-" + randID()
	b := GuildBinding{ServerID: srv, GuildID: guild, AccountID: acc1,
		BridgeChannelID: "chan-stale", WhitelistRoleIDs: []string{"r1"}, CreatedBy: "u1"}
	if err := s.UpsertGuildBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	// testStore does not truncate between runs; drop the binding so global
	// ListBridgeBindings assertions in sibling tests stay unpolluted.
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), "DELETE FROM discord_guild_servers WHERE server_id = $1", srv)
	})

	// Transfer the server to acc2 behind the binding's back (panel/API
	// ownership change; no RPC exists for this at the store level).
	if _, err := s.pool.Exec(ctx, "UPDATE servers SET account_id = $1 WHERE id = $2", acc2, srv); err != nil {
		t.Fatalf("transfer server: %v", err)
	}

	if _, err := s.GetGuildBinding(ctx, srv); !errors.Is(err, ErrGuildBindingStale) {
		t.Fatalf("after transfer: err = %v, want ErrGuildBindingStale", err)
	}
	if lst, _ := s.ListGuildBindings(ctx, guild); len(lst) != 0 {
		t.Fatalf("stale binding must be invisible to ListGuildBindings, got %+v", lst)
	}
	if lst, _ := s.ListBridgeBindings(ctx); containsBinding(lst, srv) {
		t.Fatal("stale binding must be invisible to ListBridgeBindings")
	}

	// Re-running /setup under the new owner repairs the binding cleanly.
	b.AccountID = acc2
	if err := s.UpsertGuildBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetGuildBinding(ctx, srv)
	if err != nil {
		t.Fatalf("after repair: %v", err)
	}
	if got.AccountID != acc2 || got.Broken {
		t.Fatalf("after repair binding = %+v, want AccountID=%s and not broken", got, acc2)
	}
	if lst, _ := s.ListGuildBindings(ctx, guild); len(lst) != 1 {
		t.Fatal("repaired binding must be listed by guild again")
	}
	if lst, _ := s.ListBridgeBindings(ctx); !containsBinding(lst, srv) {
		t.Fatal("repaired binding must reappear in the bridge list")
	}
}

func TestGetGuildBindingUnknownServerNoRows(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.GetGuildBinding(ctx, "no-such-server"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("unknown server: err = %v, want pgx.ErrNoRows", err)
	}
}

func TestGuildLinkCodeRedeem(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, srv := seedAccountAndServer(t, s)
	// Codes are the primary key and used codes persist (testStore does not
	// truncate between runs), so fixed literals collide on rerun — make them
	// unique per run.
	code := "AB12-" + randID()
	expCode := "EXP1-" + randID()
	if err := s.CreateGuildLinkCode(ctx, code, srv, acc, time.Now().Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	gotSrv, gotAcc, err := s.RedeemGuildLinkCode(ctx, code)
	if err != nil || gotSrv != srv || gotAcc != acc {
		t.Fatalf("redeem = (%q,%q,%v), want (%q,%q,nil)", gotSrv, gotAcc, err, srv, acc)
	}
	if _, _, err := s.RedeemGuildLinkCode(ctx, code); !errors.Is(err, ErrInvalidLinkCode) {
		t.Fatalf("second redeem: err = %v, want ErrInvalidLinkCode", err)
	}
	if err := s.CreateGuildLinkCode(ctx, expCode, srv, acc, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RedeemGuildLinkCode(ctx, expCode); !errors.Is(err, ErrInvalidLinkCode) {
		t.Fatalf("expired redeem: err = %v, want ErrInvalidLinkCode", err)
	}
}
