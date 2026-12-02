package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPublicStatusRoundTrip(t *testing.T) {
	s := freshStore(t) // skips when TEST_DATABASE_URL is unset
	ctx := context.Background()

	// Insert a minimal server row.
	if _, err := s.CreateServer(ctx, Server{ID: "p1", Hostname: "p1.host", Container: "mc_p1", Addr: "127.0.0.1:25575"}); err != nil {
		t.Fatal(err)
	}

	// Not found before enabling.
	if _, err := s.GetServerByPublicSlug(ctx, "missing-x1"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("lookup unset: want ErrNoRows, got %v", err)
	}

	// Enable with a slug + show address.
	upd, err := s.SetPublicStatus(ctx, "p1", true, true, "my-smp-x7k2")
	if err != nil {
		t.Fatalf("SetPublicStatus: %v", err)
	}
	if !upd.PublicStatusEnabled || !upd.PublicShowAddress || upd.PublicSlug != "my-smp-x7k2" {
		t.Fatalf("got %+v", upd)
	}

	// Lookup by slug returns the row.
	got, err := s.GetServerByPublicSlug(ctx, "my-smp-x7k2")
	if err != nil || got.ID != "p1" {
		t.Fatalf("lookup: id=%q err=%v", got.ID, err)
	}

	// Disable keeps the slug stable (link never rots) but flips the flag.
	upd, err = s.SetPublicStatus(ctx, "p1", false, false, "my-smp-x7k2")
	if err != nil || upd.PublicStatusEnabled || upd.PublicSlug != "my-smp-x7k2" {
		t.Fatalf("disable: %+v err=%v", upd, err)
	}
}
