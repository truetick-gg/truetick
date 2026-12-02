package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/dbprov"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeDatabaseStore is an in-memory implementation of DatabaseStore for tests.
type fakeDatabaseStore struct {
	m map[string]store.ServerDatabase // keyed by serverID
}

func newFakeDatabaseStore() *fakeDatabaseStore {
	return &fakeDatabaseStore{m: map[string]store.ServerDatabase{}}
}

func (f *fakeDatabaseStore) CreateServerDatabase(_ context.Context, db store.ServerDatabase) (store.ServerDatabase, error) {
	f.m[db.ServerID] = db
	return db, nil
}

func (f *fakeDatabaseStore) GetServerDatabase(_ context.Context, serverID string) (store.ServerDatabase, error) {
	if d, ok := f.m[serverID]; ok {
		return d, nil
	}
	return store.ServerDatabase{}, pgx.ErrNoRows
}

func (f *fakeDatabaseStore) DeleteServerDatabase(_ context.Context, serverID string) error {
	delete(f.m, serverID)
	return nil
}

func (f *fakeDatabaseStore) SetServerDatabasePassword(_ context.Context, serverID, password string) (store.ServerDatabase, error) {
	d, ok := f.m[serverID]
	if !ok {
		return store.ServerDatabase{}, pgx.ErrNoRows
	}
	d.DBPassword = password
	f.m[serverID] = d
	return d, nil
}

// newDBTestService returns a Service with one hibernated server "s1" owned by
// "acct-1", wired to the provided fakeRouter + fakeDatabaseStore.
func newDBTestService(t *testing.T, fr *fakeRouter, fds *fakeDatabaseStore) *Service {
	t.Helper()
	fc := newFakeCache()
	fc.put("s1", "acct-1", "hibernated")
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetDatabaseStore(fds)
	return svc
}

// ---- CreateServerDatabase -----------------------------------------------

func TestCreateServerDatabaseDerivesIdentAndCallsRouter(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)
	ctx := ownerCtx("acct-1")

	resp, err := svc.CreateServerDatabase(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("CreateServerDatabase: %v", err)
	}

	// The ident is fresh, never derived from the server ID (sec-02): the one
	// the router got must be a valid node identifier and reach both the
	// response and the store unchanged.
	wantIdent := fr.createDBName
	if err := dbprov.ValidateIdent(wantIdent); err != nil {
		t.Errorf("router got ident %q, not a valid node identifier: %v", wantIdent, err)
	}
	if fr.createDBName != wantIdent || fr.createDBUser != wantIdent {
		t.Errorf("router called with name=%q user=%q, want both %q", fr.createDBName, fr.createDBUser, wantIdent)
	}
	if fr.createDBServerID != "s1" {
		t.Errorf("router.createDBServerID = %q, want %q", fr.createDBServerID, "s1")
	}

	// Response must be present with the ident, host, and port from the router.
	if !resp.Present {
		t.Fatal("response should be present")
	}
	if resp.DbName != wantIdent || resp.DbUser != wantIdent {
		t.Errorf("resp db_name=%q db_user=%q, want both %q", resp.DbName, resp.DbUser, wantIdent)
	}
	if resp.Host == "" || resp.Port == 0 {
		t.Errorf("resp host=%q port=%d, expected non-empty from router", resp.Host, resp.Port)
	}

	// Password must be alphanumeric (never logged, but we can verify format).
	if resp.DbPassword == "" {
		t.Error("response must include the plaintext password")
	}
	for _, c := range resp.DbPassword {
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			t.Errorf("password contains non-alnum character %q", c)
		}
	}

	// Record must be persisted in the store.
	stored, err := fds.GetServerDatabase(ctx, "s1")
	if err != nil {
		t.Fatalf("GetServerDatabase after create: %v", err)
	}
	if stored.DBName != wantIdent || stored.DBPassword == "" || stored.Host == "" {
		t.Errorf("persisted record incomplete: %+v", stored)
	}
}

func TestCreateServerDatabaseFailsWhenAlreadyExists(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)
	ctx := ownerCtx("acct-1")

	// Seed an existing record.
	fds.m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "ss1", DBUser: "ss1", DBPassword: "pw", Host: "db.example.com", Port: 3306}

	_, err := svc.CreateServerDatabase(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
}

