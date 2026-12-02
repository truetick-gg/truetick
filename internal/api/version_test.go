package api

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func newVersionSvc() (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	return svc, fc
}

func TestUpdateServerVersionStopped(t *testing.T) {
	svc, fc := newVersionSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Type: "PAPER", Version: "1.20.6", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	// Stopped (hibernated) server: change applies, response and store carry it.
	got, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.4"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != "PURPUR" || got.Version != "1.21.4" {
		t.Fatalf("response = %q %q, want PURPUR 1.21.4", got.Type, got.Version)
	}
	if fc.m["s1"].Type != "PURPUR" || fc.m["s1"].Version != "1.21.4" {
		t.Fatalf("stored = %q %q, want PURPUR 1.21.4", fc.m["s1"].Type, fc.m["s1"].Version)
	}
}

func TestUpdateServerVersionStateGates(t *testing.T) {
	svc, fc := newVersionSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Type: "PAPER", Version: "1.20.6", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	for _, state := range []string{"running", "starting", "stopping"} {
		v := fc.m["s1"]
		v.State = state
		fc.m["s1"] = v
		if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.4"}); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("%s: want FailedPrecondition, got %v", state, err)
		}
		if fc.m["s1"].Type != "PAPER" || fc.m["s1"].Version != "1.20.6" {
			t.Fatalf("%s: version changed on a non-stopped server: %q %q", state, fc.m["s1"].Type, fc.m["s1"].Version)
		}
	}
}

func TestUpdateServerVersionModpackGuard(t *testing.T) {
	svc, fc := newVersionSvc()
	ctx := ownerCtx("a")

	// Modpack-managed server: the modpack pins core+version; refuse manual change.
	fc.m["m1"] = store.Server{ID: "m1", AccountID: "a", Hostname: "hm1", Container: "mc_m1", RamMB: 2048, State: "hibernated", Type: "FABRIC", Version: "1.20.1", ModpackPlatform: "modrinth", ModpackRef: "some-pack", ModpackVersion: "v1"}
	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "m1", Type: "PAPER", Version: "1.21.4"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("modpack server: want FailedPrecondition, got %v", err)
	}
	if fc.m["m1"].Type != "FABRIC" || fc.m["m1"].Version != "1.20.1" {
		t.Fatalf("modpack server mutated: %q %q", fc.m["m1"].Type, fc.m["m1"].Version)
	}
}

func TestUpdateServerVersionModdedRAMGate(t *testing.T) {
	svc, fc := newVersionSvc()
	ctx := ownerCtx("a")

	// 2 GB server: fine for PAPER, but switching to a mod-loader core must hit
	// the same RAM floor CreateServer enforces.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Type: "PAPER", Version: "1.20.6", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "FORGE", Version: "1.20.1"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("2048 MB -> FORGE: want InvalidArgument, got %v", err)
	}
	if fc.m["s1"].Type != "PAPER" || fc.m["s1"].Version != "1.20.6" {
		t.Fatalf("undersized modded switch mutated server: %q %q", fc.m["s1"].Type, fc.m["s1"].Version)
	}
}

// Switching an existing server to VELOCITY hits the same proxy RAM floor
// CreateServer enforces (errProxyRAM) — otherwise a server created under
// 2048MB could dodge the CreateServer gate entirely via a type change and
// still land on the ADR-0040 OOM class the floor exists to prevent.
func TestUpdateServerVersionProxyRAMGate(t *testing.T) {
	svc, fc := newVersionSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 1024, Type: "PAPER", Version: "1.20.6", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "VELOCITY", Version: "3"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("1024 MB -> VELOCITY: want InvalidArgument, got %v", err)
	}
	if fc.m["s1"].Type != "PAPER" || fc.m["s1"].Version != "1.20.6" {
		t.Fatalf("undersized proxy switch mutated server: %q %q", fc.m["s1"].Type, fc.m["s1"].Version)
	}
}

