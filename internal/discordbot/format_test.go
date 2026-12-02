package discordbot

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestUsd(t *testing.T) {
	if got := usd(1_234_500); got != "$1.23" {
		t.Fatalf("usd = %q, want $1.23", got)
	}
	if got := usd(-120_000); got != "$-0.12" {
		t.Fatalf("usd negative = %q", got)
	}
}

func TestMapErrorFriendly(t *testing.T) {
	cases := map[codes.Code]string{
		codes.ResourceExhausted:  "capacity",
		codes.FailedPrecondition: "", // surfaces the server message
		codes.NotFound:           "not found",
	}
	for c := range cases {
		msg := mapError(status.Error(c, "top up your wallet to start this server"))
		if msg == "" {
			t.Fatalf("empty mapping for %v", c)
		}
	}
	// FailedPrecondition surfaces the API's own wording.
	if got := mapError(status.Error(codes.FailedPrecondition, "top up your wallet to start this server")); !strings.Contains(got, "top up") {
		t.Fatalf("want API message surfaced, got %q", got)
	}
}

func TestMapErrorNil(t *testing.T) {
	if got := mapError(nil); got != "" {
		t.Fatalf("nil error should map to empty, got %q", got)
	}
}
