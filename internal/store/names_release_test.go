package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// C1 (final whole-branch review, cross-tenant, probe-confirmed): the hold
// sweep racing a rename could free a name that still answered for the
// renamed server. These tests pin the two halves of the fix on real Postgres:
// store.RenameServer builds the new alias list INSIDE its transaction from
// the row it locked, and ReleaseNameHold drops the aliases and the hold row in
// ONE transaction that re-checks, under the server row's lock, that the hold
// is still an expired hold of that very server.

// seedHeldName gives server id an alias for name and an EXPIRED hold on it —
// the state a rename 30+ days ago leaves for the sweep.
func seedHeldName(t *testing.T, s *Store, id, name string) {
	t.Helper()
	ctx := context.Background()
	if err := s.q.InsertHoldName(ctx, sqlcInsertHold(name, id, time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateServerHostname(ctx, id, id+".example.test", []string{name + ".example.test", name + ".eu2.example.test", "keepme.eu2.example.test"}); err != nil {
		t.Fatal(err)
	}
}

// assertAliasesMatchHolds: every former-primary alias of the server has a
// hold row owned by the server, and every hold row of the server has its
// alias — one name never answers for a server without being reserved for it.
func assertAliasesMatchHolds(t *testing.T, s *Store, id string) {
	t.Helper()
	ctx := context.Background()
	srv, err := s.GetServer(ctx, id)
	if err != nil {
		t.Fatalf("GetServer(%s): %v", id, err)
	}
	for _, a := range HeldHostnames(srv) {
		label, _, _ := strings.Cut(a, ".")
		owner, kind, _, err := s.LookupName(ctx, label)
		if err != nil {
			t.Fatal(err)
		}
		if kind != "hold" || owner != id {
			t.Errorf("%s answers for %s but LookupName(%s) = (%q, %q) — a name with no reservation behind it", a, id, label, owner, kind)
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT name FROM server_names WHERE server_id = $1 AND kind = 'hold'`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, a := range srv.HostnameAliases {
			if strings.EqualFold(a, name+".example.test") {
				found = true
			}
		}
		if !found {
			t.Errorf("hold %q of %s has no alias — the old address would stop answering while still reserved", name, id)
		}
	}
}

// Ordering 1 (the reviewer's probe): the sweep lists an expired hold of
// "quince", then quince -> newname commits (the hold row cascades to
// newname), then the sweep releases the hold it listed under the OLD server id.
// The release must refuse: the name still answers for newname.
func TestReleaseNameHoldAfterTheHolderWasRenamed(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	now := time.Now()
	createTestServer(t, s, "quince")
	seedHeldName(t, s, "quince", "oldname")

	holds, err := s.ListExpiredNameHolds(ctx) // sweep: list
	if err != nil || len(holds) != 1 {
		t.Fatalf("holds=%v err=%v", holds, err)
	}
	if _, err := s.RenameServer(ctx, renameParams("quince", "newname", now)); err != nil {
		t.Fatal(err)
	}
	released, _, err := s.ReleaseNameHold(ctx, holds[0].Name, holds[0].ServerID)
	if err != nil {
		t.Fatal(err)
	}
	if released {
		t.Fatal("ReleaseNameHold released a hold listed under quince after quince was renamed away")
	}
	if owner, kind, _, _ := s.LookupName(ctx, "oldname"); kind != "hold" || owner != "newname" {
		t.Fatalf("LookupName(oldname) = (%q, %q), want the hold of newname", owner, kind)
	}
	if _, err := s.CreateServer(ctx, Server{ID: "oldname", Hostname: "oldname.example.test", Container: "mc_oldname"}); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("CreateServer(oldname) err = %v, want ErrDuplicateID — the name still answers for newname", err)
	}
	assertAliasesMatchHolds(t, s, "newname")
}

// Ordering 2 (the reviewer's probe): the sweep releases the hold BETWEEN the
// rename's gate read and its commit. The commit must not write the gate
// snapshot's aliases back — that resurrected the swept alias with no hold.
func TestRenameAfterAReleaseDoesNotResurrectTheAlias(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	now := time.Now()
	createTestServer(t, s, "quince")
	seedHeldName(t, s, "quince", "oldname")
	if _, err := s.GetServer(ctx, "quince"); err != nil { // the rename's gate read
		t.Fatal(err)
	}

	released, row, err := s.ReleaseNameHold(ctx, "oldname", "quince")
	if err != nil || !released {
		t.Fatalf("ReleaseNameHold = %v, %v; want released", released, err)
	}
	if want := []string{"keepme.eu2.example.test"}; strings.Join(row.HostnameAliases, ",") != strings.Join(want, ",") {
		t.Fatalf("released row aliases = %v, want %v", row.HostnameAliases, want)
	}
	if _, err := s.RenameServer(ctx, renameParams("quince", "newname", now)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetServer(ctx, "newname")
	if err != nil {
		t.Fatal(err)
	}
	if want := "keepme.eu2.example.test,quince.example.test"; strings.Join(got.HostnameAliases, ",") != want {
		t.Fatalf("newname aliases = %v, want %s — the swept alias came back", got.HostnameAliases, want)
	}
	if _, kind, _, _ := s.LookupName(ctx, "oldname"); kind != "" {
		t.Fatalf("oldname kind = %q, want free", kind)
	}
	assertAliasesMatchHolds(t, s, "newname")
}

// The same race with real concurrency: a transaction that releases the hold
// holds the server row when the rename starts. The rename must wait for it
// and then read the aliases it left — not the ones it saw before.
func TestRenameWaitsForAConcurrentReleaseAndReadsItsAliases(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "quince")
	seedHeldName(t, s, "quince", "oldname")

	tx1, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback(ctx)
	// What ReleaseNameHold does, held open.
	if _, err := tx1.Exec(ctx, `SELECT 1 FROM servers WHERE id = 'quince' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx1.Exec(ctx, `UPDATE servers SET hostname_aliases = ARRAY['keepme.eu2.example.test'] WHERE id = 'quince'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx1.Exec(ctx, `DELETE FROM server_names WHERE name = 'oldname'`); err != nil {
		t.Fatal(err)
	}
	var pid uint32
	if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	renameErr := make(chan error, 1)
	go func() {
		_, err := s.RenameServer(ctx, renameParams("quince", "newname", time.Now()))
		renameErr <- err
	}()
	waitForBlockedOn(t, s, pid)
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-renameErr:
		if err != nil {
			t.Fatalf("RenameServer: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RenameServer never returned")
	}
	got, err := s.GetServer(ctx, "newname")
	if err != nil {
		t.Fatal(err)
	}
	if want := "keepme.eu2.example.test,quince.example.test"; strings.Join(got.HostnameAliases, ",") != want {
		t.Fatalf("newname aliases = %v, want %s", got.HostnameAliases, want)
	}
	assertAliasesMatchHolds(t, s, "newname")
}

// And the other way round: a rename holds the row (its UPDATE of servers.id
// in flight) when the release starts. The release must wait, find the row
// under its old id gone, and leave the hold alone.
func TestReleaseWaitsForAConcurrentRenameAndRefuses(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "quince")
	seedHeldName(t, s, "quince", "oldname")

	tx1, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback(ctx)
	if _, err := tx1.Exec(ctx, `UPDATE servers SET id = 'newname' WHERE id = 'quince'`); err != nil {
		t.Fatal(err)
	}
	var pid uint32
	if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	type result struct {
		released bool
		err      error
	}
	done := make(chan result, 1)
	go func() {
		released, _, err := s.ReleaseNameHold(ctx, "oldname", "quince")
		done <- result{released, err}
	}()
	waitForBlockedOn(t, s, pid)
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.released {
			t.Fatalf("ReleaseNameHold = %v, %v; want not released, no error", r.released, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReleaseNameHold never returned")
	}
	if owner, kind, _, _ := s.LookupName(ctx, "oldname"); kind != "hold" || owner != "newname" {
		t.Fatalf("LookupName(oldname) = (%q, %q), want the hold, now of newname", owner, kind)
	}
	got, _ := s.GetServer(ctx, "newname")
	if !strings.Contains(strings.Join(got.HostnameAliases, ","), "oldname.example.test") {
		t.Fatalf("newname aliases = %v — the refused release must not drop them", got.HostnameAliases)
	}
}

// ReleaseNameHold releases exactly an EXPIRED hold of THAT server: the alias
// set whose first label is the name goes (the former primary and its legacy
// per-node alias), every other alias stays, the hold row goes — one commit.
func TestReleaseNameHoldRules(t *testing.T) {
	ctx := context.Background()

	t.Run("expired hold of this server", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "quince")
		seedHeldName(t, s, "quince", "oldname")
		released, row, err := s.ReleaseNameHold(ctx, "oldname", "quince")
		if err != nil || !released {
			t.Fatalf("= %v, %v", released, err)
		}
		if row.ID != "quince" || strings.Join(row.HostnameAliases, ",") != "keepme.eu2.example.test" {
			t.Fatalf("row = %s %v", row.ID, row.HostnameAliases)
		}
		stored, _ := s.GetServer(ctx, "quince")
		if strings.Join(stored.HostnameAliases, ",") != "keepme.eu2.example.test" {
			t.Fatalf("stored aliases = %v", stored.HostnameAliases)
		}
		if _, kind, _, _ := s.LookupName(ctx, "oldname"); kind != "" {
			t.Fatalf("oldname kind = %q, want free", kind)
		}
	})
	t.Run("a live hold stays", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "quince")
		seedHeldName(t, s, "quince", "oldname")
		if _, err := s.pool.Exec(ctx, `UPDATE server_names SET expires_at = now() + interval '1 day' WHERE name = 'oldname'`); err != nil {
			t.Fatal(err)
		}
		if released, _, err := s.ReleaseNameHold(ctx, "oldname", "quince"); err != nil || released {
			t.Fatalf("= %v, %v; want kept", released, err)
		}
		if _, kind, _, _ := s.LookupName(ctx, "oldname"); kind != "hold" {
			t.Fatalf("oldname kind = %q, want hold", kind)
		}
	})
	t.Run("another server's hold stays", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "quince")
		createTestServer(t, s, "other")
		seedHeldName(t, s, "quince", "oldname")
		if released, _, err := s.ReleaseNameHold(ctx, "oldname", "other"); err != nil || released {
			t.Fatalf("= %v, %v; want kept", released, err)
		}
		stored, _ := s.GetServer(ctx, "quince")
		if len(stored.HostnameAliases) != 3 {
			t.Fatalf("quince aliases = %v, want untouched", stored.HostnameAliases)
		}
	})
	t.Run("a primary name is never released", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "quince")
		if released, _, err := s.ReleaseNameHold(ctx, "quince", "quince"); err != nil || released {
			t.Fatalf("= %v, %v; want kept", released, err)
		}
		if _, kind, _, _ := s.LookupName(ctx, "quince"); kind != "primary" {
			t.Fatalf("quince kind = %q", kind)
		}
	})
	t.Run("no such server or name", func(t *testing.T) {
		s := freshStore(t)
		if released, _, err := s.ReleaseNameHold(ctx, "nothing", "nobody"); err != nil || released {
			t.Fatalf("= %v, %v", released, err)
		}
	})
}

// M1 (final review): a pending invite's server scope follows the rename;
// an accepted invite keeps its snapshot (history — the members it created are
// server_members rows, moved by the FK); a dead namesake's pending scope
// moves aside with its history instead of granting the server that now
// carries the name.
func TestRenameMovesPendingInviteScopes(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "DELETE FROM account_invites"); err != nil {
		t.Fatal(err)
	}
	createTestServer(t, s, "maple")
	userID := mustUser(t, s, "invites-m1@example.test")
	for _, inv := range []struct {
		token    string
		accepted bool
		scope    []string
	}{
		{"pending", false, []string{"maple", "other"}},
		{"accepted", true, []string{"maple"}},
		{"namesake", false, []string{"quince"}},
	} {
		acc := "NULL"
		if inv.accepted {
			acc = "now()"
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO account_invites (token, account_id, email, role, invited_by, scoped_server_ids, accepted_at)
			VALUES ($1, 'default', $1 || '@example.test', 'limited', $2, $3, `+acc+`)`, inv.token, userID, inv.scope); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", time.Now())); err != nil {
		t.Fatal(err)
	}
	scope := func(token string) string {
		var ids []string
		if err := s.pool.QueryRow(ctx, `SELECT scoped_server_ids FROM account_invites WHERE token = $1`, token).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return strings.Join(ids, ",")
	}
	if got := scope("pending"); got != "quince,other" {
		t.Errorf("pending invite scope = %s, want quince,other", got)
	}
	if got := scope("accepted"); got != "maple" {
		t.Errorf("accepted invite scope = %s, want the untouched snapshot maple", got)
	}
	if got := scope("namesake"); !strings.HasPrefix(got, "quince~gone-") {
		t.Errorf("dead namesake's pending scope = %s, want it moved to the archive id", got)
	}
}
