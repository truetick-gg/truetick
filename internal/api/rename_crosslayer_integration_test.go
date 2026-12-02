//go:build dbintegration

package api

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/clouddns"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/registry"
	"mchost/internal/servermove"
	"mchost/internal/store"
)

// I4 (final review): one test across the real layers — Postgres (store),
// registry.Cache (the write-through the edge and the agents read) and
// api.Service — with fakes only where a real one needs a machine: the node
// router (records the node step), DNS and the controller locks. The unit
// tests of each layer fake the one below it; this one proves they agree.
//
// Build tag dbintegration (internal/eval/checks.DBIntegrationTag): the gate and
// CI compile it in when they have a database; plain `go test ./...` without one
// never sees it. Run it by hand with
//   TEST_DATABASE_URL=... go test -tags dbintegration ./internal/api/ -run CrossLayer
//
// It runs in its OWN database, created and dropped here: `go test ./...` runs
// packages in parallel, and the store suite truncates the shared test
// database under anyone else's feet.

// isolatedDatabase creates a fresh database next to TEST_DATABASE_URL's and
// returns its DSN; the database is dropped when the test ends.
func isolatedDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Fatal("TEST_DATABASE_URL not set — the dbintegration tag asks for a database (the merge gate passes both)")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect %s: %v", base, err)
	}
	name := fmt.Sprintf("mchost_xlayer_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		admin.Close(ctx)
		t.Fatalf("create database %s: %v", name, err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Logf("drop database %s: %v", name, err)
		}
		admin.Close(context.Background())
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// crossLayer is the real store + real cache + api.Service rig.
type crossLayer struct {
	st     *store.Store
	cache  *registry.Cache
	svc    *Service
	router *fakeRouter
	dns    *clouddns.Fake
	dsn    string
}

func newCrossLayer(t *testing.T) *crossLayer {
	t.Helper()
	ctx := context.Background()
	dsn := isolatedDatabase(t)
	if err := store.RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	st, err := store.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	c := &crossLayer{dsn: dsn}
	c.exec(t, `INSERT INTO nodes (id, region, label, kind) VALUES ('eu-5', 'eu', 'EU test', 'remote') ON CONFLICT (id) DO NOTHING`)
	if _, err := st.CreateServer(ctx, store.Server{
		ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple",
		Addr: "127.0.0.1:25707", NodeID: "eu-5", RamMB: 4096, Plan: "metered",
	}); err != nil {
		t.Fatalf("create maple: %v", err)
	}
	cache, err := registry.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	router := &fakeRouter{capacityOK: true}
	svc := NewService(cache, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, nil, &fakeAdmin{},
		&fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, router)
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	svc.SetCloudDNS(dns)
	svc.SetDomain("truetick.gg")
	svc.SetRegionlessHostnames(true)
	svc.SetNodeRegistry([]store.Node{{ID: "eu-5", Region: "eu", State: "active", PublicHost: "eu5.truetick.gg", PublicIP: "203.0.113.50"}})
	svc.SetNameStore(st)
	latch := servermove.NewInflight()
	svc.SetRenameLatch(latch)
	svc.SetMoveWatcher(latch)
	svc.SetServerRenameOwnerEnabled(true)
	svc.SetAuditStore(&fakeAuditStore{})
	svc.SetDatabaseStore(newFakeDatabaseStore())
	svc.renameRereadWait = func(time.Duration) {}
	return &crossLayer{st: st, cache: cache, svc: svc, router: router, dns: dns, dsn: dsn}
}

// exec runs raw SQL in the rig's database (expiry forcing, cooldown reset).
func (c *crossLayer) exec(t *testing.T, sql string) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), c.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (c *crossLayer) rename(t *testing.T, from, to string) *pb.Server {
	t.Helper()
	got, err := c.svc.RenameServer(ownerCtx("default"), renameReq(from, to))
	if err != nil {
		t.Fatalf("RenameServer(%s -> %s): %v", from, to, err)
	}
	return got
}

