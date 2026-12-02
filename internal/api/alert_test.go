package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func newAlertSvc() (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})
	return svc, fc
}

func TestSetServerAlertWebhook(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	// Valid discord.com webhook saves and the returned Server carries it.
	const url = "https://discord.com/api/webhooks/123/abc"
	got, err := svc.SetServerAlertWebhook(ctx, &pb.SetServerAlertWebhookRequest{Id: "s1", Url: url})
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertWebhookUrl != url || fc.m["s1"].AlertWebhookURL != url {
		t.Fatalf("set webhook: pb=%q stored=%q, want %q", got.AlertWebhookUrl, fc.m["s1"].AlertWebhookURL, url)
	}

	// Legacy discordapp.com domain is accepted too.
	const legacy = "https://discordapp.com/api/webhooks/456/def"
	got, err = svc.SetServerAlertWebhook(ctx, &pb.SetServerAlertWebhookRequest{Id: "s1", Url: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertWebhookUrl != legacy || fc.m["s1"].AlertWebhookURL != legacy {
		t.Fatalf("legacy domain: pb=%q stored=%q, want %q", got.AlertWebhookUrl, fc.m["s1"].AlertWebhookURL, legacy)
	}

	// Non-Discord URL -> InvalidArgument (we only ever POST to Discord), value unchanged.
	if _, err := svc.SetServerAlertWebhook(ctx, &pb.SetServerAlertWebhookRequest{Id: "s1", Url: "https://evil.example/hook"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("non-discord url: want InvalidArgument, got %v", err)
	}
	if fc.m["s1"].AlertWebhookURL != legacy {
		t.Fatalf("webhook changed by rejected url: %q", fc.m["s1"].AlertWebhookURL)
	}

	// Empty URL clears (alerts off).
	got, err = svc.SetServerAlertWebhook(ctx, &pb.SetServerAlertWebhookRequest{Id: "s1", Url: ""})
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertWebhookUrl != "" || fc.m["s1"].AlertWebhookURL != "" {
		t.Fatalf("clear webhook: pb=%q stored=%q, want empty", got.AlertWebhookUrl, fc.m["s1"].AlertWebhookURL)
	}

	// Missing id -> NotFound.
	if _, err := svc.SetServerAlertWebhook(ctx, &pb.SetServerAlertWebhookRequest{Id: "missing", Url: url}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing: want NotFound, got %v", err)
	}
}
