package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// bak-01 (best-hosting review, 2026-09-22): an agent node now refuses to
// restore a backup onto — or reset the world of — a server whose container
// runs, answering FailedPrecondition. The control plane's own state check
// passes whenever the node woke the server (a player's join) before the
// control plane heard of it, so the node's refusal is what the owner gets —
// and it must reach them as the same words the control plane's own check
// uses for the same fact, not as "internal error".

// agentNodeRefusal is what clustersvc.NodeServer answers for a running
// container, as it arrives through the gRPC client.
var agentNodeRefusal = status.Error(codes.FailedPrecondition, "restore backup s1: container mc_s1 is running — stop the server first")

type restoreRefusingRouter struct {
	backupRouter
	err error
}

func (r *restoreRefusingRouter) RestoreBackup(context.Context, string, string) error { return r.err }

func TestRestoreBackupNodeRefusalForARunningContainerSaysStopFirst(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", State: "hibernated", AccountID: "a"}, // the control plane has not heard of the wake
	}}
	r := &restoreRefusingRouter{err: agentNodeRefusal}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, storeWithRestorable("s1"), nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, r)

	_, err := svc.RestoreBackup(ownerCtx("a"), &pb.RestoreBackupRequest{Id: "s1", BackupId: "b1"})
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition || st.Message() != restoreStoppedFirstText {
		t.Fatalf("restore refused by the node: got %v %q, want FailedPrecondition %q", st.Code(), st.Message(), restoreStoppedFirstText)
	}
}

type resetRefusingRouter struct {
	fakeRouter
	err error
}

func (r *resetRefusingRouter) ResetWorld(context.Context, string) error { return r.err }

func TestResetServerWorldNodeRefusalForARunningContainerSaysStopFirst(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "hibernated"},
	}}
	r := &resetRefusingRouter{err: agentNodeRefusal}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, r)

	_, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition || st.Message() != resetStoppedFirstText {
		t.Fatalf("reset refused by the node: got %v %q, want FailedPrecondition %q", st.Code(), st.Message(), resetStoppedFirstText)
	}
}
