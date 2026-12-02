package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestServerDatabaseCRUD(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Create a server to own the database record.
	srv, err := s.CreateServer(ctx, Server{ID: "db-s1", Hostname: "db1.host", Container: "mc_db_s1", Addr: "127.0.0.1:25800"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	db := ServerDatabase{
		ServerID:   srv.ID,
		DBName:     "mc_db",
		DBUser:     "mc_user",
		DBPassword: "s3cr3t",
		Host:       "db.internal",
		Port:       3306,
	}

	// CreateServerDatabase + GetServerDatabase round-trip.
	created, err := s.CreateServerDatabase(ctx, db)
	if err != nil {
		t.Fatalf("CreateServerDatabase: %v", err)
	}
	if created.ServerID != db.ServerID {
		t.Errorf("ServerID: got %q, want %q", created.ServerID, db.ServerID)
	}
	if created.DBName != db.DBName {
		t.Errorf("DBName: got %q, want %q", created.DBName, db.DBName)
	}
	if created.DBUser != db.DBUser {
		t.Errorf("DBUser: got %q, want %q", created.DBUser, db.DBUser)
	}
	if created.DBPassword != db.DBPassword {
		t.Errorf("DBPassword: got %q, want %q", created.DBPassword, db.DBPassword)
	}
	if created.Host != db.Host {
		t.Errorf("Host: got %q, want %q", created.Host, db.Host)
	}
	if created.Port != db.Port {
		t.Errorf("Port: got %d, want %d", created.Port, db.Port)
	}
	if created.CreatedAt.IsZero() {
		t.Error("CreatedAt: want non-zero")
	}

	got, err := s.GetServerDatabase(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServerDatabase: %v", err)
	}
	if got.ServerID != db.ServerID || got.DBName != db.DBName || got.DBPassword != db.DBPassword {
		t.Errorf("GetServerDatabase round-trip: %+v", got)
	}
}

func TestSetServerDatabasePassword(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "db-s2", Hostname: "db2.host", Container: "mc_db_s2", Addr: "127.0.0.1:25801"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	if _, err := s.CreateServerDatabase(ctx, ServerDatabase{
		ServerID: srv.ID, DBName: "mc_db", DBUser: "mc_user",
		DBPassword: "old_pass", Host: "db.internal", Port: 3306,
	}); err != nil {
		t.Fatalf("CreateServerDatabase: %v", err)
	}

	updated, err := s.SetServerDatabasePassword(ctx, srv.ID, "new_pass")
	if err != nil {
		t.Fatalf("SetServerDatabasePassword: %v", err)
	}
	if updated.DBPassword != "new_pass" {
		t.Errorf("DBPassword after update: got %q, want new_pass", updated.DBPassword)
	}

	got, err := s.GetServerDatabase(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServerDatabase after password update: %v", err)
	}
	if got.DBPassword != "new_pass" {
		t.Errorf("GetServerDatabase after update: DBPassword=%q, want new_pass", got.DBPassword)
	}
}

func TestGetServerDatabaseNotFound(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "db-s3", Hostname: "db3.host", Container: "mc_db_s3", Addr: "127.0.0.1:25802"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	// No database attached — expect not-found error.
	_, err = s.GetServerDatabase(ctx, srv.ID)
	if err == nil {
		t.Fatal("GetServerDatabase on server with no DB: expected error, got nil")
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("GetServerDatabase not-found: got %v, want pgx.ErrNoRows", err)
	}
}

func TestServerDatabaseCascadeDeleteOnServer(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "db-s4", Hostname: "db4.host", Container: "mc_db_s4", Addr: "127.0.0.1:25803"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	if _, err := s.CreateServerDatabase(ctx, ServerDatabase{
		ServerID: srv.ID, DBName: "mc_db", DBUser: "mc_user",
		DBPassword: "pass", Host: "db.internal", Port: 3306,
	}); err != nil {
		t.Fatalf("CreateServerDatabase: %v", err)
	}

	// Confirm it exists.
	if _, err := s.GetServerDatabase(ctx, srv.ID); err != nil {
		t.Fatalf("GetServerDatabase before delete: %v", err)
	}

	// Delete the server — database record should CASCADE away.
	if _, err := s.DeleteServer(ctx, srv.ID); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}

	// GetServerDatabase must now return no-rows error.
	_, err = s.GetServerDatabase(ctx, srv.ID)
	if err == nil {
		t.Fatal("GetServerDatabase after server delete: expected error (no rows), got nil")
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("GetServerDatabase after CASCADE: got %v, want pgx.ErrNoRows", err)
	}
}