func TestCreateServerDatabaseDoesNotWakeHibernatedServer(t *testing.T) {
	// The critical no-wake invariant: creating a database must not call
	// EnsureRunning or StartAsync even when the server is hibernated.
	fr := &fakeRouter{}
	ctl := &fakeCtl{}
	fc := newFakeCache()
	fc.put("s1", "acct-1", "hibernated")
	fds := newFakeDatabaseStore()

	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetDatabaseStore(fds)

	ctx := ownerCtx("acct-1")
	if _, err := svc.CreateServerDatabase(ctx, &pb.ServerDatabaseRequest{Id: "s1"}); err != nil {
		t.Fatalf("CreateServerDatabase: %v", err)
	}

	// Neither EnsureRunning nor StartAsync may have been called.
	if ctl.started != "" {
		t.Errorf("CreateServerDatabase must not wake the server: ctl.started = %q", ctl.started)
	}
	if fr.started != "" {
		t.Errorf("CreateServerDatabase must not wake the server: router.started = %q", fr.started)
	}
}

func TestCreateServerDatabaseNonOwnerRejected(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)

	_, err := svc.CreateServerDatabase(ownerCtx("other-account"), &pb.ServerDatabaseRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for non-owner, got %v", err)
	}
}

// ---- GetServerDatabase --------------------------------------------------

func TestGetServerDatabasePresentAndAbsent(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)
	ctx := ownerCtx("acct-1")

	// Absent → present=false, no error.
	resp, err := svc.GetServerDatabase(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("GetServerDatabase absent: %v", err)
	}
	if resp.Present {
		t.Error("absent database should return present=false")
	}

	// Seed a record.
	fds.m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "ss1", DBUser: "ss1", DBPassword: "pw", Host: "db.example.com", Port: 3306}

	resp, err = svc.GetServerDatabase(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("GetServerDatabase present: %v", err)
	}
	if !resp.Present {
		t.Error("existing database should return present=true")
	}
	if resp.DbName != "ss1" || resp.Host != "db.example.com" || resp.Port != 3306 {
		t.Errorf("unexpected resp: %+v", resp)
	}
}

// ---- RotateServerDatabasePassword ---------------------------------------

func TestRotateServerDatabasePasswordUpdatesRouterAndStore(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)
	ctx := ownerCtx("acct-1")

	// Seed existing DB.
	fds.m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "ss1", DBUser: "ss1", DBPassword: "oldpw", Host: "db.example.com", Port: 3306}

	resp, err := svc.RotateServerDatabasePassword(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("RotateServerDatabasePassword: %v", err)
	}
	if !resp.Present {
		t.Error("rotate must return present=true")
	}
	// Router must have been called with the correct user.
	if fr.rotateDBUser != "ss1" {
		t.Errorf("router.rotateDBUser = %q, want %q", fr.rotateDBUser, "ss1")
	}
	// New password must differ from old.
	if resp.DbPassword == "oldpw" {
		t.Error("rotated password should differ from original")
	}
	// Store must be updated.
	stored, _ := fds.GetServerDatabase(ctx, "s1")
	if stored.DBPassword != resp.DbPassword {
		t.Errorf("store password %q != resp password %q", stored.DBPassword, resp.DbPassword)
	}
}

func TestRotateServerDatabasePasswordNotFoundWhenAbsent(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)
	ctx := ownerCtx("acct-1")

	_, err := svc.RotateServerDatabasePassword(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound when no database, got %v", err)
	}
}

// ---- DropServerDatabase -------------------------------------------------

func TestDropServerDatabaseCallsRouterAndDeletesRecord(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)
	ctx := ownerCtx("acct-1")

	// Seed existing DB.
	fds.m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "ss1", DBUser: "ss1", DBPassword: "pw", Host: "db.example.com", Port: 3306}

	resp, err := svc.DropServerDatabase(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("DropServerDatabase: %v", err)
	}
	if resp.Present {
		t.Error("drop must return present=false")
	}

	// Router must have been called.
	if fr.dropDBServerID != "s1" || fr.dropDBName != "ss1" || fr.dropDBUser != "ss1" {
		t.Errorf("router drop: serverID=%q name=%q user=%q", fr.dropDBServerID, fr.dropDBName, fr.dropDBUser)
	}

	// Record must be deleted from store.
	if _, err := fds.GetServerDatabase(ctx, "s1"); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("record should be deleted after drop, got err=%v", err)
	}
}

