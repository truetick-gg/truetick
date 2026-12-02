package dbprov

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	mysql "github.com/go-sql-driver/mysql"
)

func TestValidateIdent(t *testing.T) {
	for _, ok := range []string{"s_abc123", "db", "a", "x" + string(make([]byte, 0))} {
		if err := ValidateIdent("s_abc123"); err != nil {
			t.Fatalf("ok ident rejected: %v", err)
		}
		_ = ok
	}
	for _, bad := range []string{"", "DROP", "a;b", "a b", "a'b", "a`b", "../x", "UPPER", "with-dash"} {
		if err := ValidateIdent(bad); err == nil {
			t.Errorf("ValidateIdent(%q) should fail", bad)
		}
	}
	// 65 chars too long
	long := ""
	for i := 0; i < 65; i++ {
		long += "a"
	}
	if err := ValidateIdent(long); err == nil {
		t.Error("65-char ident should fail")
	}
}

func TestEscapeStringLit(t *testing.T) {
	if got := escapeStringLit(`a'b\c`); got != `a\'b\\c` {
		t.Fatalf("escapeStringLit=%q", got)
	}
}

func TestQuoteIdent(t *testing.T) {
	if got := quoteIdent("db_1"); got != "`db_1`" {
		t.Fatalf("quoteIdent=%q", got)
	}
}

// TestCreateRefusesExistingUser: an account that already exists on the node
// belongs to some server — Create must refuse it, never adopt it (sec-02).
// Before the fix CREATE USER IF NOT EXISTS kept the owner's account silently
// and the GRANT then pointed it at a second database, so a caller holding a
// colliding identifier ended up recorded against someone else's user.
func TestCreateRefusesExistingUser(t *testing.T) {
	f := newFakeMariaDB()
	f.dbs["s_taken"] = true
	f.users["s_taken"] = "owner-pw"
	f.grants[grantKey("s_taken", "s_taken")] = true

	err := f.provisioner().Create(context.Background(), "s_fresh", "s_taken", "caller-pw")
	if !errors.Is(err, ErrExists) {
		t.Fatalf("Create with a taken user: err = %v, want ErrExists", err)
	}
	if got := f.users["s_taken"]; got != "owner-pw" {
		t.Errorf("existing user's password = %q, want it untouched (%q)", got, "owner-pw")
	}
	if f.grants[grantKey("s_taken", "s_fresh")] {
		t.Error("the existing user was granted the new database — Create adopted an account it did not make")
	}
	if f.dbs["s_fresh"] {
		t.Error("the database Create made before refusing was left behind — a refused Create must leave nothing of its own")
	}
	if !f.dbs["s_taken"] || !f.grants[grantKey("s_taken", "s_taken")] {
		t.Error("the refusal's cleanup touched the existing owner's database or grant")
	}
}

// TestCreateRefusesExistingDatabase: same rule for the database name. The
// cleanup after a refusal must not drop a database Create did not create.
func TestCreateRefusesExistingDatabase(t *testing.T) {
	f := newFakeMariaDB()
	f.dbs["s_taken"] = true // e.g. a database whose user was removed by hand

	err := f.provisioner().Create(context.Background(), "s_taken", "s_fresh", "caller-pw")
	if !errors.Is(err, ErrExists) {
		t.Fatalf("Create with a taken database: err = %v, want ErrExists", err)
	}
	if !f.dbs["s_taken"] {
		t.Error("the existing database was dropped — Create may only undo what it created itself")
	}
	if _, ok := f.users["s_fresh"]; ok {
		t.Error("a user was created for a database Create refused")
	}
	if f.hasUserGrants("s_fresh") {
		t.Error("a grant was issued on a database Create refused")
	}
}

// TestCreateUndoesWhatItMadeWhenGrantFails: a Create that fails part-way
// leaves nothing behind — the caller records no row for it, so a leftover
// database or user would be an orphan nobody can reach.
func TestCreateUndoesWhatItMadeWhenGrantFails(t *testing.T) {
	f := newFakeMariaDB()
	f.failOn = "GRANT"

	err := f.provisioner().Create(context.Background(), "s_fresh", "s_fresh", "pw")
	if err == nil {
		t.Fatal("Create reported success although GRANT failed")
	}
	if errors.Is(err, ErrExists) {
		t.Errorf("a failed GRANT was reported as a taken name: %v", err)
	}
	if f.dbs["s_fresh"] {
		t.Error("database left behind after a failed Create")
	}
	if _, ok := f.users["s_fresh"]; ok {
		t.Error("user left behind after a failed Create")
	}
}

