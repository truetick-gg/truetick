package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// SetDatabaseStore wires the managed-database data store (called from main.go after
// construction, mirroring SetScheduleStore / SetStartupCache).
func (s *Service) SetDatabaseStore(ds DatabaseStore) { s.databaseStore = ds }

// newDBIdent returns a fresh name for a managed database and its user:
// "s_" + 12 hex digits (48 bits) from crypto/rand, which satisfies the node's
// ^[a-z0-9_]{1,64}$. It is never derived from the server id: the old
// derivation stripped every character a MySQL identifier cannot hold, so "a-b"
// and "ab" — valid ids of different accounts — shared one database, and a
// renamed server kept its old ident for a newcomer under the old name to
// inherit (sec-02). The ident is stored in server_databases once and every
// later operation (rotate, drop, server delete) uses the stored value. A name
// already taken on the node is refused there (dbprov.ErrExists), never adopted.
func newDBIdent() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "s_" + hex.EncodeToString(b[:]), nil
}

// dbSettleTimeout bounds the cleanup of a database the node made but no row
// records; it runs detached from the request, whose cancellation is one of the
// ways the insert fails.
const dbSettleTimeout = 30 * time.Second

// randomDBPassword generates a crypto-random alphanumeric password (~24 chars).
// It uses only [0-9A-Za-z] so it is safe inside MySQL DSNs and plugin configs.
// The password is never logged.
func randomDBPassword() (string, error) {
	const (
		alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
		length   = 24
	)
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i, v := range b {
		b[i] = alphabet[int(v)%len(alphabet)]
	}
	return string(b), nil
}

// toPBDatabase converts a store.ServerDatabase to a pb.ServerDatabase.
func toPBDatabase(d store.ServerDatabase, present bool) *pb.ServerDatabase {
	if !present {
		return &pb.ServerDatabase{Present: false}
	}
	return &pb.ServerDatabase{
		ServerId:   d.ServerID,
		DbName:     d.DBName,
		DbUser:     d.DBUser,
		DbPassword: d.DBPassword,
		Host:       d.Host,
		Port:       int32(d.Port),
		Present:    true,
	}
}

