package api

import (
	"context"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

func TestToPBEffectiveDiskCapAndUsageKnown(t *testing.T) {
	svc := &Service{}
	svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 8192, DiskMB: 25600}}.Sorted(), 10240)
	ctx := context.Background()

	// No override, no usage measured.
	out := svc.toPB(ctx, store.Server{ID: "s1", RamMB: 8192})
	if out.DiskQuotaEffectiveMb != 25600 {
		t.Fatalf("effective cap = %d, want 25600 (tier)", out.DiskQuotaEffectiveMb)
	}
	if out.DiskUsageKnown {
		t.Fatal("disk_usage_known must be false when never measured")
	}

	// Override wins; usage measured.
	usage := int64(12345)
	out2 := svc.toPB(ctx, store.Server{ID: "s2", RamMB: 8192, DiskQuotaMB: 4096, DiskUsageMB: &usage})
	if out2.DiskQuotaEffectiveMb != 4096 || out2.DiskQuotaOverrideMb != 4096 {
		t.Fatalf("override not applied: eff=%d override=%d", out2.DiskQuotaEffectiveMb, out2.DiskQuotaOverrideMb)
	}
	if !out2.DiskUsageKnown || out2.DiskUsageMb != 12345 {
		t.Fatalf("usage not surfaced: known=%v mb=%d", out2.DiskUsageKnown, out2.DiskUsageMb)
	}
}
