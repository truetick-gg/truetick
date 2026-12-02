package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

func TestSetWakeOnJoinToggles(t *testing.T) {
	svc, _ := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	// Wire the audit store only after CreateServer so its own server.create
	// entry doesn't dilute the toggle-specific assertions below.
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)
	got, err := svc.SetWakeOnJoin(ctx, &pb.SetWakeOnJoinRequest{Id: "s1", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if got.WakeOnJoin {
		t.Fatal("response must carry wake_on_join=false")
	}
	on, _ := svc.SetWakeOnJoin(ctx, &pb.SetWakeOnJoinRequest{Id: "s1", Enabled: true})
	if !on.WakeOnJoin {
		t.Fatal("toggle back on must persist")
	}
	// Genuinely assert the audit trail this test's name promises: both
	// toggles (off then on) must each record a settings.wake_on_join entry.
	if len(as.inserted) != 2 {
		t.Fatalf("want 2 audit entries (off, on), got %d: %+v", len(as.inserted), as.inserted)
	}
	if as.inserted[0].Action != "settings.wake_on_join" || as.inserted[0].Detail != "disabled" {
		t.Errorf("first audit entry = %+v, want action=settings.wake_on_join detail=disabled", as.inserted[0])
	}
	if as.inserted[1].Action != "settings.wake_on_join" || as.inserted[1].Detail != "enabled" {
		t.Errorf("second audit entry = %+v, want action=settings.wake_on_join detail=enabled", as.inserted[1])
	}
}

func TestSetWakeOnJoinRejectsForeignServer(t *testing.T) {
	svc, _ := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetWakeOnJoin(ownerCtx("b"), &pb.SetWakeOnJoinRequest{Id: "s1", Enabled: false}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign account must get NotFound, got %v", err)
	}
}