// GetServerDatabase returns the managed database record for a server, or a
// ServerDatabase with Present=false if no database has been created yet.
func (s *Service) GetServerDatabase(ctx context.Context, r *pb.ServerDatabaseRequest) (*pb.ServerDatabase, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	rec, err := s.databaseStore.GetServerDatabase(ctx, r.Id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return &pb.ServerDatabase{Present: false}, nil
		}
		log.Printf("GetServerDatabase: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return toPBDatabase(rec, true), nil
}

// dbUnavailable reports whether a node-side provisioning error means the managed-
// database feature isn't configured on the owning node (no MariaDB) — as opposed to
// a genuine internal failure. The local node returns a plain "not configured" error;
// a remote agent returns codes.Unimplemented. Either way we surface an honest
// codes.Unavailable instead of a misleading generic "internal error".
func dbUnavailable(err error) bool {
	return status.Code(err) == codes.Unimplemented || strings.Contains(err.Error(), "not configured")
}

const dbUnavailableMsg = "databases are not available on this server's node yet"

// CreateServerDatabase provisions a new MySQL/MariaDB database for the server
// on its owning node, then persists the metadata. It never wakes the server.
// Returns FailedPrecondition if a database already exists for this server.
func (s *Service) CreateServerDatabase(ctx context.Context, r *pb.ServerDatabaseRequest) (*pb.ServerDatabase, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}

	// Idempotency check: fail fast if a database already exists.
	if _, err := s.databaseStore.GetServerDatabase(ctx, r.Id); err == nil {
		return nil, status.Error(codes.FailedPrecondition, "database already exists")
	} else if !errors.Is(err, pgx.ErrNoRows) {
		log.Printf("CreateServerDatabase: check existing %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	dbIdent, err := newDBIdent()
	if err != nil {
		log.Printf("CreateServerDatabase: newDBIdent: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	password, err := randomDBPassword()
	if err != nil {
		log.Printf("CreateServerDatabase: randomDBPassword: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	// Provision the database on the owning node. The router resolves the correct
	// node and the agent returns the gateway host + port the container should use.
	// IMPORTANT: we never call EnsureRunning/StartAsync here — the database can be
	// created regardless of the server's current lifecycle state.
	host, port, err := s.router.CreateDatabase(ctx, r.Id, dbIdent, dbIdent, password)
	if err != nil {
		if dbUnavailable(err) {
			return nil, status.Error(codes.Unavailable, dbUnavailableMsg)
		}
		log.Printf("CreateServerDatabase: CreateDatabase %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	rec, err := s.databaseStore.CreateServerDatabase(ctx, store.ServerDatabase{
		ServerID:   r.Id,
		DBName:     dbIdent,
		DBUser:     dbIdent,
		DBPassword: password,
		Host:       host,
		Port:       int(port),
	})
	if err != nil {
		if rec, err = s.settleUnrecordedDatabase(ctx, r.Id, dbIdent, err); err != nil {
			return nil, err
		}
	}

	s.recordAudit(ctx, r.Id, "database.create", "")
	return toPBDatabase(rec, true), nil
}

// settleUnrecordedDatabase decides the fate of database ident, which the node
// made for serverID but whose row insert reported insertErr. The
// server_databases row is the only record of which database is a server's, so
// the row decides:
//   - it names ident: the insert landed after all (ident is random and this
//     request's own) — the create succeeded, return the row;
//   - it names another ident: a concurrent create for this server won — drop
//     ours, answer "already exists" as the up-front check would have;
//   - there is none: nothing will ever reach ident — drop it, report the error.
//
// If the row cannot be read, ident is left on the node: an orphan no row points
// at is harmless, a drop on a guess is not.
func (s *Service) settleUnrecordedDatabase(ctx context.Context, serverID, ident string, insertErr error) (store.ServerDatabase, error) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbSettleTimeout)
	defer cancel()
	rec, err := s.databaseStore.GetServerDatabase(sctx, serverID)
	switch {
	case err == nil && rec.DBName == ident:
		log.Printf("CreateServerDatabase: persist %q reported %v, but the row landed", serverID, insertErr)
		return rec, nil
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		log.Printf("CreateServerDatabase: persist %q: %v; row unreadable (%v), %s left on the node", serverID, insertErr, err, ident)
		return store.ServerDatabase{}, status.Error(codes.Internal, "internal error")
	}
	if derr := s.router.DropDatabase(sctx, serverID, ident, ident); derr != nil {
		log.Printf("CreateServerDatabase: drop unrecorded %s for %q: %v", ident, serverID, derr)
	}
	if err == nil {
		return store.ServerDatabase{}, status.Error(codes.FailedPrecondition, "database already exists")
	}
	log.Printf("CreateServerDatabase: persist %q: %v", serverID, insertErr)
	return store.ServerDatabase{}, status.Error(codes.Internal, "internal error")
}

// RotateServerDatabasePassword generates a new password for the server's managed
// database, updates it on the owning node, and persists the new credential.
func (s *Service) RotateServerDatabasePassword(ctx context.Context, r *pb.ServerDatabaseRequest) (*pb.ServerDatabase, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}

	rec, err := s.databaseStore.GetServerDatabase(ctx, r.Id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "no database")
		}
		log.Printf("RotateServerDatabasePassword: get %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	password, err := randomDBPassword()
	if err != nil {
		log.Printf("RotateServerDatabasePassword: randomDBPassword: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	if err := s.router.RotateDatabasePassword(ctx, r.Id, rec.DBUser, password); err != nil {
		if dbUnavailable(err) {
			return nil, status.Error(codes.Unavailable, dbUnavailableMsg)
		}
		log.Printf("RotateServerDatabasePassword: rotate %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	rec2, err := s.databaseStore.SetServerDatabasePassword(ctx, r.Id, password)
	if err != nil {
		log.Printf("RotateServerDatabasePassword: persist %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	s.recordAudit(ctx, r.Id, "database.rotate", "")
	return toPBDatabase(rec2, true), nil
}

// DropServerDatabase removes the managed database for the server from the owning
// node and deletes the metadata record. It is idempotent: if no database exists,
// it returns Present=false without error.
func (s *Service) DropServerDatabase(ctx context.Context, r *pb.ServerDatabaseRequest) (*pb.ServerDatabase, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}

	rec, err := s.databaseStore.GetServerDatabase(ctx, r.Id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Already absent — idempotent.
			return &pb.ServerDatabase{Present: false}, nil
		}
		log.Printf("DropServerDatabase: get %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	if err := s.router.DropDatabase(ctx, r.Id, rec.DBName, rec.DBUser); err != nil {
		if dbUnavailable(err) {
			return nil, status.Error(codes.Unavailable, dbUnavailableMsg)
		}
		log.Printf("DropServerDatabase: DropDatabase %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	if err := s.databaseStore.DeleteServerDatabase(ctx, r.Id); err != nil {
		log.Printf("DropServerDatabase: delete %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	s.recordAudit(ctx, r.Id, "database.drop", "")
	return &pb.ServerDatabase{Present: false}, nil
}
