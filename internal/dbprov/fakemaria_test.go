package dbprov

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	mysql "github.com/go-sql-driver/mysql"
)

// fakeMariaDB is an in-memory model of the few MariaDB semantics the
// Provisioner relies on, so the refusal/undo behaviour of Create is tested in
// every run, not only where TEST_MARIADB_DSN is set:
//
//   - CREATE DATABASE on a taken name fails with 1007, CREATE USER on a taken
//     account fails with 1396 — unless IF NOT EXISTS, which silently keeps
//     what is there (the existing user keeps its password);
//   - GRANT needs the user to exist (1133) but not the database;
//   - DROP ... IF EXISTS is idempotent, DROP USER also drops the user's grants;
//   - ALTER USER on a missing account fails with 1396.
//
// TestProvisionerRefusesTakenNamesIntegration replays the same scenarios
// against a real MariaDB, which is what keeps this model honest.
type fakeMariaDB struct {
	mu     sync.Mutex
	dbs    map[string]bool   // database name → exists
	users  map[string]string // user@'%' → password
	grants map[string]bool   // "user→db" → ALL PRIVILEGES granted
	stmts  []string          // every statement executed, in order
	// failOn makes the first statement starting with this prefix fail with a
	// plain (non-server) error, the shape of a dropped admin connection.
	failOn string
}

func newFakeMariaDB() *fakeMariaDB {
	return &fakeMariaDB{dbs: map[string]bool{}, users: map[string]string{}, grants: map[string]bool{}}
}

func grantKey(user, db string) string { return user + "→" + db }

// provisioner returns a Provisioner whose admin connection is this fake.
func (f *fakeMariaDB) provisioner() *Provisioner {
	return New(sql.OpenDB(fakeConnector{f}))
}

// hasUserGrants reports whether user holds a grant on any database.
func (f *fakeMariaDB) hasUserGrants(user string) bool {
	for k := range f.grants {
		if strings.HasPrefix(k, user+"→") {
			return true
		}
	}
	return false
}

var (
	fakeCreateDB   = regexp.MustCompile("^CREATE DATABASE (IF NOT EXISTS )?`([a-z0-9_]+)`$")
	fakeCreateUser = regexp.MustCompile(`^CREATE USER (IF NOT EXISTS )?'([a-z0-9_]+)'@'%' IDENTIFIED BY '((?:[^'\\]|\\.)*)'$`)
	fakeGrant      = regexp.MustCompile("^GRANT ALL PRIVILEGES ON `([a-z0-9_]+)`\\.\\* TO '([a-z0-9_]+)'@'%'$")
	fakeDropDB     = regexp.MustCompile("^DROP DATABASE (IF EXISTS )?`([a-z0-9_]+)`$")
	fakeDropUser   = regexp.MustCompile(`^DROP USER (IF EXISTS )?'([a-z0-9_]+)'@'%'$`)
	fakeAlterUser  = regexp.MustCompile(`^ALTER USER '([a-z0-9_]+)'@'%' IDENTIFIED BY '((?:[^'\\]|\\.)*)'$`)
)

func serverErr(num uint16, format string, a ...any) error {
	return &mysql.MySQLError{Number: num, Message: fmt.Sprintf(format, a...)}
}

func (f *fakeMariaDB) exec(q string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stmts = append(f.stmts, q)
	if f.failOn != "" && strings.HasPrefix(q, f.failOn) {
		f.failOn = ""
		return errors.New("fake: connection lost")
	}
	switch {
	case fakeCreateDB.MatchString(q):
		m := fakeCreateDB.FindStringSubmatch(q)
		ifNotExists, name := m[1] != "", m[2]
		if f.dbs[name] {
			if ifNotExists {
				return nil
			}
			return serverErr(1007, "Can't create database '%s'; database exists", name)
		}
		f.dbs[name] = true
	case fakeCreateUser.MatchString(q):
		m := fakeCreateUser.FindStringSubmatch(q)
		ifNotExists, user, pw := m[1] != "", m[2], m[3]
		if _, ok := f.users[user]; ok {
			if ifNotExists {
				return nil // the existing account keeps its password
			}
			return serverErr(1396, "Operation CREATE USER failed for '%s'@'%%'", user)
		}
		f.users[user] = pw
	case fakeGrant.MatchString(q):
		m := fakeGrant.FindStringSubmatch(q)
		db, user := m[1], m[2]
		if _, ok := f.users[user]; !ok {
			return serverErr(1133, "Can't find any matching row in the user table")
		}
		f.grants[grantKey(user, db)] = true
	case q == "FLUSH PRIVILEGES":
	case fakeDropDB.MatchString(q):
		m := fakeDropDB.FindStringSubmatch(q)
		ifExists, name := m[1] != "", m[2]
		if !f.dbs[name] && !ifExists {
			return serverErr(1008, "Can't drop database '%s'; database doesn't exist", name)
		}
		delete(f.dbs, name)
	case fakeDropUser.MatchString(q):
		m := fakeDropUser.FindStringSubmatch(q)
		ifExists, user := m[1] != "", m[2]
		if _, ok := f.users[user]; !ok && !ifExists {
			return serverErr(1396, "Operation DROP USER failed for '%s'@'%%'", user)
		}
		delete(f.users, user)
		for k := range f.grants {
			if strings.HasPrefix(k, user+"→") {
				delete(f.grants, k)
			}
		}
	case fakeAlterUser.MatchString(q):
		m := fakeAlterUser.FindStringSubmatch(q)
		user, pw := m[1], m[2]
		if _, ok := f.users[user]; !ok {
			return serverErr(1396, "Operation ALTER USER failed for '%s'@'%%'", user)
		}
		f.users[user] = pw
	default:
		return fmt.Errorf("fake: unsupported statement %q", q)
	}
	return nil
}

// database/sql plumbing: a connector whose connections execute against f.

type fakeConnector struct{ f *fakeMariaDB }

func (c fakeConnector) Connect(context.Context) (driver.Conn, error) { return fakeConn{c.f}, nil }
func (c fakeConnector) Driver() driver.Driver                        { return fakeDriver{c.f} }

type fakeDriver struct{ f *fakeMariaDB }

func (d fakeDriver) Open(string) (driver.Conn, error) { return fakeConn{d.f}, nil }

type fakeConn struct{ f *fakeMariaDB }

func (c fakeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("fake: prepared statements are not modelled")
}
func (c fakeConn) Close() error { return nil }
func (c fakeConn) Begin() (driver.Tx, error) {
	return nil, errors.New("fake: transactions are not modelled")
}

func (c fakeConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if len(args) > 0 {
		return nil, errors.New("fake: bound arguments are not modelled")
	}
	if err := c.f.exec(q); err != nil {
		return nil, err
	}
	return driver.RowsAffected(0), nil
}
