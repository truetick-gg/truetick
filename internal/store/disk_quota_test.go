package store

import (
	"context"
	"testing"
)

func TestServerDiskQuotaAndUsageRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "dq1", Hostname: "dq.host", Container: "mc_dq1", AccountID: "default", RamMB: 8192})
	if err != nil {
		t.Fatal(err)
	}
	if srv.DiskQuotaMB != 0 || srv.DiskUsageMB != nil {
		t.Fatalf("fresh server: quota=%d usage=%v, want 0/nil", srv.DiskQuotaMB, srv.DiskUsageMB)
	}

	upd, err := s.SetServerDiskQuota(ctx, "dq1", 30720)
	if err != nil || upd.DiskQuotaMB != 30720 {
		t.Fatalf("SetServerDiskQuota: %+v %v", upd, err)
	}

	if err := s.SetServerDiskUsage(ctx, "dq1", 12345); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetServer(ctx, "dq1")
	if err != nil || got.DiskUsageMB == nil || *got.DiskUsageMB != 12345 {
		t.Fatalf("disk usage round-trip: %+v %v", got, err)
	}
	if got.DiskQuotaMB != 30720 {
		t.Fatalf("disk quota override not persisted: %d", got.DiskQuotaMB)
	}
}