// assertNames: every former-primary alias of id is a hold of id in the
// database, every hold of id has its alias, and the cache resolves each.
func (c *crossLayer) assertNames(t *testing.T, id string, wantHeld ...string) {
	t.Helper()
	ctx := context.Background()
	row, err := c.st.GetServer(ctx, id)
	if err != nil {
		t.Fatalf("GetServer(%s): %v", id, err)
	}
	var held []string
	for _, a := range store.HeldHostnames(row) {
		label, _, _ := strings.Cut(a, ".")
		held = append(held, label)
		if owner, kind, _, _ := c.st.LookupName(ctx, label); kind != "hold" || owner != id {
			t.Errorf("%s answers for %s but LookupName(%s) = (%q, %q)", a, id, label, owner, kind)
		}
		if b, ok := c.cache.Resolve(a); !ok || b.ID != id {
			t.Errorf("cache.Resolve(%s) = %+v, %v — want %s", a, b, ok, id)
		}
	}
	if strings.Join(held, ",") != strings.Join(wantHeld, ",") {
		t.Errorf("%s holds %v, want %v", id, held, wantHeld)
	}
	holds, err := c.st.ListLiveNameHolds(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range holds {
		if !strings.Contains(strings.Join(row.HostnameAliases, ","), h.Name+".truetick.gg") {
			t.Errorf("live hold %q of %s has no alias", h.Name, id)
		}
	}
}

func TestRenameCrossLayerOnRealPostgres(t *testing.T) {
	c := newCrossLayer(t)
	ctx := context.Background()

	// 1. maple -> quince: node step, commit, cache, DNS, GetServer.
	c.dns.Records["maple.truetick.gg"] = "203.0.113.50"
	c.dns.Comments["maple.truetick.gg"] = clouddns.MarkerFor("truetick.gg")
	got := c.rename(t, "maple", "quince")
	if got.Id != "quince" || got.Hostname != "quince.truetick.gg" {
		t.Fatalf("rename answer = %s / %s", got.Id, got.Hostname)
	}
	if len(c.router.renames) != 1 || c.router.renames[0] != "eu-5:maple->quince" {
		t.Fatalf("node step = %v", c.router.renames)
	}
	srv, err := c.svc.GetServer(ownerCtx("default"), &pb.GetServerRequest{Id: "quince"})
	if err != nil {
		t.Fatalf("GetServer(quince): %v", err)
	}
	if srv.Id != "quince" || srv.Hostname != "quince.truetick.gg" || srv.Renaming || srv.NextRenameAt == "" {
		t.Fatalf("GetServer(quince) = id %s host %s renaming %v next %q", srv.Id, srv.Hostname, srv.Renaming, srv.NextRenameAt)
	}
	if len(srv.PreviousNames) != 1 || srv.PreviousNames[0].Name != "maple" {
		t.Fatalf("previous names = %+v, want [maple]", srv.PreviousNames)
	}
	if _, err := c.svc.GetServer(ownerCtx("default"), &pb.GetServerRequest{Id: "maple"}); err == nil {
		t.Fatal("GetServer(maple) still answers after the rename")
	}
	if rec, ok := c.cache.Get("quince"); !ok || rec.Addr != "127.0.0.1:25707" || rec.Container != "mc_quince" {
		t.Fatalf("cache record = %+v, %v — want the same addr under mc_quince", rec, ok)
	}
	if c.dns.Records["quince.truetick.gg"] != "203.0.113.50" || c.dns.Comments["maple.truetick.gg"] != clouddns.AliasPinComment {
		t.Fatalf("DNS after rename: records %v comments %v", c.dns.Records, c.dns.Comments)
	}
	c.assertNames(t, "quince", "maple")

	// 2. The hold expires; the sweep frees the name everywhere.
	c.exec(t, `UPDATE server_names SET expires_at = now() - interval '1 minute' WHERE name = 'maple'`)
	if err := c.svc.SweepNameHolds(ctx); err != nil {
		t.Fatal(err)
	}
	if _, kind, _, _ := c.st.LookupName(ctx, "maple"); kind != "" {
		t.Fatalf("maple kind = %q after the sweep, want free", kind)
	}
	if b, ok := c.cache.Resolve("maple.truetick.gg"); ok {
		t.Fatalf("cache still resolves maple.truetick.gg to %s", b.ID)
	}
	if _, ok := c.dns.Records["maple.truetick.gg"]; ok {
		t.Fatal("maple.truetick.gg still in DNS")
	}
	c.assertNames(t, "quince")

	// 3. Rename again, into a fresh name (cooldown moved back by hand: the
	// owner's 7 days are not this test's subject).
	c.exec(t, `UPDATE servers SET renamed_at = now() - interval '8 days' WHERE id = 'quince'`)
	c.rename(t, "quince", "waffle")
	c.assertNames(t, "waffle", "quince")
	if _, kind, _, _ := c.st.LookupName(ctx, "maple"); kind != "" {
		t.Fatalf("maple kind = %q — a released name came back", kind)
	}
}

// listThenRename is the real name store whose ListExpiredNameHolds, once,
// lets a rename of the listed holder commit before the sweep continues —
// C1 ordering 1 across the real layers.
type listThenRename struct {
	*store.Store
	once func()
}

func (l *listThenRename) ListExpiredNameHolds(ctx context.Context) ([]store.NameHold, error) {
	holds, err := l.Store.ListExpiredNameHolds(ctx)
	if l.once != nil {
		f := l.once
		l.once = nil
		f()
	}
	return holds, err
}

// C1, both orderings, through api.Service on real Postgres.
func TestRenameAndSweepRaceCrossLayer(t *testing.T) {
	t.Run("sweep lists, the holder is renamed, sweep continues", func(t *testing.T) {
		c := newCrossLayer(t)
		ctx := context.Background()
		c.rename(t, "maple", "quince")
		c.exec(t, `UPDATE server_names SET expires_at = now() - interval '1 minute' WHERE name = 'maple'`)
		c.exec(t, `UPDATE servers SET renamed_at = now() - interval '8 days' WHERE id = 'quince'`)
		c.dns.Records["maple.truetick.gg"] = "203.0.113.50"
		names := &listThenRename{Store: c.st}
		names.once = func() { c.rename(t, "quince", "waffle") }
		c.svc.SetNameStore(names)

		if err := c.svc.SweepNameHolds(ctx); err != nil {
			t.Fatal(err)
		}
		if owner, kind, _, _ := c.st.LookupName(ctx, "maple"); kind != "hold" || owner != "waffle" {
			t.Fatalf("LookupName(maple) = (%q, %q) — the sweep freed a name that still answers for waffle", owner, kind)
		}
		if _, ok := c.dns.Records["maple.truetick.gg"]; !ok {
			t.Fatal("the sweep deleted maple's record while the name still answers for waffle")
		}
		c.assertNames(t, "waffle", "maple", "quince")
		if _, err := c.st.CreateServer(ctx, store.Server{ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple"}); err == nil {
			t.Fatal("another server could be created under a name that answers for waffle")
		}

		// The next sweep finds the hold under its new id and releases it.
		if err := c.svc.SweepNameHolds(ctx); err != nil {
			t.Fatal(err)
		}
		if _, kind, _, _ := c.st.LookupName(ctx, "maple"); kind != "" {
			t.Fatalf("maple kind = %q after the second sweep, want free", kind)
		}
		c.assertNames(t, "waffle", "quince")
	})

	t.Run("a sweep while the holder's rename runs", func(t *testing.T) {
		c := newCrossLayer(t)
		ctx := context.Background()
		c.rename(t, "maple", "quince")
		c.exec(t, `UPDATE server_names SET expires_at = now() - interval '1 minute' WHERE name = 'maple'`)
		c.exec(t, `UPDATE servers SET renamed_at = now() - interval '8 days' WHERE id = 'quince'`)
		// The sweep runs between the rename's gate read and its commit (the
		// node step): the latch keeps it off the holder entirely.
		swept := false
		c.router.onRename = func() {
			c.router.onRename = nil
			swept = true
			if err := c.svc.SweepNameHolds(ctx); err != nil {
				t.Error(err)
			}
		}
		c.rename(t, "quince", "waffle")
		if !swept {
			t.Fatal("the sweep never ran inside the rename")
		}
		if owner, kind, _, _ := c.st.LookupName(ctx, "maple"); kind != "hold" || owner != "waffle" {
			t.Fatalf("LookupName(maple) = (%q, %q), want the hold, now of waffle", owner, kind)
		}
		c.assertNames(t, "waffle", "maple", "quince")
	})
}
