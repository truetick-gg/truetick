package api

import (
	"strings"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// mapleServer mirrors the 2026-10-07 incident: a 16 GB flat server holding
// a 42 GB world, downsized to 8 GB whose tier cap is 25 GB.
func mapleServer(usageMB int64) store.Server {
	srv := baseResizeServer()
	srv.Plan = "flat"
	srv.RamMB = 16384
	srv.DiskUsageMB = &usageMB
	return srv
}

func diskResizeSvc(fc *fakeCache) *Service {
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)
	svc.SetDiskQuota(lifecycle.DiskTiers{
		{RamMB: 8192, DiskMB: 25600},
		{RamMB: 16384, DiskMB: 51200},
	}.Sorted(), 10240)
	return svc
}

func TestResizeServerRamDownsizeOverTierDiskRefused(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": mapleServer(43379)}}
	svc := diskResizeSvc(fc)

	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err = %v, want FailedPrecondition", err)
	}
	if msg := status.Convert(err).Message(); !strings.Contains(msg, "stores 42.4 GB") || !strings.Contains(msg, "8 GB plan includes 25 GB") {
		t.Errorf("message = %q, want the measured usage and the target tier's cap", msg)
	}
	if fc.m["s1"].RamMB != 16384 || len(fc.resizeCharges) != 0 {
		t.Errorf("refused downsize still wrote: ram=%d charges=%d", fc.m["s1"].RamMB, len(fc.resizeCharges))
	}
}

func TestResizeServerRamDownsizeFittingDiskAllowed(t *testing.T) {
	// Exactly at the cap is not over it — the sweep's own rule (usage > cap).
	fc := &fakeCache{m: map[string]store.Server{"s1": mapleServer(25600)}}
	svc := diskResizeSvc(fc)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
	if fc.m["s1"].RamMB != 8192 {
		t.Errorf("ram = %d, want 8192", fc.m["s1"].RamMB)
	}
}

func TestResizeServerRamDownsizeWithDiskOverrideAllowed(t *testing.T) {
	srv := mapleServer(43379)
	srv.DiskQuotaMB = 51200 // admin override pins the cap whatever the tier
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	svc := diskResizeSvc(fc)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
}

func TestResizeServerRamDownsizeUnmeasuredDiskAllowed(t *testing.T) {
	srv := mapleServer(0)
	srv.DiskUsageMB = nil
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	svc := diskResizeSvc(fc)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
}

func TestResizeServerRamUpsizeIgnoresDisk(t *testing.T) {
	// Over even the current cap (a flagged server): growing RAM only raises
	// the cap, so it is never refused for disk.
	srv := mapleServer(60000)
	srv.RamMB = 8192
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	svc := diskResizeSvc(fc)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 16384}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
}

func TestGetResizeQuoteDownsizeOverTierDiskDenied(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": mapleServer(43379)}}
	svc := diskResizeSvc(fc)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.Allowed || !strings.Contains(q.Reason, "Free up space first") {
		t.Errorf("quote = %+v, want allowed=false with the disk reason", q)
	}
}