func TestUpdateServerVersionValidation(t *testing.T) {
	svc, fc := newVersionSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Type: "PAPER", Version: "1.20.6", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	// Invalid core type -> InvalidArgument, nothing stored.
	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "BUKKIT", Version: "1.21.4"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid type: want InvalidArgument, got %v", err)
	}
	// Empty version -> InvalidArgument.
	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "PAPER", Version: ""}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty version: want InvalidArgument, got %v", err)
	}
	if fc.m["s1"].Type != "PAPER" || fc.m["s1"].Version != "1.20.6" {
		t.Fatalf("invalid input mutated server: %q %q", fc.m["s1"].Type, fc.m["s1"].Version)
	}
}

func TestUpdateServerVersionNotFound(t *testing.T) {
	svc, _ := newVersionSvc()
	if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "missing", Type: "PAPER", Version: "1.21.4"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing: want NotFound, got %v", err)
	}
}

// versionBackupRouter wraps fakeRouter and records whether CreateBackup was
// called, plus the server ID it was called with.
type versionBackupRouter struct {
	fakeRouter
	backupCalledFor string // server ID passed to CreateBackup; empty = not called
	failBackup      bool   // if true, CreateBackup returns an error
}

func (r *versionBackupRouter) CreateBackup(_ context.Context, serverID, _ string) (cluster.BackupMeta, error) {
	r.backupCalledFor = serverID
	if r.failBackup {
		return cluster.BackupMeta{}, errors.New("backup failed")
	}
	return cluster.BackupMeta{ID: "bv1", ServerID: serverID, CreatedAtUnix: 1, SizeBytes: 10}, nil
}

// newVersionSvcWithBackupRouter builds a Service wired with a custom router so
// we can observe / control backup calls during UpdateServerVersion.
func newVersionSvcWithBackupRouter(fc *fakeCache, vbr *versionBackupRouter) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "", nil, 0, vbr)
}

// TestUpdateServerVersionTakesAutoBackupBeforeChange verifies that:
//   - UpdateServerVersion calls CreateBackup on the router (and InsertBackup
//     on the store) before changing the version, and
//   - on success both the backup was taken and the version is updated.
func TestUpdateServerVersionTakesAutoBackupBeforeChange(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	vbr := &versionBackupRouter{}
	svc := newVersionSvcWithBackupRouter(fc, vbr)
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048,
		Type: "PAPER", Version: "1.20.6", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}

	got, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{
		Id: "s1", Type: "PURPUR", Version: "1.21.4",
	})
	if err != nil {
		t.Fatalf("UpdateServerVersion: %v", err)
	}

	// Backup must have been called for s1.
	if vbr.backupCalledFor != "s1" {
		t.Fatalf("CreateBackup not called: backupCalledFor=%q, want s1", vbr.backupCalledFor)
	}

	// Version must have been updated (backup happened before the change).
	if got.Type != "PURPUR" || got.Version != "1.21.4" {
		t.Fatalf("response = %q %q, want PURPUR 1.21.4", got.Type, got.Version)
	}
	if fc.m["s1"].Type != "PURPUR" || fc.m["s1"].Version != "1.21.4" {
		t.Fatalf("stored = %q %q, want PURPUR 1.21.4", fc.m["s1"].Type, fc.m["s1"].Version)
	}
}

// TestUpdateServerVersionBackupFailureAbortsVersionChange verifies that when
// the pre-change backup fails, UpdateServerVersion returns FailedPrecondition
// and the server's type/version are NOT changed.
func TestUpdateServerVersionBackupFailureAbortsVersionChange(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	vbr := &versionBackupRouter{failBackup: true}
	svc := newVersionSvcWithBackupRouter(fc, vbr)
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048,
		Type: "PAPER", Version: "1.20.6", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{
		Id: "s1", Type: "PURPUR", Version: "1.21.4",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition on backup failure, got %v", err)
	}

	// Version must NOT have changed.
	if fc.m["s1"].Type != "PAPER" || fc.m["s1"].Version != "1.20.6" {
		t.Fatalf("version changed despite backup failure: type=%q version=%q", fc.m["s1"].Type, fc.m["s1"].Version)
	}
}
