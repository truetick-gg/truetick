package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/sftp"
	"mchost/internal/store"
)

// newSftpTestService builds a minimal Service with a single server "s1" owned
// by "acct-1" with hostname "s1.na.example", ready for SFTP handler tests.
func newSftpTestService(t *testing.T) (*Service, *fakeCache) {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct-1", Hostname: "s1.na.example", State: "hibernated"}
	return svc, fc
}

func TestEnableSftpMintsAndPersists(t *testing.T) {
	svc, fc := newSftpTestService(t)
	svc.SetSftpConfig(2222)
	ctx := ownerCtx("acct-1")

	cred, err := svc.EnableSftp(ctx, &pb.SftpRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if cred.Password == "" || cred.Username != "s1" || cred.Port != 2222 || cred.Host == "" {
		t.Fatalf("bad cred: %+v", cred)
	}
	// Persisted: enabled true + a non-empty hash that is NOT the plaintext.
	if !fc.lastSftpEnabled || fc.lastSftpHash == "" || fc.lastSftpHash == cred.Password {
		t.Fatalf("persist: enabled=%v hash=%q pw=%q", fc.lastSftpEnabled, fc.lastSftpHash, cred.Password)
	}
	// The stored hash verifies the returned plaintext.
	if !sftp.VerifyPassword(fc.lastSftpHash, cred.Password) {
		t.Fatal("stored hash must verify the returned password")
	}

	// Disable clears.
	if _, err := svc.DisableSftp(ctx, &pb.SftpRequest{Id: "s1"}); err != nil {
		t.Fatal(err)
	}
	if fc.lastSftpEnabled || fc.lastSftpHash != "" {
		t.Fatalf("disable: enabled=%v hash=%q", fc.lastSftpEnabled, fc.lastSftpHash)
	}

	// Non-owner rejected.
	if _, err := svc.EnableSftp(ownerCtx("other"), &pb.SftpRequest{Id: "s1"}); status.Code(err) != codes.NotFound && status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ownership: got %v", err)
	}
}

func TestRotateSftpPasswordMintsNew(t *testing.T) {
	svc, fc := newSftpTestService(t)
	svc.SetSftpConfig(2222)
	ctx := ownerCtx("acct-1")

	cred1, err := svc.EnableSftp(ctx, &pb.SftpRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	hash1 := fc.lastSftpHash

	cred2, err := svc.RotateSftpPassword(ctx, &pb.SftpRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	// Passwords should differ (with overwhelming probability).
	if cred1.Password == cred2.Password {
		t.Fatal("rotate must mint a fresh password")
	}
	// New hash verifies new password.
	if !sftp.VerifyPassword(fc.lastSftpHash, cred2.Password) {
		t.Fatal("rotated hash must verify new password")
	}
	// Old hash should no longer verify new password.
	if sftp.VerifyPassword(hash1, cred2.Password) {
		t.Fatal("old hash must not verify new password")
	}
}

func TestDisableSftpReturnsToPB(t *testing.T) {
	svc, _ := newSftpTestService(t)
	ctx := ownerCtx("acct-1")

	// Enable first.
	if _, err := svc.EnableSftp(ctx, &pb.SftpRequest{Id: "s1"}); err != nil {
		t.Fatal(err)
	}
	// Disable returns a pb.Server with SftpEnabled == false.
	srv, err := svc.DisableSftp(ctx, &pb.SftpRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.SftpEnabled {
		t.Fatal("disabled server should have SftpEnabled=false in toPB")
	}
}
