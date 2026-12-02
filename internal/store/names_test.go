package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"mchost/internal/store/sqlc"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func createTestServer(t *testing.T, s *Store, id string) Server {
	t.Helper()
	srv, err := s.CreateServer(context.Background(), Server{ID: id, Hostname: id + ".example.test", Container: "mc_" + id, Addr: "127.0.0.1:25700"})
	if err != nil {
		t.Fatalf("CreateServer(%s): %v", id, err)
	}
	return srv
}

// A server's id is its primary name: CreateServer must record it in the same
// transaction, or the namespace (ADR-0083) has a hole a rename can fall into.
func TestCreateServerRecordsPrimaryName(t *testing.T) {
	s := freshStore(t)
	createTestServer(t, s, "alpha")
	n, err := s.q.GetServerName(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("primary name row missing: %v", err)
	}
	if n.ServerID != "alpha" || n.Kind != "primary" || n.ExpiresAt.Valid {
		t.Fatalf("primary row = %+v, want {alpha primary no-expiry}", n)
	}
}

// A live hold is a taken name: creating a server under it must fail exactly
// like an id collision, with the same "that name is taken" the panel shows.
func TestCreateServerRefusesHeldName(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "alpha")
	if err := s.q.InsertHoldName(ctx, sqlcInsertHold("heldname", "alpha", time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateServer(ctx, Server{ID: "heldname", Hostname: "heldname.example.test", Container: "mc_heldname"})
	if !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("create on a held name: err = %v, want ErrDuplicateID", err)
	}
	if _, ok := s.getServerRowForTest(ctx, "heldname"); ok {
		t.Fatal("the servers row must roll back with the refused name")
	}
}

func sqlcInsertHold(name, serverID string, until time.Time) sqlc.InsertHoldNameParams {
	return sqlc.InsertHoldNameParams{Name: name, ServerID: serverID, ExpiresAt: pgtype.Timestamptz{Time: until, Valid: true}}
}

func (s *Store) getServerRowForTest(ctx context.Context, id string) (Server, bool) {
	srv, err := s.GetServer(ctx, id)
	return srv, err == nil
}

