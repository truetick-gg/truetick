package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestCallerAccountFromMetadata(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(),
			metadata.Pairs("x-account-id", "acc-1"))
		if got := callerAccount(ctx); got != "acc-1" {
			t.Fatalf("callerAccount = %q, want %q", got, "acc-1")
		}
		acc, err := requireCaller(ctx)
		if err != nil {
			t.Fatalf("requireCaller error = %v, want nil", err)
		}
		if acc != "acc-1" {
			t.Fatalf("requireCaller = %q, want %q", acc, "acc-1")
		}
	})

	t.Run("absent", func(t *testing.T) {
		ctx := context.Background()
		if got := callerAccount(ctx); got != "" {
			t.Fatalf("callerAccount = %q, want empty", got)
		}
		_, err := requireCaller(ctx)
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("requireCaller code = %v, want PermissionDenied", status.Code(err))
		}
	})
}

func TestCallerUserReadsMetadata(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-account-id", "acc-1", "x-user-id", "user-1"))
	if got := callerUser(ctx); got != "user-1" {
		t.Fatalf("callerUser = %q, want user-1", got)
	}
	noUser := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1"))
	if got := callerUser(noUser); got != "" {
		t.Fatalf("callerUser(absent) = %q, want empty", got)
	}
}

func TestActorKindReadsMetadata(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-account-id", "acc-1", "x-actor-kind", "account"))
	if got := actorKind(ctx); got != actorKindAccount {
		t.Fatalf("actorKind = %q, want %q", got, actorKindAccount)
	}
	bare := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1"))
	if got := actorKind(bare); got != "" {
		t.Fatalf("actorKind(absent) = %q, want empty", got)
	}
}
