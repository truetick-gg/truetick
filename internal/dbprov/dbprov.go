// Package dbprov provisions per-server MariaDB databases and users.
//
// Security invariants:
//   - Every database/user identifier is validated by ValidateIdent before use and
//     backtick-quoted in DDL via quoteIdent.
//   - Passwords are never logged; they are embedded as escaped string literals via
//     escapeStringLit (backslash-first, then single-quote).
//   - GRANT scope is always restricted to a single database (db.*), never global (*.*)
//     and never WITH GRANT OPTION, so a provisioned user cannot affect other databases.
//   - Create never adopts an existing database or user (no IF NOT EXISTS on the
//     creation path): a taken name is refused with ErrExists.
package dbprov

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql" // also registers the "mysql" driver
)

// ErrInvalidIdent is returned when a db/user identifier fails validation.
var ErrInvalidIdent = errors.New("dbprov: invalid identifier")

// ErrExists is returned by Create when the database or the user already exists.
var ErrExists = errors.New("dbprov: database or user already exists")

var identRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// ValidateIdent returns ErrInvalidIdent unless s matches ^[a-z0-9_]{1,64}$.
func ValidateIdent(s string) error {
	if !identRe.MatchString(s) {
		return fmt.Errorf("%w: %q", ErrInvalidIdent, s)
	}
	return nil
}

// quoteIdent wraps s in backticks. The caller must have already validated s.
func quoteIdent(s string) string {
	return "`" + s + "`"
}

// escapeStringLit escapes s for embedding in a single-quoted SQL string literal.
// Backslashes are escaped first, then single quotes.
func escapeStringLit(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return s
}

// Provisioner manages MariaDB databases and users via an admin connection.
type Provisioner struct {
	db *sql.DB
}

// New creates a Provisioner using the given admin database connection.
func New(db *sql.DB) *Provisioner {
	return &Provisioner{db: db}
}

// Server error numbers that mean "this name is taken" for the two CREATE
// statements (MariaDB and MySQL share them).
const (
	erDBCreateExists = 1007 // ER_DB_CREATE_EXISTS: CREATE DATABASE on an existing schema
	erCannotUser     = 1396 // ER_CANNOT_USER: CREATE USER on an existing account
)

// undoTimeout bounds the cleanup a failed Create runs on its own context.
const undoTimeout = 10 * time.Second

// Create makes dbName, the user dbUser@'%' with the given password, and grants
// ALL PRIVILEGES on dbName.* only (scoped — no global privs).
//
// Create never adopts: there is no IF NOT EXISTS on this path, so MariaDB
// refuses a database or user that already exists — atomically — and Create
// returns ErrExists. A taken name belongs to some server; adopting it recorded
// the caller against that server's data (sec-02). On any failure Create drops
// what it created itself, and only that, so a failed call leaves nothing
// behind for a caller that records no row for it.
//
// Identifiers are validated before use; the password is never logged.
func (p *Provisioner) Create(ctx context.Context, dbName, dbUser, password string) error {
	if err := ValidateIdent(dbName); err != nil {
		return err
	}
	if err := ValidateIdent(dbUser); err != nil {
		return err
	}

	qDB := quoteIdent(dbName)
	escapedPw := escapeStringLit(password)

	if _, err := p.db.ExecContext(ctx, "CREATE DATABASE "+qDB); err != nil {
		return createErr(dbName, err, erDBCreateExists)
	}
	createUser := fmt.Sprintf("CREATE USER '%s'@'%%' IDENTIFIED BY '%s'", dbUser, escapedPw)
	if _, err := p.db.ExecContext(ctx, createUser); err != nil {
		// The user may be someone else's account: drop only our database.
		return errors.Join(createErr(dbName, err, erCannotUser), p.undo(ctx, qDB, ""))
	}
	for _, stmt := range []string{
		fmt.Sprintf("GRANT ALL PRIVILEGES ON %s.* TO '%s'@'%%'", qDB, dbUser),
		"FLUSH PRIVILEGES",
	} {
		if _, err := p.db.ExecContext(ctx, stmt); err != nil {
			return errors.Join(fmt.Errorf("dbprov Create %q: %w", dbName, err), p.undo(ctx, qDB, dbUser))
		}
	}
	return nil
}

// createErr wraps a failed CREATE, adding ErrExists when the server's error
// number (takenNum) says the name is taken.
func createErr(dbName string, err error, takenNum uint16) error {
	var me *mysql.MySQLError
	if errors.As(err, &me) && me.Number == takenNum {
		return fmt.Errorf("dbprov Create %q: %w: %w", dbName, ErrExists, err)
	}
	return fmt.Errorf("dbprov Create %q: %w", dbName, err)
}

// undo drops what a failing Create made itself: the database qDB, and the
// user dbUser once its CREATE USER succeeded ("" before that). It runs on a
// context detached from the caller's cancellation, which is one of the ways
// Create fails. A leftover it could not drop is an orphan no row points at.
func (p *Provisioner) undo(ctx context.Context, qDB, dbUser string) error {
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
	defer cancel()
	var errs []error
	if dbUser != "" {
		if _, err := p.db.ExecContext(uctx, fmt.Sprintf("DROP USER IF EXISTS '%s'@'%%'", dbUser)); err != nil {
			errs = append(errs, fmt.Errorf("dbprov undo user %q: %w", dbUser, err))
		}
	}
	if _, err := p.db.ExecContext(uctx, "DROP DATABASE IF EXISTS "+qDB); err != nil {
		errs = append(errs, fmt.Errorf("dbprov undo database %s: %w", qDB, err))
	}
	return errors.Join(errs...)
}

// Drop idempotently removes dbName and dbUser@'%'.
// Identifiers are validated before use.
func (p *Provisioner) Drop(ctx context.Context, dbName, dbUser string) error {
	if err := ValidateIdent(dbName); err != nil {
		return err
	}
	if err := ValidateIdent(dbUser); err != nil {
		return err
	}

	qDB := quoteIdent(dbName)

	stmts := []string{
		fmt.Sprintf("DROP DATABASE IF EXISTS %s", qDB),
		fmt.Sprintf("DROP USER IF EXISTS '%s'@'%%'", dbUser),
	}
	for _, stmt := range stmts {
		if _, err := p.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("dbprov Drop %q: %w", dbName, err)
		}
	}
	return nil
}

// RotatePassword changes the password for dbUser@'%'.
// The new password is never logged.
func (p *Provisioner) RotatePassword(ctx context.Context, dbUser, password string) error {
	if err := ValidateIdent(dbUser); err != nil {
		return err
	}

	escapedPw := escapeStringLit(password)
	stmt := fmt.Sprintf("ALTER USER '%s'@'%%' IDENTIFIED BY '%s'", dbUser, escapedPw)

	if _, err := p.db.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("dbprov RotatePassword %q: %w", dbUser, err)
	}
	return nil
}
