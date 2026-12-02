package store

import (
	"context"
	"testing"
)

func TestSetServerAlertWebhookRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "w1", Hostname: "w1.host", Container: "mc_w1", Addr: "127.0.0.1:25575"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.AlertWebhookURL != "" {
		t.Fatalf("default alert webhook = %q, want empty", srv.AlertWebhookURL)
	}

	// Set: the update returns the URL and a re-read carries it.
	const url = "https://discord.com/api/webhooks/123/abc"
	upd, err := s.SetServerAlertWebhook(ctx, "w1", url)
	if err != nil || upd.AlertWebhookURL != url {
		t.Fatalf("SetServerAlertWebhook: %+v %v", upd, err)
	}
	got, err := s.GetServer(ctx, "w1")
	if err != nil || got.AlertWebhookURL != url {
		t.Fatalf("GetServer after set: %+v %v", got, err)
	}

	// Clear: empty string round-trips back to empty.
	upd, err = s.SetServerAlertWebhook(ctx, "w1", "")
	if err != nil || upd.AlertWebhookURL != "" {
		t.Fatalf("clear: %+v %v", upd, err)
	}
	got, err = s.GetServer(ctx, "w1")
	if err != nil || got.AlertWebhookURL != "" {
		t.Fatalf("GetServer after clear: %+v %v", got, err)
	}
}