// TestRenameCoversEveryServerIDColumn is the BEHAVIORAL structural guard
// (spec §10.1, fix round 1): rather than trust a static allowlist, it
// discovers every column whose NAME contains "server_id" live from
// information_schema — scalar text or an array of ids (final review M1:
// account_invites.scoped_server_ids is text[] and the old "%server_id"
// pattern never saw it; an array column is matched with = ANY) —
// seeds one row referencing "maple" in EVERY one of them (a table with no
// registered seed helper fails the test BY NAME below), renames to
// "quince", and asserts that afterward no row anywhere still names the old
// id while the row count that names the server is exactly what's expected.
// server_names is the one documented exception: RenameServer itself adds a
// hold row under the new id by design (spec §4), so its expected count is 2,
// not 1. A table added later with a server_id column nobody taught this test
// about fails HERE, not in production.
func TestRenameCoversEveryServerIDColumn(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "TRUNCATE notifications"); err != nil { // freshStore does not clear it (notifications_test.go)
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM account_invites"); err != nil {
		t.Fatal(err)
	}
	createTestServer(t, s, "maple")
	userID := mustUser(t, s, "structtest-members@example.test")

	type seedCase struct {
		seed      func(ctx context.Context, id string) error // nil = already seeded elsewhere (server_names, via createTestServer)
		wantAfter int                                        // rows expected to reference the NEW id after rename; 1 unless noted
	}
	cases := map[string]seedCase{
		// A pending invite scoped to the server (ADR-0077): accepting it after
		// the rename must grant the renamed server, not a name that is gone.
		"account_invites": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO account_invites (token, account_id, email, role, invited_by, scoped_server_ids) VALUES ('structtest-inv', 'default', 'x@example.test', 'limited', $2, ARRAY[$1::text, 'another-server'])`, id, userID)
			return err
		}},
		// An open assistant thread (ADR-0099, migration 0082) must follow the
		// server through a rename — otherwise LatestOpenAssistantThread would
		// look it up under the new id and find nothing.
		"assistant_threads": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO assistant_threads (id, server_id, account_id, user_id, provider, model) VALUES ('structtest-thread', $1, 'default', $2, 'anthropic', 'm')`, id, userID)
			return err
		}},
		// S2 (migration 0083): an Undo or Apply after a rename addresses the
		// server by its new id. Its thread lives elsewhere so the
		// assistant_threads row count above is not disturbed.
		"assistant_actions": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			if _, err := s.pool.Exec(ctx, `INSERT INTO assistant_threads (id, server_id, account_id, user_id, provider, model) VALUES ('structtest-thread-a', 'structtest-elsewhere', 'default', $1, 'anthropic', 'm') ON CONFLICT DO NOTHING`, userID); err != nil {
				return err
			}
			_, err := s.pool.Exec(ctx, `INSERT INTO assistant_actions (id, thread_id, turn_id, server_id, account_id, user_id, tool, status, request, expires_at) VALUES ('structtest-action', 'structtest-thread-a', 'turn', $1, 'default', $2, 'power', 'applied', '{}', now() + interval '1 day')`, id, userID)
			return err
		}},
		"backups": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO backups (id, server_id, size_bytes, path) VALUES ('structtest-bk', $1, 1, '')`, id)
			return err
		}},
		"discord_guild_link_codes": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO discord_guild_link_codes (code, server_id, account_id, expires_at) VALUES ('structtest-code', $1, 'default', now() + interval '1 hour')`, id)
			return err
		}},
		"discord_guild_servers": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO discord_guild_servers (server_id, guild_id, account_id, created_by) VALUES ($1, 'g1', 'default', 'u1')`, id)
			return err
		}},
		"ledger": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO ledger (account_id, server_id, kind, amount_micros) VALUES ('default', $1, 'structtest', 1)`, id)
			return err
		}},
		"notifications": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO notifications (account_id, kind, server_id) VALUES ('default', 'structtest', $1)`, id)
			return err
		}},
		"server_audit": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_audit (id, server_id, account_id, action) VALUES ('structtest-audit', $1, 'default', 'test')`, id)
			return err
		}},
		"server_databases": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_databases (server_id, db_name, db_user, db_password, host, port) VALUES ($1, 'd', 'u', 'p', 'h', 3306)`, id)
			return err
		}},
		"server_diagnostics": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_diagnostics (id, server_id, node_id, core_type, mc_version, kind, depth) VALUES ('structtest-diag', $1, 'na-1', 'PAPER', '1.21', 'auto', 'counters')`, id)
			return err
		}},
		"server_domains": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_domains (domain, server_id, account_id, state) VALUES ('structtest.example.test', $1, 'default', 'pending')`, id)
			return err
		}},
		"server_events": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_events (id, server_id, account_id, kind) VALUES ('structtest-event', $1, 'default', 'test')`, id)
			return err
		}},
		"server_members": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_members (server_id, account_id, user_id) VALUES ($1, 'default', $2)`, id, userID)
			return err
		}},
		"server_mods": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_mods (server_id, source, project_id, name) VALUES ($1, 'modrinth', 'structtest', 'x')`, id)
			return err
		}},
		// RenameServer inserts the old-name hold row itself (spec §4) — the
		// primary row already exists via createTestServer, and after the
		// rename there are correctly TWO rows naming the server, not one.
		"server_names": {wantAfter: 2},
		"server_networks": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_networks (id, account_id, proxy_server_id, region) VALUES ('structtest-net', 'default', $1, 'na')`, id)
			return err
		}},
		"server_player_samples": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_player_samples (server_id, players) VALUES ($1, 0)`, id)
			return err
		}},
		"server_ports": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_ports (server_id, slot, proto, container_port) VALUES ($1, 0, 'udp', 25566)`, id)
			return err
		}},
		"server_schedules": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_schedules (id, server_id, kind, cron_expr, next_run_at) VALUES ('structtest-sched', $1, 'backup', '0 0 * * *', now())`, id)
			return err
		}},
		"server_tick_minutes": {wantAfter: 1, seed: func(ctx context.Context, id string) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO server_tick_minutes (server_id, minute, tps, mspt_mean, mspt_p95, players, lagging, samples) VALUES ($1, date_trunc('minute', now()), 20, 5, 6, 0, false, 12)`, id)
			return err
		}},
	}

	rows, err := s.pool.Query(ctx, `
		SELECT table_name, column_name, data_type
		  FROM information_schema.columns
		 WHERE table_schema = 'public' AND column_name LIKE '%server_id%'
		 ORDER BY table_name`)
	if err != nil {
		t.Fatal(err)
	}
	type col struct{ table, column, dataType string }
	var found []col
	for rows.Next() {
		var c col
		if err := rows.Scan(&c.table, &c.column, &c.dataType); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		found = append(found, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal(`information_schema returned no "...server_id"-like columns — the query itself is broken, not a real all-clear`)
	}

	for _, c := range found {
		tc, ok := cases[c.table]
		if !ok {
			t.Fatalf("no seed for %s.%s — a table names a server and nobody taught RenameServer's test coverage about it", c.table, c.column)
		}
		if tc.seed == nil {
			continue
		}
		if err := tc.seed(ctx, "maple"); err != nil {
			t.Fatalf("seed %s.%s: %v", c.table, c.column, err)
		}
	}

	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", time.Now())); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}

	for _, c := range found {
		tc := cases[c.table]
		match := c.column + ` = $1`
		if c.dataType == "ARRAY" {
			match = `$1 = ANY(` + c.column + `)`
		}
		var stale int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM `+c.table+` WHERE `+match, "maple").Scan(&stale); err != nil {
			t.Fatalf("count stale rows in %s: %v", c.table, err)
		}
		if stale != 0 {
			t.Errorf("%s.%s: %d row(s) still reference the old id maple", c.table, c.column, stale)
		}
		var moved int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM `+c.table+` WHERE `+match, "quince").Scan(&moved); err != nil {
			t.Fatalf("count rows referencing the new id in %s: %v", c.table, err)
		}
		if moved != tc.wantAfter {
			t.Errorf("%s.%s: %d row(s) reference the new id quince, want %d", c.table, c.column, moved, tc.wantAfter)
		}
	}
}

func renameParams(oldID, newID string, now time.Time) RenameParams {
	return RenameParams{
		OldID: oldID, NewID: newID,
		NewHostname: newID + ".example.test",
		HoldUntil:   now.Add(30 * 24 * time.Hour),
		Now:         now,
	}
}

func TestRenameServerMovesRowChildrenAndHistory(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "maple")
	if _, err := s.pool.Exec(ctx, `INSERT INTO server_mods (server_id, source, project_id, name) VALUES ('maple','modrinth','P1','x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO server_audit (id, server_id, account_id, action) VALUES ('a1','maple','default','power.start')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO server_tick_minutes (server_id, minute, tps, mspt_mean, mspt_p95, players, lagging, samples) VALUES ('maple', date_trunc('minute', now()), 20, 5, 6, 0, false, 12)`); err != nil {
		t.Fatal(err)
	}

	p := renameParams("maple", "quince", time.Now())
	got, err := s.RenameServer(ctx, p)
	if err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if got.ID != "quince" || got.Container != "mc_quince" || got.Hostname != "quince.example.test" || got.RenamedAt == nil {
		t.Fatalf("renamed row = %+v", got)
	}
	// Built in the transaction from the locked row: the old primary joins the
	// (here empty) alias list as the held name.
	if len(got.HostnameAliases) != 1 || got.HostnameAliases[0] != "maple.example.test" {
		t.Fatalf("hostname_aliases = %+v, want [maple.example.test]", got.HostnameAliases)
	}
	for _, q := range []string{
		`SELECT count(*) FROM server_mods WHERE server_id = $1`,
		`SELECT count(*) FROM server_audit WHERE server_id = $1`,
		`SELECT count(*) FROM server_tick_minutes WHERE server_id = $1`,
	} {
		var nOld, nNew int
		if err := s.pool.QueryRow(ctx, q, "maple").Scan(&nOld); err != nil {
			t.Fatalf("%q (old): %v", q, err)
		}
		if err := s.pool.QueryRow(ctx, q, "quince").Scan(&nNew); err != nil {
			t.Fatalf("%q (new): %v", q, err)
		}
		if nOld != 0 || nNew != 1 {
			t.Errorf("%q: old=%d new=%d, want 0/1", q, nOld, nNew)
		}
	}
	prim, err := s.q.GetServerName(ctx, "quince")
	if err != nil {
		t.Fatalf("primary name row: %v", err)
	}
	hold, err := s.q.GetServerName(ctx, "maple")
	if err != nil {
		t.Fatalf("hold name row: %v", err)
	}
	if prim.Kind != "primary" || prim.ServerID != "quince" || hold.Kind != "hold" || hold.ServerID != "quince" {
		t.Fatalf("names: primary=%+v hold=%+v", prim, hold)
	}
	if diff := hold.ExpiresAt.Time.Sub(p.HoldUntil); diff < -time.Millisecond || diff > time.Millisecond {
		t.Fatalf("hold expires_at = %v, want %v (diff %v)", hold.ExpiresAt.Time, p.HoldUntil, diff)
	}
}

