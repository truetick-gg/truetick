package store

import (
	"context"
	"testing"
)

func TestSetServerMotdRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Create carries motd through; default is empty.
	srv, err := s.CreateServer(ctx, Server{ID: "m1", Hostname: "m1.host", Container: "mc_m1", Addr: "127.0.0.1:25575", Motd: "Welcome!"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Motd != "Welcome!" {
		t.Fatalf("create motd = %q, want Welcome!", srv.Motd)
	}

	// Set: update returns the motd and a re-read carries it.
	upd, err := s.SetServerMotd(ctx, "m1", "My cool server")
	if err != nil || upd.Motd != "My cool server" {
		t.Fatalf("SetServerMotd: %+v %v", upd, err)
	}
	got, err := s.GetServer(ctx, "m1")
	if err != nil || got.Motd != "My cool server" {
		t.Fatalf("GetServer after set: %+v %v", got, err)
	}

	// Clear round-trips to empty.
	upd, err = s.SetServerMotd(ctx, "m1", "")
	if err != nil || upd.Motd != "" {
		t.Fatalf("clear: %+v %v", upd, err)
	}
}