func TestDropServerDatabaseIdempotentWhenAbsent(t *testing.T) {
	fr := &fakeRouter{}
	fds := newFakeDatabaseStore()
	svc := newDBTestService(t, fr, fds)
	ctx := ownerCtx("acct-1")

	// No database — should succeed without calling the router.
	resp, err := svc.DropServerDatabase(ctx, &pb.ServerDatabaseRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("DropServerDatabase absent: %v", err)
	}
	if resp.Present {
		t.Error("absent drop must return present=false")
	}
	// Router must NOT have been called.
	if fr.dropDBServerID != "" {
		t.Errorf("router drop called when db absent: serverID=%q", fr.dropDBServerID)
	}
}

// ---- sec-02: one database per server, never shared -------------------------

// mariaNode is one node's MariaDB as the API sees it through the router. It is
// deliberately lenient — CREATE keeps a taken name and its user's password, as
// the node did before dbprov refused taken names — so the tests below prove
// the API layer alone never hands two servers the same database; the node's
// own refusal is tested in internal/dbprov.
type mariaNode struct {
	fakeRouter
	dbs     map[string]bool   // database name → exists
	users   map[string]string // user → password
	created []string          // database names passed to CreateDatabase, in order
	dropped []string          // database names passed to DropDatabase, in order
}

func newMariaNode() *mariaNode {
	return &mariaNode{dbs: map[string]bool{}, users: map[string]string{}}
}

func (n *mariaNode) CreateDatabase(_ context.Context, _, dbName, dbUser, password string) (string, int32, error) {
	n.created = append(n.created, dbName)
	n.dbs[dbName] = true
	if _, taken := n.users[dbUser]; !taken {
		n.users[dbUser] = password
	}
	return "172.17.0.1", 3306, nil
}

func (n *mariaNode) DropDatabase(_ context.Context, _, dbName, dbUser string) error {
	n.dropped = append(n.dropped, dbName)
	delete(n.dbs, dbName)
	delete(n.users, dbUser)
	return nil
}

func (n *mariaNode) RotateDatabasePassword(_ context.Context, _, dbUser, password string) error {
	if _, ok := n.users[dbUser]; !ok {
		return fmt.Errorf("ALTER USER: no account %q", dbUser)
	}
	n.users[dbUser] = password
	return nil
}

// newTwoTenantDBService wires two servers on one node whose ids differ only by
// a dash — "a-b" (acct-1) and "ab" (acct-2), both valid names — to node.
func newTwoTenantDBService(t *testing.T, node *mariaNode, ds DatabaseStore) *Service {
	t.Helper()
	fc := newFakeCache()
	fc.put("a-b", "acct-1", "hibernated")
	fc.put("ab", "acct-2", "hibernated")
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, node)
	svc.SetDatabaseStore(ds)
	return svc
}

// createDB creates srvID's database as its owner acct, failing the test on error.
func createDB(t *testing.T, svc *Service, acct, srvID string) *pb.ServerDatabase {
	t.Helper()
	db, err := svc.CreateServerDatabase(ownerCtx(acct), &pb.ServerDatabaseRequest{Id: srvID})
	if err != nil {
		t.Fatalf("CreateServerDatabase(%s): %v", srvID, err)
	}
	return db
}