func TestRenameServerNamespace(t *testing.T) {
	ctx := context.Background()
	now := time.Now()

	t.Run("onto another server's primary", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "a")
		createTestServer(t, s, "b")
		if _, err := s.RenameServer(ctx, renameParams("a", "b", now)); !errors.Is(err, ErrNameTaken) {
			t.Fatalf("err = %v, want ErrNameTaken", err)
		}
	})
	t.Run("onto another server's live hold", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "a")
		createTestServer(t, s, "b")
		if _, err := s.RenameServer(ctx, renameParams("b", "c", now)); err != nil { // "b" is now c's hold
			t.Fatal(err)
		}
		if _, err := s.RenameServer(ctx, renameParams("a", "b", now)); !errors.Is(err, ErrNameTaken) {
			t.Fatalf("err = %v, want ErrNameTaken", err)
		}
	})
	t.Run("back into its own hold", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "a")
		if _, err := s.RenameServer(ctx, renameParams("a", "b", now)); err != nil {
			t.Fatal(err)
		}
		got, err := s.RenameServer(ctx, renameParams("b", "a", now))
		if err != nil {
			t.Fatalf("return into own hold: %v", err)
		}
		if got.ID != "a" || got.Hostname != "a.example.test" {
			t.Fatalf("renamed row = %+v, want id a", got)
		}
		n, err := s.q.GetServerName(ctx, "a")
		if err != nil {
			t.Fatalf("primary name row: %v", err)
		}
		if n.Kind != "primary" || n.ServerID != "a" {
			t.Fatalf("a = %+v, want primary of a", n)
		}
		n, err = s.q.GetServerName(ctx, "b")
		if err != nil {
			t.Fatalf("hold name row: %v", err)
		}
		if n.Kind != "hold" || n.ServerID != "a" {
			t.Fatalf("b = %+v, want hold of a", n)
		}
	})
	t.Run("back into its own EXPIRED hold", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "a")
		// The first rename runs far enough in the past that the "a" hold it
		// leaves behind is already expired by the time we rename back — own
		// holds are accepted live OR expired (spec §4); only ANOTHER
		// server's hold needs the sweep.
		past := now.Add(-31 * 24 * time.Hour)
		if _, err := s.RenameServer(ctx, renameParams("a", "b", past)); err != nil {
			t.Fatal(err)
		}
		hold, err := s.q.GetServerName(ctx, "a")
		if err != nil {
			t.Fatalf("precondition: hold row for a: %v", err)
		}
		if hold.Kind != "hold" || hold.ExpiresAt.Time.After(now) {
			t.Fatalf("precondition: a's hold must already be expired by now (%v), got %+v", now, hold)
		}

		got, err := s.RenameServer(ctx, renameParams("b", "a", now))
		if err != nil {
			t.Fatalf("return into own EXPIRED hold: %v", err)
		}
		if got.ID != "a" {
			t.Fatalf("renamed row = %+v, want id a", got)
		}
		prim, err := s.q.GetServerName(ctx, "a")
		if err != nil {
			t.Fatalf("primary name row: %v", err)
		}
		if prim.Kind != "primary" || prim.ServerID != "a" {
			t.Fatalf("a = %+v, want primary of the renamed server", prim)
		}
	})
	t.Run("onto another server's expired hold", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "a")
		createTestServer(t, s, "b")
		if err := s.q.InsertHoldName(ctx, sqlcInsertHold("old", "b", now.Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
		// Only the sweep frees it: it strips b's aliases + DNS first (spec §4).
		if _, err := s.RenameServer(ctx, renameParams("a", "old", now)); !errors.Is(err, ErrNameTaken) {
			t.Fatalf("err = %v, want ErrNameTaken", err)
		}
		// Nothing must have moved: the refused rename is a pure no-op.
		srv, err := s.GetServer(ctx, "a")
		if err != nil || srv.ID != "a" {
			t.Fatalf("server a must be unchanged after the refused rename: %+v err=%v", srv, err)
		}
		n, err := s.q.GetServerName(ctx, "old")
		if err != nil {
			t.Fatalf("hold row for \"old\": %v", err)
		}
		if n.Kind != "hold" || n.ServerID != "b" {
			t.Fatalf("\"old\" must still be b's untouched hold, got %+v", n)
		}
		n, err = s.q.GetServerName(ctx, "a")
		if err != nil {
			t.Fatalf("primary row for a: %v", err)
		}
		if n.Kind != "primary" || n.ServerID != "a" {
			t.Fatalf("a must still be its own primary, got %+v", n)
		}
	})
	t.Run("creating a server under a hold", func(t *testing.T) {
		s := freshStore(t)
		createTestServer(t, s, "a")
		if _, err := s.RenameServer(ctx, renameParams("a", "b", now)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateServer(ctx, Server{ID: "a", Hostname: "a.example.test", Container: "mc_a"}); !errors.Is(err, ErrDuplicateID) {
			t.Fatalf("err = %v, want ErrDuplicateID", err)
		}
	})
}

