package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func freshStore(t *testing.T) *Store {
	t.Helper()
	dsn := testDSN(t)
	ctx := context.Background()
	if err := RunMigrations(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	s, err := New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// CASCADE so the truncate also clears tables that FK-reference servers
	// (server_databases, server_schedules, …); without it Postgres
	// refuses to truncate servers and the silent reset leaves stale rows behind,
	// surfacing as cross-test "duplicate key servers_pkey" failures.
	// autotopup_settings: without this, a row an earlier test left enabled
	// (e.g. TestUpsertAutoTopUpSettingsPreservesTriggerState) survives across
	// freshStore() calls; the next UPDATE wallets ... = 0 below then zeroes
	// that account's balance too, turning it into a phantom
	// ListAutoTopUpCandidates hit in unrelated tests.
	// server_audit, server_events, server_player_samples, server_tick_minutes:
	// listed explicitly (not left to CASCADE) — migration 0045 dropped
	// server_audit's FK to servers (forensic history must survive server
	// deletion) and server_events/server_player_samples/server_tick_minutes
	// (migration 0062, same reasoning) never had one, so TRUNCATE servers
	// CASCADE no longer reaches any of the four. Without listing
	// server_tick_minutes here, rows would leak between tests that reuse
	// server ids like "s1"/"s2"/"s3".
	// contributions: listed explicitly for the same reason as server_audit et
	// al. above — it has no FK to servers (only to accounts), so TRUNCATE
	// servers CASCADE never reaches it, and leftover rows would make
	// TestContributionDuplicateURLRejected/TestRejectedURLCanBeResubmitted
	// fail on a second run against the same Postgres instance.
	// server_diagnostics: same reasoning again — migration 0071 gives it no FK
	// to servers by design (a diagnosis must survive a delete race), so TRUNCATE
	// servers CASCADE never reaches it either. Without listing it here,
	// diagnostics_test.go's hardcoded "d1"/"d2" ids leak across freshStore()
	// calls and the second run in the same process hits
	// "duplicate key value violates unique constraint server_diagnostics_pkey"
	// instead of the intended assertions (found in review — the table had been
	// using testStore(t), which never truncates anything).
	// server_rename_intents: no FK to servers either (migration 0080 — the
	// intent must outlive the old id it is keyed by).
	// assistant_threads, assistant_usage: migration 0082 gives neither a FK to
	// servers/accounts (a thread/usage row must outlive the server or account
	// it references), so TRUNCATE servers CASCADE never reaches them; without
	// listing assistant_threads, leftover "t1" rows from one Assistant test
	// leak into the next freshStore() and inflate its
	// DeleteAssistantThreadsIdleSince count. assistant_messages needs no
	// separate entry — it FKs to assistant_threads ON DELETE CASCADE.
	// app_clients: migration 0081 (ADR-0084) — tests seed fixed client_ids
	// ("test-launcher" etc.), so leftovers collide across freshStore() calls;
	// CASCADE also truncates app_tokens via its FK to app_clients
	// (device_codes is listed explicitly too, below).
	reset := "TRUNCATE account_invites, account_members, server_ports, server_mods, backups, servers, ledger, webhook_events, device_codes, autotopup_settings, free_awake_usage, server_audit, server_events, server_player_samples, server_tick_minutes, node_join_tokens, fleet_events, contributions, server_diagnostics, server_rename_intents, app_clients, assistant_threads, assistant_usage, account_audit CASCADE; UPDATE wallets SET balance_micros = 0"
	t.Cleanup(func() { _, _ = s.pool.Exec(ctx, reset); s.Close() })
	_, _ = s.pool.Exec(ctx, reset)
	return s
}

func TestServerPortsCRUD(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"})
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	if err := s.AddServerPort(ctx, ServerPort{ServerID: srv.ID, Slot: 0, Proto: "udp", ContainerPort: 19132, Label: "Geyser"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	n, err := s.CountServerPorts(ctx, srv.ID)
	if err != nil || n != 1 {
		t.Fatalf("count: n=%d err=%v", n, err)
	}
	ports, err := s.ListServerPorts(ctx, srv.ID)
	if err != nil || len(ports) != 1 || ports[0].Proto != "udp" || ports[0].ContainerPort != 19132 {
		t.Fatalf("list: %+v err=%v", ports, err)
	}
	del, err := s.DeleteServerPort(ctx, srv.ID, 0)
	if err != nil || del != 1 {
		t.Fatalf("delete: del=%d err=%v", del, err)
	}
}

func TestGetServerHydratesPorts(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.AddServerPort(ctx, ServerPort{ServerID: srv.ID, Slot: 0, Proto: "udp", ContainerPort: 19132, Label: "Geyser"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	got, err := s.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(got.Ports) != 1 || got.Ports[0].ContainerPort != 19132 {
		t.Fatalf("ports not hydrated: %+v", got.Ports)
	}
}

func TestStoreCRUDAndState(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25575"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.State != "hibernated" {
		t.Fatalf("default state = %q, want hibernated", srv.State)
	}

	got, err := s.GetServerByHostname(ctx, "a.host")
	if err != nil || got.ID != "s1" {
		t.Fatalf("GetServerByHostname: %+v %v", got, err)
	}
	byID, err := s.GetServer(ctx, "s1")
	if err != nil || byID.Hostname != "a.host" {
		t.Fatalf("GetServer: %+v %v", byID, err)
	}

	upd, err := s.SetServerState(ctx, "s1", "running")
	if err != nil {
		t.Fatal(err)
	}
	if upd.State != "running" || upd.LastActiveAt == nil {
		t.Fatalf("after running: state=%q lastActive=%v", upd.State, upd.LastActiveAt)
	}

	list, err := s.ListServers(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListServers: %d %v", len(list), err)
	}

	n, err := s.DeleteServer(ctx, "s1")
	if err != nil || n != 1 {
		t.Fatalf("DeleteServer: %d %v", n, err)
	}
}

// A second create with the same id must return ErrDuplicateID (not a raw pgx
// unique-violation) so the API can map a real name collision to AlreadyExists.
func TestCreateServerDuplicateIDReturnsSentinel(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "dup1", Hostname: "dup.host", Container: "mc_dup1"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateServer(ctx, Server{ID: "dup1", Hostname: "dup2.host", Container: "mc_dup1b"})
	if !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("want ErrDuplicateID, got %v", err)
	}
}

// C1 (review fix, migration 0038): at most one free-plan server per account
// is enforced at the DB level via the servers_one_free_per_account partial
// unique index — the real backstop, since the API's app-level count check
// runs under a per-SERVER-id lock and can't stop two concurrent free-creates
// (different ids, same account) from both passing the count before either
// insert lands. Mirrors the sibling ErrDuplicateID test above, but for the
// free-tier index instead of the primary key.
func TestServersOneFreePerAccountIndexEnforced(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	if _, err := s.CreateServer(ctx, Server{ID: "free1", Hostname: "free1.host", Container: "mc_free1", AccountID: "default", Plan: "free"}); err != nil {
		t.Fatalf("first free create: %v", err)
	}

	// Second free-plan server, SAME account, different id -> the unique index
	// on (account_id) WHERE plan='free' fires; the store maps it to the
	// dedicated sentinel (not the generic ErrDuplicateID, which is keyed to
	// the id/primary-key collision instead).
	_, err := s.CreateServer(ctx, Server{ID: "free2", Hostname: "free2.host", Container: "mc_free2", AccountID: "default", Plan: "free"})
	if !errors.Is(err, ErrFreeTierLimitExceeded) {
		t.Fatalf("same account second free create: want ErrFreeTierLimitExceeded, got %v", err)
	}

	// A different account's free-plan server is unaffected (index is scoped
	// per account_id, not global).
	otherAccount := seedAccount(t, s)
	if _, err := s.CreateServer(ctx, Server{ID: "free3", Hostname: "free3.host", Container: "mc_free3", AccountID: otherAccount, Plan: "free"}); err != nil {
		t.Fatalf("different account free create: %v", err)
	}

	// A second METERED server for the SAME account as the first free server
	// is unaffected (the index's WHERE clause only covers plan='free').
	if _, err := s.CreateServer(ctx, Server{ID: "metered1", Hostname: "metered1.host", Container: "mc_metered1", AccountID: "default", Plan: "metered"}); err != nil {
		t.Fatalf("same account metered create: %v", err)
	}
}

func TestCreateServerTypeVersion(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	got, err := s.CreateServer(ctx, Server{ID: "tv1", Hostname: "tv.host", Container: "mc_tv1", AccountID: "default", RamMB: 2048, Type: "PURPUR", Version: "1.21.1"})
	if err != nil || got.Type != "PURPUR" || got.Version != "1.21.1" {
		t.Fatalf("type/version: %+v %v", got, err)
	}
	// defaults when empty
	def, err := s.CreateServer(ctx, Server{ID: "tv2", Hostname: "tv2.host", Container: "mc_tv2", AccountID: "default", RamMB: 2048})
	if err != nil || def.Type != "PAPER" || def.Version != "1.20.6" {
		t.Fatalf("defaults: %+v %v", def, err)
	}
}

// Any transition to running must stamp baked_at exactly once (ADR-0018):
// the first successful boot — bake or normal wake — marks the server baked.
func TestGetServerHydratesMods(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if _, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertServerMod(ctx, ServerMod{ServerID: "s1", Source: "modrinth", ProjectID: "geyser", Name: "Geyser"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetServer(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mods) != 1 || got.Mods[0].ProjectID != "geyser" {
		t.Fatalf("mods not hydrated: %+v", got.Mods)
	}
}

func TestSetServerStateMarksBakedOnce(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "h", Container: "mc_s1", Addr: "127.0.0.1:25600"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.BakedAt != nil {
		t.Fatal("new server must be unbaked")
	}
	if srv, err = s.SetServerState(ctx, "s1", "starting"); err != nil || srv.BakedAt != nil {
		t.Fatalf("starting must not bake: baked=%v err=%v", srv.BakedAt, err)
	}
	if srv, err = s.SetServerState(ctx, "s1", "running"); err != nil || srv.BakedAt == nil {
		t.Fatalf("running must bake: baked=%v err=%v", srv.BakedAt, err)
	}
	first := *srv.BakedAt
	if srv, err = s.SetServerState(ctx, "s1", "hibernated"); err != nil || srv.BakedAt == nil {
		t.Fatalf("hibernated must keep baked_at: baked=%v err=%v", srv.BakedAt, err)
	}
	if srv, err = s.SetServerState(ctx, "s1", "running"); err != nil || srv.BakedAt == nil || !srv.BakedAt.Equal(first) {
		t.Fatalf("second running must not re-stamp: baked=%v first=%v err=%v", srv.BakedAt, first, err)
	}
}

// TestSetServerReapWarned covers the free-tier reap warn-once marker
// (migration 0041, Task B5): a fresh server has no reap_warned_at, and
// SetServerReapWarned stamps it to a real, non-zero timestamp that GetServer
// then reflects too (round-trips through the DB, not just the returned row).
func TestSetServerReapWarned(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601", Plan: "free"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if srv.ReapWarnedAt != nil {
		t.Fatalf("new server must not be pre-warned, got %v", srv.ReapWarnedAt)
	}

	upd, err := s.SetServerReapWarned(ctx, "s1")
	if err != nil {
		t.Fatalf("SetServerReapWarned: %v", err)
	}
	if upd.ReapWarnedAt == nil || upd.ReapWarnedAt.IsZero() {
		t.Fatalf("ReapWarnedAt not stamped: %v", upd.ReapWarnedAt)
	}

	got, err := s.GetServer(ctx, "s1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ReapWarnedAt == nil || !got.ReapWarnedAt.Equal(*upd.ReapWarnedAt) {
		t.Fatalf("GetServer did not reflect reap_warned_at: got=%v want=%v", got.ReapWarnedAt, upd.ReapWarnedAt)
	}
}

// TestSetServerStateClearsReapWarnedOnWake covers the second Important
// review fix for Task B5: reap_warned_at must NOT persist forever once the
// server actually wakes (transitions to "running") -- otherwise a server
// warned in one idle stretch, woken, then abandoned again for a fresh 30-day
// stretch would be reaped with NO warning the second time around. A
// transition to any OTHER state (e.g. "hibernated") must leave an existing
// reap_warned_at untouched.
func TestSetServerStateClearsReapWarnedOnWake(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	if _, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601", Plan: "free"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	warned, err := s.SetServerReapWarned(ctx, "s1")
	if err != nil {
		t.Fatalf("SetServerReapWarned: %v", err)
	}
	if warned.ReapWarnedAt == nil {
		t.Fatal("precondition: server must be warned before this test's assertions matter")
	}

	// A transition to a non-running state (e.g. re-hibernating without ever
	// waking) must leave the warn marker alone.
	still, err := s.SetServerState(ctx, "s1", "hibernated")
	if err != nil {
		t.Fatalf("SetServerState hibernated: %v", err)
	}
	if still.ReapWarnedAt == nil {
		t.Fatal("a non-running transition must not clear reap_warned_at")
	}

	// The actual wake: transitioning to "running" must clear the marker so a
	// later idle stretch gets its own fresh warning.
	woke, err := s.SetServerState(ctx, "s1", "running")
	if err != nil {
		t.Fatalf("SetServerState running: %v", err)
	}
	if woke.ReapWarnedAt != nil {
		t.Fatalf("waking (running) must clear reap_warned_at, got %v", woke.ReapWarnedAt)
	}

	// Round-trips through the DB, not just the returned row.
	got, err := s.GetServer(ctx, "s1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ReapWarnedAt != nil {
		t.Fatalf("GetServer must reflect the cleared reap_warned_at, got %v", got.ReapWarnedAt)
	}
}

func TestServerStartErrorRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if srv.StartError != "" {
		t.Fatalf("new server start_error = %q, want empty", srv.StartError)
	}

	if err := s.SetServerStartError(ctx, srv.ID, "exited during startup (exit code 1):\nboom"); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, err := s.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.StartError != "exited during startup (exit code 1):\nboom" {
		t.Fatalf("start_error = %q", got.StartError)
	}

	if err := s.SetServerStartError(ctx, srv.ID, ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	got, _ = s.GetServer(ctx, srv.ID)
	if got.StartError != "" {
		t.Fatalf("after clear start_error = %q, want empty", got.StartError)
	}
}

// perf_preset ("" legacy / "v1" new) must survive the insert→read round-trip:
// BuildEnv and the preset seed both key off it (perf-preset-v1 spec).
func TestCreateServerPersistsPerfPreset(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	acc := mustAccount(t, st)
	s, err := st.CreateServer(ctx, Server{
		ID: "srv-preset-test", Hostname: "srv-preset-test.na.truetick.gg",
		Container: "mc_srv-preset-test", Addr: "127.0.0.1:30001",
		State: "hibernated", AccountID: acc, NodeID: "na-1",
		RamMB: 2048, Type: "PAPER", Version: "1.21", PerfPreset: "v1",
	})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	t.Cleanup(func() { st.DeleteServer(ctx, "srv-preset-test") }) //nolint:errcheck
	if s.PerfPreset != "v1" {
		t.Fatalf("PerfPreset = %q, want v1", s.PerfPreset)
	}
	got, err := st.GetServer(ctx, "srv-preset-test")
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.PerfPreset != "v1" {
		t.Fatalf("GetServer PerfPreset = %q, want v1", got.PerfPreset)
	}
}

// hostname_aliases (migration 0049) must round-trip through CreateServer and
// be rewritable via UpdateServerHostname (region-less hostnames: the apex
// hostname becomes primary, the old <slug>.<node>.truetick.gg form survives
// as an alias so players' saved addresses keep resolving).
func TestHostnameAliasesRoundTrip(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	acc := mustAccount(t, st)
	created, err := st.CreateServer(ctx, Server{
		ID: "aliastest", Hostname: "aliastest.truetick.gg", Container: "mc_aliastest",
		AccountID: acc, NodeID: "na-1", HostnameAliases: []string{"aliastest.na.truetick.gg"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(created.HostnameAliases) != 1 || created.HostnameAliases[0] != "aliastest.na.truetick.gg" {
		t.Fatalf("aliases not persisted: %+v", created.HostnameAliases)
	}
	updated, err := st.UpdateServerHostname(ctx, "aliastest", "aliastest.truetick.gg", []string{"aliastest.na.truetick.gg", "extra.na.truetick.gg"})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if len(updated.HostnameAliases) != 2 {
		t.Fatalf("want 2 aliases, got %+v", updated.HostnameAliases)
	}
}

// TestSetBedrockCrossplayRoundTrips covers the Geyser+Floodgate bundle flag
// (migration 0055): it replaces the old "derive from two modrinth
// server_mods rows" model with a real column that is the single source of
// truth provision.BuildEnv reads.
func TestSetBedrockCrossplayRoundTrips(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()

	srv, err := st.CreateServer(ctx, Server{ID: "bedrock1", Hostname: "bedrock1.host", Container: "mc_bedrock1", Addr: "127.0.0.1:25602"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if srv.BedrockCrossplay {
		t.Fatalf("a fresh server must not have crossplay on")
	}

	got, err := st.SetBedrockCrossplay(ctx, srv.ID, true)
	if err != nil {
		t.Fatalf("SetBedrockCrossplay: %v", err)
	}
	if !got.BedrockCrossplay {
		t.Fatalf("flag did not stick")
	}

	got, err = st.SetBedrockCrossplay(ctx, srv.ID, false)
	if err != nil {
		t.Fatalf("SetBedrockCrossplay off: %v", err)
	}
	if got.BedrockCrossplay {
		t.Fatalf("flag did not clear")
	}
}

// Бэкфилл идемпотентен и точен: JVM-серверы без стампа получают v2-jvm, PUMPKIN
// и уже проштампованные — нет. Миграция к моменту теста уже применена к пустой
// таблице, поэтому здесь исполняется тот же UPDATE, прочитанный ИЗ ФАЙЛА
// миграции: копия запроса в тесте проверяла бы копию, а не то, что поедет в прод.
func TestBackfillPerfPresetStampsOnlyJVMServers(t *testing.T) {
	ctx := context.Background()
	st := freshStore(t) // соседние тесты в этом файле берут стор так же

	// jvm-empty сеется НАПРЯМУЮ через st.pool.Exec, в обход CreateServer:
	// CreateServer подменяет пустой Type на "PAPER" через orDefault
	// (store.go:234, сам orDefault — store.go:684-689) ещё ДО INSERT, так что
	// путь CreateServer никогда не кладёт в БД настоящий type=''; строка
	// приехала бы дублем jvm-paper, а ветка upper(type) IN (..., '') в
	// миграции осталась бы непроверенной.
	//
	// servers несёт несколько NOT NULL-колонок без дефолта на уровне схемы:
	// hostname (UNIQUE), container, addr — все инлайн в 0001_servers.sql —
	// и node_id, у которого NOT NULL навешен ОТДЕЛЬНЫМ `ALTER COLUMN ... SET
	// NOT NULL` в 0022_nodes.sql:21 (а не инлайн в ADD COLUMN, как у всех
	// остальных колонок servers — это единственное исключение, проверил
	// грепом `ALTER TABLE servers ALTER COLUMN` по всем миграциям). Дефолт
	// 'na-1' в orDefault(srv.NodeID, "na-1") (store.go:241) — дефолт уровня
	// Go внутри CreateServer, на сырой INSERT он не действует никак. Тот же
	// прецедент и то же значение node_id='na-1' (сеет 0022_nodes.sql) —
	// в freetier_test.go:41-47 (TestCountServersByAccountAndPlan).
	// account_id и остальные колонки не указаны намеренно — уходят на
	// DEFAULT ('default' для account_id; строку accounts.id='default' сеет
	// сама 0002_billing.sql), чтобы эта строка не зависела от того, что FK
	// не гарантирует.
	if _, err := st.pool.Exec(ctx,
		`INSERT INTO servers (id, hostname, container, addr, node_id, type) VALUES ($1, $2, $3, '', 'na-1', '')`,
		"jvm-empty", "jvm-empty", "mc_jvm-empty",
	); err != nil {
		t.Fatalf("seed jvm-empty: %v", err)
	}
	// Доказательство, а не предположение: читаем type ИЗ БД до прогона
	// миграции и требуем, чтобы он был пуст. Если бы вставить пустой type
	// было нельзя (неизвестный констрейнт), тест обязан упасть здесь, а не
	// молча пройти проверкой ниже, которая не отличает '' от 'PAPER'.
	var gotType string
	if err := st.pool.QueryRow(ctx, `SELECT type FROM servers WHERE id = $1`, "jvm-empty").Scan(&gotType); err != nil {
		t.Fatalf("read back jvm-empty type: %v", err)
	}
	if gotType != "" {
		t.Fatalf("jvm-empty: type в БД = %q, want \"\" — INSERT не положил пустой type, ветка миграции не проверена", gotType)
	}

	// AccountID берём через mustAccount(t, st), а не литерал "acc" из брифа:
	// servers.account_id несёт настоящий FK на accounts(id) (0002_billing.sql),
	// а строку accounts.id='acc' никто не сеет. mustAccount возвращает
	// пре-сеянный "default" — так же, как остальные тесты в этом файле, что
	// создают серверы (TestCreateServerPersistsPerfPreset, TestHostnameAliasesRoundTrip).
	// Литерал "acc" здесь не прошёл бы молча по неверной причине — он бы
	// уронил весь seed-цикл на первом же CreateServer с foreign-key violation,
	// ещё до проверки jvm-empty ниже.
	acc := mustAccount(t, st)
	seed := []struct{ id, typ, preset string }{
		{"jvm-fabric", "FABRIC", ""},
		{"jvm-paper", "PAPER", ""},
		{"rust-pumpkin", "PUMPKIN", ""},
		{"proxy-velocity", "VELOCITY", ""},
		{"already-v1", "PAPER", "v1"},
	}
	for _, s := range seed {
		if _, err := st.CreateServer(ctx, Server{
			ID: s.id, Hostname: s.id, Container: "mc_" + s.id, AccountID: acc,
			RamMB: 1024, Type: s.typ, PerfPreset: s.preset,
		}); err != nil {
			t.Fatalf("seed %s: %v", s.id, err)
		}
	}

	up := backfillUpSQL(t)
	for i := 0; i < 2; i++ { // второй прогон обязан ничего не менять
		if _, err := st.pool.Exec(ctx, up); err != nil {
			t.Fatalf("прогон %d: %v", i+1, err)
		}
	}

	want := map[string]string{
		"jvm-fabric": "v2-jvm", "jvm-paper": "v2-jvm", "jvm-empty": "v2-jvm",
		"rust-pumpkin": "", "proxy-velocity": "", "already-v1": "v1",
	}
	for id, w := range want {
		srv, err := st.GetServer(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if srv.PerfPreset != w {
			t.Errorf("%s: PerfPreset = %q, want %q", id, srv.PerfPreset, w)
		}
	}
}

// backfillUpSQL возвращает Up-половину миграции 0063 как есть.
func backfillUpSQL(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("migrations", "0063_backfill_perf_preset_jvm.sql"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	up := s[strings.Index(s, "-- +goose Up"):strings.Index(s, "-- +goose Down")]
	if !strings.Contains(up, "UPDATE servers") {
		t.Fatal("не нашёл UPDATE в Up-секции миграции")
	}
	return up
}

func TestServerModInstallStateRoundTrip(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if _, err := st.CreateServer(ctx, Server{
		ID: "s-mv1", Hostname: "s-mv1.host", Container: "mc_s-mv1",
		AccountID: "default", RamMB: 2048,
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.UpsertServerMod(ctx, ServerMod{
		ServerID: "s-mv1", Source: "modrinth", ProjectID: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}
	// Новая строка не проверялась: пусто, а не "ok" — fail-open решается
	// читателем, не записью.
	mods, err := st.ListServerMods(ctx, "s-mv1")
	if err != nil || len(mods) != 1 {
		t.Fatalf("mods=%+v err=%v", mods, err)
	}
	if mods[0].InstallState != "" || mods[0].CheckedAt != nil {
		t.Fatalf("fresh row = %q/%v, want empty/nil", mods[0].InstallState, mods[0].CheckedAt)
	}

	prev, found, err := st.SetServerModInstallState(ctx, "s-mv1", "modrinth", "chunky", "prerelease_only")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("found = false, want true — the row exists")
	}
	if prev != "" {
		t.Fatalf("prev = %q, want the fresh row's empty pre-image", prev)
	}
	mods, _ = st.ListServerMods(ctx, "s-mv1")
	if mods[0].InstallState != "prerelease_only" {
		t.Fatalf("state = %q", mods[0].InstallState)
	}
	if mods[0].CheckedAt == nil {
		t.Fatal("checked_at must be stamped by the write, not by the caller")
	}
	firstCheckedAt := mods[0].CheckedAt

	// A re-confirm (same state already stored) must still ALWAYS stamp
	// checked_at (review round 3): the column means "when we last checked",
	// not "when the verdict last changed" — a row re-confirmed hourly for a
	// month that never actually flips must not tell a customer it was
	// checked a month ago. "changed" is now the CALLER's job, computed from
	// the returned true pre-image, not something the write itself decides by
	// skipping the row.
	time.Sleep(1100 * time.Millisecond) // proves checked_at DID move, not just that it's non-nil
	prev, found, err = st.SetServerModInstallState(ctx, "s-mv1", "modrinth", "chunky", "prerelease_only")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("found = false, want true")
	}
	if prev != "prerelease_only" {
		t.Fatalf("prev = %q, want prerelease_only (the true pre-image) — caller computes changed=(prev!=new)=false from this", prev)
	}
	mods, _ = st.ListServerMods(ctx, "s-mv1")
	if mods[0].CheckedAt == nil || !mods[0].CheckedAt.After(*firstCheckedAt) {
		t.Fatalf("checked_at did not advance on an unchanged re-confirm: was %v, now %v", firstCheckedAt, mods[0].CheckedAt)
	}

	// Смена версии обнуляет вердикт, но не трогает саму запись.
	n, err := st.InvalidateServerModVerdicts(ctx, "s-mv1")
	if err != nil || n != 1 {
		t.Fatalf("invalidated=%d err=%v", n, err)
	}
	mods, _ = st.ListServerMods(ctx, "s-mv1")
	if len(mods) != 1 || mods[0].InstallState != "" || mods[0].CheckedAt != nil {
		t.Fatalf("after invalidate = %+v", mods)
	}
}

// A row that never existed (review round 3) must report found=false, not an
// error — the FOR UPDATE CTE's RETURNING produces zero rows, which the pgx
// driver surfaces as pgx.ErrNoRows; the store wrapper must translate that
// into found=false rather than letting it leak as an error a caller has to
// special-case.
func TestServerModInstallStateMissingRowReportsNotFound(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if _, err := st.CreateServer(ctx, Server{
		ID: "s-mv-missing", Hostname: "s-mv-missing.host", Container: "mc_s-mv-missing",
		AccountID: "default", RamMB: 2048,
	}); err != nil {
		t.Fatal(err)
	}
	// Deliberately never UpsertServerMod'd — the row does not exist.
	prev, found, err := st.SetServerModInstallState(ctx, "s-mv-missing", "modrinth", "never-added", "ok")
	if err != nil {
		t.Fatalf("err = %v, want nil (not-found is not an error)", err)
	}
	if found {
		t.Fatal("found = true, want false — the row was never created")
	}
	if prev != "" {
		t.Fatalf("prev = %q, want empty on a not-found", prev)
	}
}

// TestListServerModsForCheckOrdersNeverCheckedFirst proves the revalidator's
// scan order, not just that rows come back. This matters because a version
// change (InvalidateServerModVerdicts) sets checked_at back to NULL on every
// row for a server — if NULLS FIRST regressed, freshly-invalidated rows would
// queue up BEHIND already-stale-but-checked ones instead of jumping the
// queue, quietly reopening the version-change hole this feature exists to
// close. testStore does not TRUNCATE between tests (unlike freshStore), and
// this query is intentionally global (no server_id filter — the revalidator
// scans the whole fleet), so other tests' rows can be interspersed in the
// result; we filter down to our own server's rows before asserting order.
func TestListServerModsForCheckOrdersNeverCheckedFirst(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	sid := "s-lc-" + randID()[:8]
	if _, err := st.CreateServer(ctx, Server{
		ID: sid, Hostname: sid + ".host", Container: "mc_" + sid,
		AccountID: "default", RamMB: 2048,
	}); err != nil {
		t.Fatal(err)
	}

	neverID := "never-" + randID()[:8]
	olderID := "older-" + randID()[:8]
	newerID := "newer-" + randID()[:8]
	uploadID := "upload-" + randID()[:8]

	for _, m := range []ServerMod{
		{ServerID: sid, Source: "modrinth", ProjectID: neverID, Name: "Never"},
		{ServerID: sid, Source: "modrinth", ProjectID: olderID, Name: "Older"},
		{ServerID: sid, Source: "modrinth", ProjectID: newerID, Name: "Newer"},
		{ServerID: sid, Source: "upload", ProjectID: uploadID, Name: "Upload"},
	} {
		if err := st.UpsertServerMod(ctx, m); err != nil {
			t.Fatalf("upsert %s: %v", m.ProjectID, err)
		}
	}

	// olderID and newerID get distinct checked_at stamps (server-side now());
	// neverID is left untouched so its checked_at stays NULL.
	if _, _, err := st.SetServerModInstallState(ctx, sid, "modrinth", olderID, "ok"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, _, err := st.SetServerModInstallState(ctx, sid, "modrinth", newerID, "ok"); err != nil {
		t.Fatal(err)
	}

	rows, err := st.ListServerModsForCheck(ctx, 100000)
	if err != nil {
		t.Fatal(err)
	}

	var ours []ServerMod
	for _, r := range rows {
		if r.ServerID != sid {
			continue
		}
		if r.ProjectID == uploadID {
			t.Fatalf("upload-source row leaked into ListServerModsForCheck: %+v", r)
		}
		ours = append(ours, r)
	}
	if len(ours) != 3 {
		t.Fatalf("expected 3 non-upload rows for %s, got %d: %+v", sid, len(ours), ours)
	}
	if ours[0].ProjectID != neverID {
		t.Fatalf("position 0 = %s, want never-checked %s (NULLS FIRST)", ours[0].ProjectID, neverID)
	}
	if ours[1].ProjectID != olderID {
		t.Fatalf("position 1 = %s, want older-stamped %s", ours[1].ProjectID, olderID)
	}
	if ours[2].ProjectID != newerID {
		t.Fatalf("position 2 = %s, want newer-stamped %s", ours[2].ProjectID, newerID)
	}

	// row_limit actually truncates: with everyone else's rows in the table
	// too, a limit of 1 must still return exactly 1.
	limited, err := st.ListServerModsForCheck(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 1 {
		t.Fatalf("row_limit=1 returned %d rows", len(limited))
	}
}
