package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDeviceCodeApproveThenPollOnce(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	acc := seedAccount(t, s)
	if err := s.CreateDeviceCode(ctx, "dev-123", "WXYZ-1234", time.Hour); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.ApproveDeviceCode(ctx, "WXYZ-1234", acc, "ttk_secret"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	// First poll: claims the approved grant, returns the secret.
	status, secret, err := s.PollDeviceCode(ctx, "dev-123")
	if err != nil {
		t.Fatalf("first poll error: %v", err)
	}
	if status != "approved" && status != "consumed" {
		t.Fatalf("first poll: status=%q, want approved or consumed", status)
	}
	if secret != "ttk_secret" {
		t.Fatalf("first poll: secret=%q, want ttk_secret", secret)
	}

	// Second poll: grant already consumed — secret must NOT leak.
	_, secret2, _ := s.PollDeviceCode(ctx, "dev-123")
	if secret2 != "" {
		t.Fatalf("second poll leaked secret: %q", secret2)
	}
}

func TestDeviceCodePollPending(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	if err := s.CreateDeviceCode(ctx, "dev-pending", "ABCD-1234", time.Hour); err != nil {
		t.Fatalf("create: %v", err)
	}

	status, secret, err := s.PollDeviceCode(ctx, "dev-pending")
	if err != nil {
		t.Fatalf("poll pending error: %v", err)
	}
	if status != "pending" {
		t.Fatalf("poll pending: status=%q, want pending", status)
	}
	if secret != "" {
		t.Fatalf("poll pending: secret=%q, want empty", secret)
	}
}

func TestApproveUnknownUserCode(t *testing.T) {
	s := freshStore(t)
	// No matching row — FK never reached; a fake account ID is fine here.
	if err := s.ApproveDeviceCode(context.Background(), "NOPE-0000", "acc-1", "s"); !errors.Is(err, ErrDeviceCodeNotFound) {
		t.Fatalf("err = %v, want ErrDeviceCodeNotFound", err)
	}
}

func TestDeviceCodeDeleteExpired(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Insert with a negative TTL (already expired).
	if err := s.CreateDeviceCode(ctx, "dev-expired", "ZZZZ-9999", -time.Second); err != nil {
		t.Fatalf("create expired: %v", err)
	}

	if err := s.DeleteExpiredDeviceCodes(ctx); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// The expired code should now report not-found.
	_, _, err := s.PollDeviceCode(ctx, "dev-expired")
	if !errors.Is(err, ErrDeviceCodeNotFound) {
		t.Fatalf("after delete: err = %v, want ErrDeviceCodeNotFound", err)
	}
}

func TestApproveAlreadyApprovedUserCode(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	acc1 := seedAccount(t, s)
	acc2 := seedAccount(t, s)
	if err := s.CreateDeviceCode(ctx, "dev-aa", "AAAA-1111", time.Hour); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.ApproveDeviceCode(ctx, "AAAA-1111", acc1, "s1"); err != nil {
		t.Fatalf("first approve: %v", err)
	}
	// Second approve on an already-approved code must fail (status no longer 'pending').
	if err := s.ApproveDeviceCode(ctx, "AAAA-1111", acc2, "s2"); !errors.Is(err, ErrDeviceCodeNotFound) {
		t.Fatalf("second approve: err = %v, want ErrDeviceCodeNotFound", err)
	}
}
