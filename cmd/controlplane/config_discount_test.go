package main

import "testing"

// TestMaxDiscountBpsDefaultsAndBounds covers config.MaxDiscountBps
// (AdminSetAccountDiscount ceiling, ADR-0076): absent defaults to 5000 (50%),
// -1 disables discounts entirely (clamped to 0), values above 10000 are
// rejected, and an explicit in-range value is kept as-is.
func TestMaxDiscountBpsDefaultsAndBounds(t *testing.T) {
	base := minimalValidConfig()

	c, err := validateLoaded(base)
	if err != nil || c.MaxDiscountBps != 5000 {
		t.Fatalf("absent → 5000, got %d err=%v", c.MaxDiscountBps, err)
	}
	base.MaxDiscountBps = -1
	c, err = validateLoaded(base)
	if err != nil || c.MaxDiscountBps != 0 {
		t.Fatalf("-1 → 0 (disabled), got %d err=%v", c.MaxDiscountBps, err)
	}
	base.MaxDiscountBps = 10001
	if _, err = validateLoaded(base); err == nil {
		t.Fatalf("10001 must be rejected")
	}
	base.MaxDiscountBps = 3000
	c, err = validateLoaded(base)
	if err != nil || c.MaxDiscountBps != 3000 {
		t.Fatalf("explicit 3000 kept, got %d err=%v", c.MaxDiscountBps, err)
	}
}
