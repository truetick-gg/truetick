package store

import (
	"context"
	"testing"
)

// SetSignupUTM writes the tags once; a later call never overwrites them
// (first touch wins), and empty fields stay NULL.
func TestSetSignupUTMFirstTouchWins(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	acc, _, _, err := s.CreateUserAccount(ctx, "utm-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.SetSignupUTM(ctx, acc, SignupUTM{Source: "google", Campaign: "test-2026-10"}); err != nil {
		t.Fatalf("SetSignupUTM: %v", err)
	}
	if err := s.SetSignupUTM(ctx, acc, SignupUTM{Source: "reddit", Medium: "cpc", Campaign: "other"}); err != nil {
		t.Fatalf("SetSignupUTM second: %v", err)
	}
	var src, camp string
	var medium *string
	if err := s.pool.QueryRow(ctx, "SELECT utm_source, utm_medium, utm_campaign FROM accounts WHERE id=$1", acc).Scan(&src, &medium, &camp); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if src != "google" || camp != "test-2026-10" || medium != nil {
		t.Fatalf("got source=%q medium=%v campaign=%q, want google/NULL/test-2026-10", src, medium, camp)
	}
}

// All-empty tags are a no-op: the account keeps NULLs and a later real
// first touch can still land.
func TestSetSignupUTMEmptyIsNoop(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	acc, _, _, err := s.CreateUserAccount(ctx, "utm0-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.SetSignupUTM(ctx, acc, SignupUTM{}); err != nil {
		t.Fatalf("SetSignupUTM empty: %v", err)
	}
	var src *string
	if err := s.pool.QueryRow(ctx, "SELECT utm_source FROM accounts WHERE id=$1", acc).Scan(&src); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if src != nil {
		t.Fatalf("utm_source = %q, want NULL", *src)
	}
	if err := s.SetSignupUTM(ctx, acc, SignupUTM{Source: "google"}); err != nil {
		t.Fatalf("SetSignupUTM after empty: %v", err)
	}
	if err := s.pool.QueryRow(ctx, "SELECT utm_source FROM accounts WHERE id=$1", acc).Scan(&src); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if src == nil || *src != "google" {
		t.Fatalf("utm_source = %v, want google after a real first touch", src)
	}
}