// TestCreateProvisionsScopedDatabaseAndUser pins the success path the
// refusal work must not break: database, user with the given password, and a
// grant on that one database only.
func TestCreateProvisionsScopedDatabaseAndUser(t *testing.T) {
	f := newFakeMariaDB()
	if err := f.provisioner().Create(context.Background(), "s_fresh", "s_fresh", "pw"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !f.dbs["s_fresh"] || f.users["s_fresh"] != "pw" || !f.grants[grantKey("s_fresh", "s_fresh")] {
		t.Fatalf("after Create: dbs=%v users=%v grants=%v, want database, user and its grant", f.dbs, f.users, f.grants)
	}
	for _, s := range f.stmts {
		if strings.Contains(s, "IF NOT EXISTS") {
			t.Errorf("creation path ran %q — IF NOT EXISTS adopts a taken name instead of refusing it", s)
		}
	}
}

// TestProvisionerRefusesTakenNamesIntegration replays the refusal scenarios
// against a real MariaDB: the server's own error numbers for a taken
// database/user must surface as ErrExists, the owner's password must keep
// working, and a refused Create must leave nothing of its own behind.
func TestProvisionerRefusesTakenNamesIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_MARIADB_DSN") // e.g. root:root@tcp(127.0.0.1:3306)/
	if dsn == "" {
		t.Log("set TEST_MARIADB_DSN to run; skipping integration")
		return
	}
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	ctx := context.Background()
	p := New(admin)
	const owner, fresh = "s_itaken", "s_ifresh"
	for _, n := range []string{owner, fresh} {
		_ = p.Drop(ctx, n, n) // clean slate from an earlier interrupted run
		defer p.Drop(ctx, n, n)
	}
	if err := p.Create(ctx, owner, owner, "pw_Owner1"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	count := func(q, arg string) int {
		t.Helper()
		var n int
		if err := admin.QueryRowContext(ctx, q, arg).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	const schemaQ = "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?"
	const userQ = "SELECT COUNT(*) FROM mysql.user WHERE User = ?"

	// Taken user.
	if err := p.Create(ctx, fresh, owner, "pw_Caller1"); !errors.Is(err, ErrExists) {
		t.Fatalf("Create with a taken user: err = %v, want ErrExists", err)
	}
	if n := count(schemaQ, fresh); n != 0 {
		t.Errorf("refused Create left its database %s behind", fresh)
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Passwd, cfg.DBName = owner, "pw_Owner1", owner
	oconn, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer oconn.Close()
	if err := oconn.PingContext(ctx); err != nil {
		t.Fatalf("owner can no longer log in after a refused Create: %v", err)
	}

	// Taken database.
	if err := p.Create(ctx, owner, fresh, "pw_Caller1"); !errors.Is(err, ErrExists) {
		t.Fatalf("Create with a taken database: err = %v, want ErrExists", err)
	}
	if n := count(userQ, fresh); n != 0 {
		t.Errorf("refused Create left its user %s behind", fresh)
	}
	if n := count(schemaQ, owner); n != 1 {
		t.Errorf("refused Create dropped the owner's database %s", owner)
	}
}

func TestProvisionerIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_MARIADB_DSN") // e.g. root:root@tcp(127.0.0.1:3306)/
	if dsn == "" {
		t.Log("set TEST_MARIADB_DSN to run; skipping integration")
		return
	}
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	p := New(admin)
	db, user, pw := "s_itest", "s_itest", "pw_Abc123!"
	defer p.Drop(context.Background(), db, user)
	if err := p.Create(context.Background(), db, user, pw); err != nil {
		t.Fatal(err)
	}
	// scoped user connects and sees ONLY its own db.
	// Derive the address from the admin DSN (don't hardcode the port).
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Passwd, cfg.DBName = user, pw, db
	udsn := cfg.FormatDSN()
	uconn, err := sql.Open("mysql", udsn)
	if err != nil {
		t.Fatal(err)
	}
	defer uconn.Close()
	if err := uconn.Ping(); err != nil {
		t.Fatalf("scoped user cannot connect: %v", err)
	}
	// must NOT be able to create another database (no global priv)
	if _, err := uconn.ExecContext(context.Background(), "CREATE DATABASE s_evil"); err == nil {
		admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS s_evil")
		t.Fatal("scoped user could create a database — GRANT too broad")
	}
	// rotate invalidates the old password
	if err := p.RotatePassword(context.Background(), user, "pw_New456!"); err != nil {
		t.Fatal(err)
	}
	old, _ := sql.Open("mysql", udsn)
	if err := old.Ping(); err == nil {
		t.Fatal("old password still works after rotate")
	}
	old.Close()
}