// TestRenameServerConcurrentCreate is spec §10.2's namespace race, made real:
// a CreateServer racing a rename onto the same new id must lose to whichever
// commits first, decided by the DB (a PK conflict), not by app-level timing.
// tx1 holds the exact INSERTs CreateServer runs for "x" open (uncommitted);
// RenameServer(a->x) runs concurrently in a goroutine and blocks on its own
// row UPDATE (both want servers.id = 'x') until tx1 resolves.
func TestRenameServerConcurrentCreate(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "a")

	tx1, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback(ctx) // no-op once committed below (pgx ignores post-commit Rollback)

	if _, err := tx1.Exec(ctx, `INSERT INTO servers (id, hostname, container, addr, node_id) VALUES ('x', 'x.example.test', 'mc_x', '', 'na-1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx1.Exec(ctx, `INSERT INTO server_names (name, server_id, kind) VALUES ('x', 'x', 'primary')`); err != nil {
		t.Fatal(err)
	}

	var tx1PID uint32
	if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
		t.Fatal(err)
	}

	renameErr := make(chan error, 1)
	go func() {
		_, err := s.RenameServer(ctx, renameParams("a", "x", time.Now()))
		renameErr <- err
	}()

	waitForBlockedOn(t, s, tx1PID)

	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-renameErr:
		if !errors.Is(err, ErrNameTaken) {
			t.Fatalf("err = %v, want ErrNameTaken", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RenameServer never returned after tx1 committed")
	}

	got, err := s.GetServer(ctx, "a")
	if err != nil {
		t.Fatalf("server a must survive the refused rename: %v", err)
	}
	if got.ID != "a" || got.Hostname != "a.example.test" {
		t.Fatalf("server a changed after the refused rename: %+v", got)
	}

	// The mirror (fix round 1, item 3): a fully committed rename first, then a
	// CreateServer for the now-freed old id. Deliberately NOT concurrent —
	// the rename has already committed before CreateServer runs — because
	// what refuses the create here is the HOLD row, not a race: the same
	// mechanism "creating a server under a hold" above exercises, restated
	// next to its concurrent sibling to keep the namespace-race story in one
	// place.
	if _, err := s.RenameServer(ctx, renameParams("a", "y", time.Now())); err != nil {
		t.Fatalf("rename a->y: %v", err)
	}
	if _, err := s.CreateServer(ctx, Server{ID: "a", Hostname: "a.example.test", Container: "mc_a"}); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("create 'a' after rename away: err = %v, want ErrDuplicateID", err)
	}
}

// waitForBlockedOn polls pg_stat_activity, bounded, until some session in
// this database is blocked specifically on blockingPID (tx1's own backend
// pid, via pg_blocking_pids) — not just any blocked session, which could be
// an unrelated backend (this test's own freshStore/pool setup, a parallel
// test's connection, etc.) and would pass even if RenameServer stopped
// racing tx1 altogether. A regression that stops blocking (e.g. a query that
// silently no-ops instead of racing) fails this test fast instead of hanging
// it.
func waitForBlockedOn(t *testing.T, s *Store, blockingPID uint32) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := s.pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			 WHERE datname = current_database()
			   AND pg_blocking_pids(pid) @> ARRAY[$1::int]`, int32(blockingPID)).Scan(&n); err != nil {
			t.Fatalf("poll pg_stat_activity: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for a session blocked on pid %d", blockingPID)
}