// TestDatabaseIdentUniqueForDashedIDs: the ident used to be the server id with
// every non-[a-z0-9_] character stripped, so "a-b" and "ab" both got "sab" —
// one database and one user shared by two accounts (sec-02).
func TestDatabaseIdentUniqueForDashedIDs(t *testing.T) {
	node := newMariaNode()
	svc := newTwoTenantDBService(t, node, newFakeDatabaseStore())

	a := createDB(t, svc, "acct-1", "a-b")
	b := createDB(t, svc, "acct-2", "ab")

	if a.DbName == b.DbName || a.DbUser == b.DbUser {
		t.Fatalf("a-b and ab share database %q / user %q", a.DbName, a.DbUser)
	}
	for _, d := range []*pb.ServerDatabase{a, b} {
		if err := dbprov.ValidateIdent(d.DbName); err != nil {
			t.Errorf("ident %q would be refused by the node: %v", d.DbName, err)
		}
		if d.DbUser != d.DbName {
			t.Errorf("server %s: user %q differs from database %q", d.ServerId, d.DbUser, d.DbName)
		}
	}
}

// TestDatabaseIdentIsFreshPerCreate: the ident is not a function of the id,
// so a database created again after a drop — or by a new server under a name
// another server held before a rename — never meets an old one.
func TestDatabaseIdentIsFreshPerCreate(t *testing.T) {
	node := newMariaNode()
	svc := newTwoTenantDBService(t, node, newFakeDatabaseStore())

	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		d := createDB(t, svc, "acct-1", "a-b")
		if seen[d.DbName] {
			t.Fatalf("create #%d reused ident %q", i+1, d.DbName)
		}
		seen[d.DbName] = true
		if _, err := svc.DropServerDatabase(ownerCtx("acct-1"), &pb.ServerDatabaseRequest{Id: "a-b"}); err != nil {
			t.Fatalf("DropServerDatabase: %v", err)
		}
	}
}

// TestDropSecondServerKeepsFirstDatabase: whatever the second tenant does to
// its own database — drop it, or delete its server — the first tenant's
// database and credentials survive. With the shared ident, "ab"'s drop ran
// DROP DATABASE `sab`: "a-b"'s players, economy and AuthMe hashes.
func TestDropSecondServerKeepsFirstDatabase(t *testing.T) {
	for _, tc := range []struct {
		name    string
		destroy func(*Service) error
	}{
		{"drop database", func(svc *Service) error {
			_, err := svc.DropServerDatabase(ownerCtx("acct-2"), &pb.ServerDatabaseRequest{Id: "ab"})
			return err
		}},
		{"delete server", func(svc *Service) error {
			_, err := svc.DeleteServer(ownerCtx("acct-2"), &pb.DeleteServerRequest{Id: "ab"})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newMariaNode()
			svc := newTwoTenantDBService(t, node, newFakeDatabaseStore())
			first := createDB(t, svc, "acct-1", "a-b")
			second := createDB(t, svc, "acct-2", "ab")

			if err := tc.destroy(svc); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			if len(node.dropped) != 1 || node.dropped[0] != second.DbName {
				t.Errorf("node drops = %v, want exactly ab's database %q", node.dropped, second.DbName)
			}
			if !node.dbs[first.DbName] {
				t.Fatalf("a-b's database %q is gone after ab's %s", first.DbName, tc.name)
			}
			if got := node.users[first.DbUser]; got != first.DbPassword {
				t.Errorf("a-b's password on the node = %q, want the one a-b holds (%q)", got, first.DbPassword)
			}
		})
	}
}

// TestRotateSecondServerKeepsFirstCredentials: with the shared ident, "ab"'s
// rotate ran ALTER USER on "a-b"'s account — acct-2 received a working
// password to a-b's database and a-b's plugins were locked out.
func TestRotateSecondServerKeepsFirstCredentials(t *testing.T) {
	node := newMariaNode()
	svc := newTwoTenantDBService(t, node, newFakeDatabaseStore())
	first := createDB(t, svc, "acct-1", "a-b")
	createDB(t, svc, "acct-2", "ab")

	rotated, err := svc.RotateServerDatabasePassword(ownerCtx("acct-2"), &pb.ServerDatabaseRequest{Id: "ab"})
	if err != nil {
		t.Fatalf("RotateServerDatabasePassword(ab): %v", err)
	}
	if got := node.users[first.DbUser]; got != first.DbPassword {
		t.Fatalf("a-b's password on the node = %q after ab's rotate, want a-b's own (%q)", got, first.DbPassword)
	}
	if got := node.users[rotated.DbUser]; got != rotated.DbPassword {
		t.Errorf("ab's rotated password is not the one on the node for %q", rotated.DbUser)
	}
}

