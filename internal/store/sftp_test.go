package store

import (
	"context"
	"testing"
)

func TestSetServerSftp(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "sftp1", Hostname: "sftp1.host", Container: "mc_sftp1", Addr: "127.0.0.1:25580"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.SftpEnabled || srv.SftpPasswordHash != "" {
		t.Fatalf("fresh server: sftp_enabled=%v hash=%q, want false/''", srv.SftpEnabled, srv.SftpPasswordHash)
	}

	got, err := s.SetServerSftp(ctx, "sftp1", true, "argon2-hash-x")
	if err != nil {
		t.Fatal(err)
	}
	if !got.SftpEnabled || got.SftpPasswordHash != "argon2-hash-x" {
		t.Fatalf("got enabled=%v hash=%q", got.SftpEnabled, got.SftpPasswordHash)
	}

	// Disable clears via the same call.
	got2, err := s.SetServerSftp(ctx, "sftp1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	if got2.SftpEnabled || got2.SftpPasswordHash != "" {
		t.Fatalf("disable: enabled=%v hash=%q", got2.SftpEnabled, got2.SftpPasswordHash)
	}
}