// TestRenameServerInsertsMissingPrimaryName covers the rollout window (fix
// round 1, item 4): a server with no server_names primary row yet (created
// before migration 0079's backfill reached it, or one that lost its row some
// other way) must not come out of a rename nameless. RenamePrimaryName's
// UPDATE affects 0 rows in this case; RenameServer falls back to inserting
// the primary for NewID in the same transaction.
func TestRenameServerInsertsMissingPrimaryName(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "a")
	if err := s.q.DeleteServerName(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.q.GetServerName(ctx, "a"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("precondition: a's primary row must be gone, err = %v", err)
	}

	got, err := s.RenameServer(ctx, renameParams("a", "b", time.Now()))
	if err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if got.ID != "b" {
		t.Fatalf("renamed row = %+v, want id b", got)
	}
	prim, err := s.q.GetServerName(ctx, "b")
	if err != nil {
		t.Fatalf("primary name row for b: %v", err)
	}
	if prim.Kind != "primary" || prim.ServerID != "b" {
		t.Fatalf("b = %+v, want primary of b", prim)
	}
	hold, err := s.q.GetServerName(ctx, "a")
	if err != nil {
		t.Fatalf("hold name row for a: %v", err)
	}
	if hold.Kind != "hold" || hold.ServerID != "b" {
		t.Fatalf("a = %+v, want hold of b", hold)
	}
}

