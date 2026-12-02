package store

import (
	"context"
	"testing"
)

func TestAccountMaxRamDefaultAndSet(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	acc := seedAccount(t, s)
	def, err := s.AccountMaxRam(ctx, acc)
	if err != nil || def != 16384 {
		t.Fatalf("default max_ram_mb = %d (err %v), want 16384", def, err)
	}
	if err := s.SetAccountMaxRam(ctx, acc, 32768); err != nil {
		t.Fatal(err)
	}
	got, err := s.AccountMaxRam(ctx, acc)
	if err != nil || got != 32768 {
		t.Fatalf("after set: %d (err %v), want 32768", got, err)
	}
}