// persistFailStore makes the row insert report an error. landed: the insert
// took effect anyway (an error reported after the commit went through).
// winner: a concurrent create for the same server inserted its row first.
type persistFailStore struct {
	*fakeDatabaseStore
	landed bool
	winner *store.ServerDatabase
}

func (p persistFailStore) CreateServerDatabase(_ context.Context, db store.ServerDatabase) (store.ServerDatabase, error) {
	switch {
	case p.winner != nil:
		p.m[db.ServerID] = *p.winner
		return store.ServerDatabase{}, errors.New(`duplicate key value violates unique constraint "server_databases_pkey"`)
	case p.landed:
		p.m[db.ServerID] = db
	}
	return store.ServerDatabase{}, errors.New("insert: connection reset by peer")
}

// TestCreateServerDatabaseSettlesAnUnrecordedDatabaseByTheRow: the node made
// the database but the row insert reported an error. The server_databases row
// is the only record of which database is a server's, so it decides:
//   - no row: nothing will ever reach the new database — drop it, report the error;
//   - a row naming the new ident: the insert landed after all — the create succeeded;
//   - a row naming another ident: a concurrent create for this server won —
//     drop ours, answer "already exists" as the up-front check would have.
func TestCreateServerDatabaseSettlesAnUnrecordedDatabaseByTheRow(t *testing.T) {
	t.Run("no row", func(t *testing.T) {
		node := newMariaNode()
		svc := newTwoTenantDBService(t, node, persistFailStore{fakeDatabaseStore: newFakeDatabaseStore()})
		_, err := svc.CreateServerDatabase(ownerCtx("acct-1"), &pb.ServerDatabaseRequest{Id: "a-b"})
		if status.Code(err) != codes.Internal {
			t.Fatalf("code = %v, want Internal", status.Code(err))
		}
		if len(node.created) != 1 || node.dbs[node.created[0]] {
			t.Fatalf("created %v, left on node %v — an unrecorded database must be dropped", node.created, node.dbs)
		}
	})
	t.Run("row landed", func(t *testing.T) {
		node := newMariaNode()
		fds := newFakeDatabaseStore()
		svc := newTwoTenantDBService(t, node, persistFailStore{fakeDatabaseStore: fds, landed: true})
		d, err := svc.CreateServerDatabase(ownerCtx("acct-1"), &pb.ServerDatabaseRequest{Id: "a-b"})
		if err != nil {
			t.Fatalf("CreateServerDatabase: %v — the row names this create's database, so it succeeded", err)
		}
		if len(node.created) != 1 || d.DbName != node.created[0] || !node.dbs[d.DbName] || len(node.dropped) != 0 {
			t.Fatalf("resp %q, node created %v dropped %v — the recorded database must be kept and returned", d.DbName, node.created, node.dropped)
		}
		if got := fds.m["a-b"]; got.DBName != d.DbName || got.DBPassword != d.DbPassword {
			t.Errorf("row %+v does not match the response", got)
		}
	})
	t.Run("concurrent create won", func(t *testing.T) {
		node := newMariaNode()
		winner := store.ServerDatabase{ServerID: "a-b", DBName: "s_000000000000", DBUser: "s_000000000000", DBPassword: "winner-pw"}
		node.dbs[winner.DBName] = true
		node.users[winner.DBUser] = winner.DBPassword
		svc := newTwoTenantDBService(t, node, persistFailStore{fakeDatabaseStore: newFakeDatabaseStore(), winner: &winner})
		_, err := svc.CreateServerDatabase(ownerCtx("acct-1"), &pb.ServerDatabaseRequest{Id: "a-b"})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("code = %v (%v), want FailedPrecondition", status.Code(err), err)
		}
		if len(node.created) != 1 || node.dbs[node.created[0]] {
			t.Fatalf("our unrecorded database %v is still on the node", node.created)
		}
		if !node.dbs[winner.DBName] || node.users[winner.DBUser] != winner.DBPassword {
			t.Fatal("the winning create's database or credentials were touched")
		}
	})
}