// Today's flat-day key lives in webhook_events (ProcessFlatCharge →
// InsertWebhookEvent). Left behind, the next tick computes flat-day:<new>:<day>,
// finds nothing and charges the day twice. A PAST day's ledger note must stay
// put — nothing re-checks it, and rewriting financial history without need
// is its own hazard (spec §5).
func TestRenameServerMovesTodaysBillingKeys(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	now := time.Now()
	day := now.UTC().Format("2006-01-02")
	yesterday := now.UTC().AddDate(0, 0, -1).Format("2006-01-02")
	createTestServer(t, s, "maple")
	if _, err := s.pool.Exec(ctx, `INSERT INTO webhook_events (event_id) VALUES ($1)`, "flat-day:maple:"+day); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO ledger (account_id, server_id, kind, amount_micros, note) VALUES ('default', 'maple', 'flat', -100, $1)`, "flat-day:maple:"+day); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO ledger (account_id, server_id, kind, amount_micros, note) VALUES ('default', 'maple', 'flat', -100, $1)`, "flat-day:maple:"+yesterday); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", now)); err != nil {
		t.Fatal(err)
	}
	charged, _, err := s.ProcessFlatCharge(ctx, "flat-day:quince:"+day, "default", "quince", 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if charged {
		t.Fatal("the renamed server was charged a second time today")
	}

	var todayMoved int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM ledger WHERE server_id = 'quince' AND note = $1`, "flat-day:quince:"+day).Scan(&todayMoved); err != nil {
		t.Fatal(err)
	}
	if todayMoved != 1 {
		t.Fatalf("today's ledger note did not move to quince, count=%d", todayMoved)
	}
	// ledger.server_id itself moves for ALL history, today or not (the
	// unconditional 7-column re-key) — only the NOTE TEXT of a past day must
	// stay exactly as written, never rewritten to name the new id.
	var yesterdayNoteUntouched int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM ledger WHERE note = $1`, "flat-day:maple:"+yesterday).Scan(&yesterdayNoteUntouched); err != nil {
		t.Fatal(err)
	}
	if yesterdayNoteUntouched != 1 {
		t.Fatalf("yesterday's ledger note text must stay exactly %q, untouched, count=%d", "flat-day:maple:"+yesterday, yesterdayNoteUntouched)
	}
	var yesterdayNoteRewritten int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM ledger WHERE note = $1`, "flat-day:quince:"+yesterday).Scan(&yesterdayNoteRewritten); err != nil {
		t.Fatal(err)
	}
	if yesterdayNoteRewritten != 0 {
		t.Fatalf("yesterday's ledger note must NOT be rewritten to name the new id, count=%d", yesterdayNoteRewritten)
	}
}

// The metered day row is unique on (account_id, server_id, note) where
// kind='accrual' (migration 0015). Moving server_id but not the note — or the
// reverse — makes the next tick insert a SECOND row for today.
func TestRenameServerKeepsOneAccrualRowToday(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	now := time.Now()
	day := now.UTC().Format("2006-01-02")
	createTestServer(t, s, "maple")
	if _, err := s.TopUp(ctx, "default", 1_000_000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DebitAndLog(ctx, "default", "maple", 10, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", now)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DebitAndLog(ctx, "default", "quince", 10, 10); err != nil {
		t.Fatal(err)
	}
	var rows int
	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*), coalesce(sum(amount_micros), 0) FROM ledger WHERE kind = 'accrual' AND server_id = 'quince' AND note = $1`, "accrual-day:quince:"+day).Scan(&rows, &total); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || total != -20 {
		t.Fatalf("today's accrual rows = %d (total %d µ$), want 1 row of -20", rows, total)
	}
}

// Backup rows written with an absolute path carry the old id inside it; the
// node moves the directory, so the stored path must not survive the rename.
func TestRenameServerClearsStoredBackupPaths(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "maple")
	if _, err := s.pool.Exec(ctx, `INSERT INTO backups (id, server_id, size_bytes, path) VALUES ('bk1', 'maple', 1, '/srv/mchost/backups/maple/bk1.tar.gz')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", time.Now())); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := s.pool.QueryRow(ctx, `SELECT path FROM backups WHERE id = 'bk1'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if path != "" {
		t.Fatalf("path = %q — it still names the old directory; want '' so resolvePath uses the convention", path)
	}
}

