package api

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

func TestSetServerMotd(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Motd: "From create", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	if fc.m["s1"].Motd != "From create" {
		t.Fatalf("create motd = %q", fc.m["s1"].Motd)
	}

	// Set round-trips through pb and the store.
	got, err := svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "s1", Motd: "My cool server"})
	if err != nil || got.Motd != "My cool server" || fc.m["s1"].Motd != "My cool server" {
		t.Fatalf("set motd: pb=%q stored=%q err=%v", got.GetMotd(), fc.m["s1"].Motd, err)
	}

	// Empty clears.
	got, err = svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "s1", Motd: ""})
	if err != nil || got.Motd != "" {
		t.Fatalf("clear: %v %v", got, err)
	}

	// Too long -> InvalidArgument.
	if _, err := svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "s1", Motd: strings.Repeat("a", 129)}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("long motd: want InvalidArgument, got %v", err)
	}

	// Control chars (incl. newline) -> InvalidArgument; same rule on create.
	if _, err := svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "s1", Motd: "line1\nline2"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("newline motd: want InvalidArgument, got %v", err)
	}
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s2", Hostname: "h2", Container: "mc_s2", RamMb: 2048, Motd: "a\nb", AccountId: "a"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("create with newline motd: want InvalidArgument, got %v", err)
	}

	// Missing id -> NotFound.
	if _, err := svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "missing", Motd: "x"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing: want NotFound, got %v", err)
	}

	// Exactly 128 runes (multi-byte) -> accepted.
	if _, err := svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "s1", Motd: strings.Repeat("ё", 128)}); err != nil {
		t.Fatalf("128 multibyte runes: want ok, got %v", err)
	}

	// Invalid UTF-8 -> InvalidArgument.
	if _, err := svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "s1", Motd: string([]byte{0xff, 0xfe})}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid UTF-8: want InvalidArgument, got %v", err)
	}

	// C1 control character (U+0080) -> InvalidArgument.
	if _, err := svc.SetServerMotd(ctx, &pb.SetServerMotdRequest{Id: "s1", Motd: "ab"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("C1 control: want InvalidArgument, got %v", err)
	}
}