// A deleted server's history outlives it on purpose (migrations 0045, 0062).
// Renaming onto that freed name must not collide with it — server_tick_minutes
// has PRIMARY KEY (server_id, minute) — and must not inherit it either. The
// dead namesake's OWN today's billing keys (fix round 1, item 6) must move to
// the archive id too, or the live renamed server's own rekey — which runs
// right after — could look like it collided with, or silently inherited, the
// dead namesake's.
func TestRenameServerMovesDeadNamesakeHistoryAside(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	now := time.Now()
	day := now.UTC().Format("2006-01-02")
	createTestServer(t, s, "maple")
	for _, id := range []string{"maple", "quince"} { // "quince" is a long-deleted server
		if _, err := s.pool.Exec(ctx, `INSERT INTO server_tick_minutes (server_id, minute, tps, mspt_mean, mspt_p95, players, lagging, samples) VALUES ($1, date_trunc('minute', now()), 20, 5, 6, 0, false, 12)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO webhook_events (event_id) VALUES ($1)`, "flat-day:quince:"+day); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO ledger (account_id, server_id, kind, amount_micros, note) VALUES ('default', 'quince', 'flat', -50, $1)`, "flat-day:quince:"+day); err != nil {
		t.Fatal(err)
	}

	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", now)); err != nil {
		t.Fatalf("rename onto a dead namesake: %v", err)
	}
	var mine, archived int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM server_tick_minutes WHERE server_id = 'quince'`).Scan(&mine); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM server_tick_minutes WHERE server_id LIKE 'quince~gone-%'`).Scan(&archived); err != nil {
		t.Fatal(err)
	}
	if mine != 1 || archived != 1 {
		t.Fatalf("quince=%d archived=%d, want 1/1", mine, archived)
	}

	var archivedEvent int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM webhook_events WHERE event_id LIKE 'flat-day:quince~gone-%'`).Scan(&archivedEvent); err != nil {
		t.Fatal(err)
	}
	if archivedEvent != 1 {
		t.Fatalf("dead namesake's webhook key did not move to the archive id, count=%d", archivedEvent)
	}
	var liveEvent int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM webhook_events WHERE event_id = $1`, "flat-day:quince:"+day).Scan(&liveEvent); err != nil {
		t.Fatal(err)
	}
	if liveEvent != 0 {
		t.Fatalf("the live renamed server must not inherit the dead namesake's today webhook key, count=%d", liveEvent)
	}

	var archivedNote int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM ledger WHERE server_id LIKE 'quince~gone-%' AND note LIKE 'flat-day:quince~gone-%'`).Scan(&archivedNote); err != nil {
		t.Fatal(err)
	}
	if archivedNote != 1 {
		t.Fatalf("dead namesake's ledger note did not move to the archive id, count=%d", archivedNote)
	}
}

func TestNameHoldLifecycle(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "a")
	if _, err := s.RenameServer(ctx, renameParams("a", "b", time.Now())); err != nil {
		t.Fatal(err)
	}
	live, err := s.ListLiveNameHolds(ctx, "b")
	if err != nil || len(live) != 1 || live[0].Name != "a" {
		t.Fatalf("live holds = %+v, %v", live, err)
	}
	if exp, _ := s.ListExpiredNameHolds(ctx); len(exp) != 0 {
		t.Fatalf("nothing is expired yet: %+v", exp)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE server_names SET expires_at = now() - interval '1 minute' WHERE name = 'a'`); err != nil {
		t.Fatal(err)
	}
	exp, _ := s.ListExpiredNameHolds(ctx)
	if len(exp) != 1 || exp[0].Name != "a" || exp[0].ServerID != "b" {
		t.Fatalf("expired = %+v", exp)
	}
	if ok, row, err := s.ReleaseNameHold(ctx, "a", "b"); err != nil || !ok {
		t.Fatalf("release expired: %v %v", ok, err)
	} else if len(row.HostnameAliases) != 0 {
		t.Fatalf("aliases after release = %v, want none (a.example.test was the released name)", row.HostnameAliases)
	}
	if _, kind, _, _ := s.LookupName(ctx, "a"); kind != "" {
		t.Fatalf("a should be free, kind=%q", kind)
	}
}

func TestBackfillPrimaryNamesFillsGaps(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "a")
	if _, err := s.pool.Exec(ctx, `DELETE FROM server_names WHERE name = 'a'`); err != nil {
		t.Fatal(err)
	}
	n, err := s.BackfillPrimaryNames(ctx)
	if err != nil || n != 1 {
		t.Fatalf("backfill = %d, %v; want 1", n, err)
	}
	if _, kind, _, _ := s.LookupName(ctx, "a"); kind != "primary" {
		t.Fatalf("a kind = %q, want primary", kind)
	}
}

// guild_broken:<id> (spec §3) is a bare notifications.dedup_key with no day
// suffix — RekeyNotifications' server_id UPDATE (which only touches the
// server_id column) does not move it. Left behind, a later
// guild_binding_broken insert for the renamed server would collide with the
// abandoned row on notifications_dedup and silently drop.
func TestRenameServerMovesGuildBrokenDedupKey(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "TRUNCATE notifications"); err != nil { // freshStore does not clear it
		t.Fatal(err)
	}
	createTestServer(t, s, "maple")
	if err := s.InsertNotification(ctx, Notification{AccountID: "default", Kind: "guild_binding_broken", ServerID: "maple", DedupKey: "guild_broken:maple"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", time.Now())); err != nil {
		t.Fatal(err)
	}
	var moved int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE dedup_key = $1`, "guild_broken:quince").Scan(&moved); err != nil {
		t.Fatal(err)
	}
	if moved != 1 {
		t.Fatalf("guild_broken dedup key did not move to the new id, count=%d", moved)
	}
	var stale int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE dedup_key = $1`, "guild_broken:maple").Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Fatalf("guild_broken dedup key left behind under the old id, count=%d", stale)
	}
}

// The dead namesake's OWN guild_broken key must move to the archive id too,
// or the new owner's own guild_binding_broken insert collides with it on
// notifications_dedup and silently drops the new owner's notification.
func TestRenameServerMovesDeadNamesakeGuildBrokenDedupKey(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "TRUNCATE notifications"); err != nil {
		t.Fatal(err)
	}
	createTestServer(t, s, "maple")
	if err := s.InsertNotification(ctx, Notification{AccountID: "default", Kind: "guild_binding_broken", ServerID: "quince", DedupKey: "guild_broken:quince"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameServer(ctx, renameParams("maple", "quince", time.Now())); err != nil {
		t.Fatal(err)
	}
	var archived int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE dedup_key LIKE 'guild_broken:quince~gone-%'`).Scan(&archived); err != nil {
		t.Fatal(err)
	}
	if archived != 1 {
		t.Fatalf("dead namesake's guild_broken key did not move to the archive id, count=%d", archived)
	}
	var live int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE dedup_key = 'guild_broken:quince'`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if live != 0 {
		t.Fatalf("live server must not inherit the dead namesake's guild_broken key, count=%d", live)
	}
}

func TestFormerPrimaryShape(t *testing.T) {
	srv := Server{
		ID: "quince", Hostname: "quince.truetick.gg",
		HostnameAliases: []string{"maple.truetick.gg", "maple.eu2.truetick.gg", "quince.truetick.gg", ""},
	}
	cases := map[string]bool{
		"maple.truetick.gg":     true,  // the old primary
		"MAPLE.truetick.gg":     true,  // DNS is case-insensitive
		"maple.eu2.truetick.gg": false, // legacy per-node alias — the owner may keep using it
		"quince.truetick.gg":      false, // the current primary
		"play.example.com":         false, // a custom domain
		"truetick.gg":              false, // the apex itself
		"maple.truetick.gg.":    true,  // owner-typed FQDN form (trailing dot) still the old primary
	}
	for host, want := range cases {
		if got := IsFormerPrimaryHostname(srv, host); got != want {
			t.Errorf("IsFormerPrimaryHostname(%q) = %v, want %v", host, got, want)
		}
	}
	if got := HeldHostnames(srv); len(got) != 1 || got[0] != "maple.truetick.gg" {
		t.Fatalf("HeldHostnames = %v, want [maple.truetick.gg]", got)
	}
	if got := HeldHostnames(Server{ID: "x", Hostname: "x", HostnameAliases: []string{"y"}}); len(got) != 0 {
		t.Fatalf("a bare-id (no domain) server holds nothing, got %v", got)
	}
}

// WaitServerRowSettled is the settle read api.RenameServer runs before asking
// "did the rename commit?" (Task 16 fix I4): a cancelled COMMIT can still land
// after a plain read, so the read first waits — FOR KEY SHARE — for any
// transaction that key-locks the row (the rename's UPDATE of servers.id takes
// FOR UPDATE) to end. Here a transaction holds FOR UPDATE on the row: the
// wait must block on it, and return once it commits.
func TestWaitServerRowSettled(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "settle")

	// An absent row is fine: nothing to wait for.
	actx, acancel := context.WithTimeout(ctx, 5*time.Second)
	defer acancel()
	if err := s.WaitServerRowSettled(actx, "no-such-server"); err != nil {
		t.Fatalf("absent row: %v", err)
	}

	holder, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) // no-op after the Commit below
	if _, err := holder.Exec(ctx, `SELECT 1 FROM servers WHERE id = 'settle' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	var holderPID uint32
	if err := holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}

	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	defer wcancel()
	done := make(chan error, 1)
	go func() { done <- s.WaitServerRowSettled(wctx, "settle") }()

	waitForBlockedOn(t, s, holderPID) // the settle read is waiting on the holder
	select {
	case err := <-done:
		t.Fatalf("WaitServerRowSettled returned (%v) while the row was still locked", err)
	default:
	}

	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WaitServerRowSettled after the holder committed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitServerRowSettled never returned after the holder committed")
	}
}
